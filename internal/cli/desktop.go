package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/config"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/server"
)

// sark desktop: the panel for one person on their own PC. Local only
// (127.0.0.1), no password (the browser is signed in through a link with
// the desktop key), a tray icon on Windows, and the node link to an online
// panel (Settings > Online server).

func desktopKeyFile() string { return filepath.Join(app.ConfigDir(), "desktop.key") }

// ensureDesktop creates config, encryption key and desktop key on first run.
func ensureDesktop() (*config.Config, string, error) {
	cfg, err := config.Load()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	fresh := err != nil
	if fresh {
		cfg.Bind = "127.0.0.1"
		cfg.RunAsUser = ""
	}
	if cfg.AdminHash == "" { // never typed: the desktop link signs in
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		if err := cfg.SetPassword(hex.EncodeToString(b)); err != nil {
			return nil, "", err
		}
		fresh = true
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "workspace"), 0o750); err != nil {
		return nil, "", err
	}
	if err := secret.GenerateKeyFile(app.KeyFile()); err != nil {
		return nil, "", fmt.Errorf("key file: %w", err)
	}
	if fresh {
		if err := cfg.Save(); err != nil {
			return nil, "", err
		}
	}
	key := ""
	if b, err := os.ReadFile(desktopKeyFile()); err == nil {
		key = strings.TrimSpace(string(b))
	}
	if len(key) < 32 {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		key = hex.EncodeToString(b)
		if err := os.WriteFile(desktopKeyFile(), []byte(key+"\n"), 0o600); err != nil {
			return nil, "", err
		}
	}
	return cfg, key, nil
}

// runningPanel reports whether our panel already answers on that address.
func runningPanel(addr string) bool {
	cl := &http.Client{Timeout: 2 * time.Second}
	resp, err := cl.Get("http://" + addr + "/api/info")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var info struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&info)
	return info.Name == app.Name
}

func freePort(bind string) int {
	ln, err := net.Listen("tcp", net.JoinHostPort(bind, "0"))
	if err != nil {
		return 0
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// OpenURL opens a link in the default browser.
func OpenURL(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// rundll32 keeps "&" in the URL intact (cmd /c start would split it).
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Start()
}

func cmdDesktop(args []string) error {
	fs := flag.NewFlagSet("desktop", flag.ContinueOnError)
	noBrowser := fs.Bool("no-browser", false, "do not open the browser")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, key, err := ensureDesktop()
	if err != nil {
		return err
	}
	if lf := desktopLog(); lf != nil {
		defer lf.Close()
	}
	addr := net.JoinHostPort(cfg.Bind, fmt.Sprint(cfg.Port))
	host := cfg.Bind
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	openLink := func(base string) string { return base + "/desktop/open?k=" + key }
	if ln, err := net.Listen("tcp", addr); err != nil {
		if runningPanel(net.JoinHostPort(host, fmt.Sprint(cfg.Port))) { // already running: just open it
			return OpenURL(openLink("http://" + net.JoinHostPort(host, fmt.Sprint(cfg.Port))))
		}
		p := freePort(cfg.Bind)
		if p == 0 {
			return fmt.Errorf("port %d is busy and no other port is free", cfg.Port)
		}
		log.Printf("port %d is busy; using %d", cfg.Port, p)
		cfg.Port = p
		if err := cfg.Save(); err != nil {
			return err
		}
	} else {
		ln.Close()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	t := &trayState{quit: stop}
	opt := server.Options{Desktop: true, DesktopKey: key,
		Ready: func(base string) {
			t.setURL(openLink(base))
			log.Printf("panel: %s", base)
			if !*noBrowser {
				if err := OpenURL(openLink(base)); err != nil {
					log.Printf("open browser: %v", err)
				}
			}
		},
		Node: func(c *node.Client) { t.setNode(c) },
	}
	errc := make(chan error, 1)
	go func() { errc <- server.RunWith(ctx, opt); stop() }()
	runTray(ctx, t) // blocks until Quit (or returns at once without a tray)
	<-ctx.Done()
	select {
	case err := <-errc:
		return err
	case <-time.After(12 * time.Second):
		return nil
	}
}

// desktopLog sends the log to <config dir>/sark.log when there is no
// console (the Windows app has none).
func desktopLog() *os.File {
	if runtime.GOOS != "windows" {
		return nil
	}
	p := filepath.Join(app.ConfigDir(), app.Name+".log")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 5<<20 {
		_ = os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr))
	return f
}

// trayState is what the tray menu shows and does.
type trayState struct {
	quit func()
	mu   sync.Mutex
	url  string
	node *node.Client
}

func (t *trayState) setURL(u string) { t.mu.Lock(); t.url = u; t.mu.Unlock() }
func (t *trayState) setNode(c *node.Client) {
	t.mu.Lock()
	t.node = c
	t.mu.Unlock()
}

func (t *trayState) open() {
	t.mu.Lock()
	u := t.url
	t.mu.Unlock()
	if u != "" {
		_ = OpenURL(u)
	}
}

func (t *trayState) nodeStatus() node.Status {
	t.mu.Lock()
	c := t.node
	t.mu.Unlock()
	return statusOf(c)
}

func statusOf(c *node.Client) node.Status {
	if c == nil {
		return node.Status{State: "off"}
	}
	return c.Status()
}

// NodeLabel is the tray's one-line node status.
func NodeLabel(s node.Status) string {
	switch s.State {
	case "online":
		return "Online server: connected"
	case "connecting":
		return "Online server: connecting…"
	case "error":
		return "Online server: not connected"
	case "revoked":
		return "Online server: pairing removed"
	}
	return "Online server: off"
}
