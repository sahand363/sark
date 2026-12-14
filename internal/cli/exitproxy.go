package cli

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/config"
	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/webtool"
)

// menuExitProxy edits the "browse through another server" setting. The
// panel (Settings → Exit proxy) does the same and also serves the installer.
func menuExitProxy(cfg *config.Config) error {
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() {
		st.Close()
		fixDataOwner(cfg)
	}()
	box, err := secret.Load(app.KeyFile())
	if err != nil {
		return err
	}
	set, err := st.GetSettings()
	if err != nil {
		return err
	}
	ep := &set.ExitProxy
	modes := map[string]string{webtool.ProxyOff: "off", webtool.ProxyListed: "only listed sites", webtool.ProxyAll: "all browsing"}
	host := ep.Host
	if host == "" {
		host = "(not set)"
	}
	infof("Exit proxy: web tools can load pages through another server you own (Iran, Germany, …).")
	infof("Now: %s:%d, user %s, mode: %s, %d listed sites", host, ep.Port, ep.User, modes[ep.Mode], len(ep.Domains))
	fmt.Println()
	fmt.Println("  1  Set the other server's host and port")
	fmt.Println("  2  Mode: off / only listed sites / all browsing")
	fmt.Println("  3  Show the install command for the other server (GitHub download)")
	fmt.Println("  0  Back")
	switch ask("Choice", "0") {
	case "1":
		h := strings.TrimSpace(ask("Host or IP", ep.Host))
		p, err := strconv.Atoi(ask("Port", strconv.Itoa(ep.Port)))
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("invalid port")
		}
		ep.Host, ep.Port = h, p
	case "2":
		m := ask("Mode: 1 off, 2 only listed sites, 3 all browsing", "2")
		ep.Mode = map[string]string{"1": webtool.ProxyOff, "2": webtool.ProxyListed, "3": webtool.ProxyAll}[m]
		if ep.Mode == "" {
			return fmt.Errorf("choose 1, 2 or 3")
		}
		if ep.Mode != webtool.ProxyOff && ep.Host == "" {
			return fmt.Errorf("set the host first (choice 1)")
		}
	case "3":
		pass, err := exitPass(st, box)
		if err != nil {
			return err
		}
		allow := ep.AllowIP
		if allow == "" {
			allow = detectIP()
		}
		infof("Run on the other server as root (needs GitHub; the panel's Settings → Exit proxy also offers a link served by this server):")
		fmt.Printf("\n  curl -fsSL https://raw.githubusercontent.com/%s/main/proxy-install.sh | sudo bash -s -- --port %d --user %s --pass %s --allow %s\n\n",
			app.Repo, ep.Port, ep.User, "'"+strings.ReplaceAll(pass, "'", `'"'"'`)+"'", allow)
		infof("Remove it there later with: sudo /usr/local/sbin/sark-proxy-uninstall")
		return nil
	default:
		return nil
	}
	if err := st.SaveSettings(set); err != nil {
		return err
	}
	okf("Saved. It applies to the agent's next web tool call.")
	return nil
}

// exitPass returns the saved password, creating one when none exists.
func exitPass(st *store.Store, box *secret.Box) (string, error) {
	enc, err := st.GetKV(store.ExitProxyPassKey)
	if err != nil {
		return "", err
	}
	if enc != "" {
		return box.Decrypt(enc)
	}
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 24)
	for i := range b {
		v, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[v.Int64()]
	}
	enc, err = box.Encrypt(string(b))
	if err != nil {
		return "", err
	}
	return string(b), st.SetKV(store.ExitProxyPassKey, enc)
}
