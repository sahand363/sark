package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/proxyserver"
)

// cmdProxy runs `sark proxy`: the exit proxy a sark panel browses through.
// It is meant for a different server than the panel and needs nothing else
// from sark (no config, no database).
func cmdProxy(args []string) error {
	fs := flag.NewFlagSet("proxy", flag.ContinueOnError)
	listen := fs.String("listen", ":8443", "listen address, e.g. :8443 or 0.0.0.0:8443")
	user := fs.String("user", "sark", "proxy user name")
	pass := fs.String("pass", "", "proxy password (prefer --pass-file or the SARK_PROXY_PASS environment variable)")
	passFile := fs.String("pass-file", "", "file holding the proxy password")
	allow := fs.String("allow", "", "comma-separated client IPs/CIDRs allowed to connect (others are dropped); empty = any client with the password")
	ports := fs.String("ports", "", "extra destination ports to allow besides 80 and 443, comma-separated")
	deny := fs.String("deny", "", "extra destination IPs/CIDRs to refuse (e.g. this server's public IP when it sits behind NAT)")
	maxConns := fs.Int("max-conns", 256, "maximum concurrent client connections")
	verbose := fs.Bool("verbose", false, "log the host name of every tunnel (never full URLs)")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s proxy --listen :8443 --user sark --pass-file /path [--allow 1.2.3.4]\n\n", app.Name)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	pw := *pass
	if *passFile != "" {
		b, err := os.ReadFile(*passFile)
		if err != nil {
			return err
		}
		pw = strings.TrimRight(string(b), "\r\n")
	}
	if pw == "" {
		pw = os.Getenv(strings.ToUpper(app.Name) + "_PROXY_PASS")
	}
	if pw == "" {
		return errors.New("a password is required: --pass-file, SARK_PROXY_PASS or --pass")
	}
	o := proxyserver.Options{User: *user, Pass: pw, MaxConns: *maxConns, Verbose: *verbose,
		Ports: map[int]bool{80: true, 443: true}}
	var err error
	if o.Allow, err = proxyserver.ParseCIDRs(*allow); err != nil {
		return fmt.Errorf("--allow: %w", err)
	}
	if o.Deny, err = proxyserver.ParseCIDRs(*deny); err != nil {
		return fmt.Errorf("--deny: %w", err)
	}
	for _, p := range strings.FieldsFunc(*ports, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("--ports: invalid port %q", p)
		}
		o.Ports[n] = true
	}
	srv, err := proxyserver.New(o)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	log.SetFlags(log.LstdFlags)
	who := "any client with the password"
	if *allow != "" {
		who = *allow
	}
	log.Printf("%s %s exit proxy listening on %s (clients: %s)", app.Name, app.Version, ln.Addr(), who)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}
