package webtool

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
)

// Exit proxy: web tools can send their traffic through an HTTP proxy that the
// user runs on another server (`sark proxy`), so pages load from that
// server's IP. The rule decides per host: off, only listed sites, or all.

// Proxy modes.
const (
	ProxyOff    = "off"
	ProxyListed = "listed"
	ProxyAll    = "all"
)

// Per-call overrides ("via" tool argument).
const (
	ViaAuto   = "auto"
	ViaProxy  = "proxy"
	ViaDirect = "direct"
)

// DefaultProxyDomains is the starting "listed sites" list: Iranian TLDs and
// popular Iranian sites that often refuse foreign IPs.
func DefaultProxyDomains() []string {
	return []string{"ir", "ایران", "digikala.com", "divar.ir", "snapp.ir", "aparat.com", "torob.com", "filimo.com",
		"namava.ir", "varzesh3.com", "emalls.ir", "sheypoor.com", "bama.ir", "irancell.ir", "mci.ir", "shaparak.ir"}
}

// ProxyConfig is the exit proxy and its routing rule.
type ProxyConfig struct {
	Host    string
	Port    int
	User    string
	Pass    string
	Mode    string   // off | listed | all
	Domains []string // for listed: a host matches an entry or any subdomain of it
}

// Configured reports whether the proxy has an address and credentials.
func (c *ProxyConfig) Configured() bool {
	return c != nil && strings.TrimSpace(c.Host) != "" && c.Port > 0 && c.Pass != ""
}

// Active reports whether the proxy is configured and not turned off.
func (c *ProxyConfig) Active() bool {
	return c.Configured() && (c.Mode == ProxyListed || c.Mode == ProxyAll)
}

// Addr is host:port of the proxy.
func (c *ProxyConfig) Addr() string {
	return net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port))
}

func (c *ProxyConfig) authHeader() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(c.User+":"+c.Pass))
}

// NormalizeDomain turns a list entry into lowercase ASCII (punycode) without
// a leading "*." or dot; "" when it is not a usable name.
func NormalizeDomain(d string) string {
	d = strings.ToLower(strings.TrimSpace(d))
	d = strings.TrimPrefix(d, "*.")
	d = strings.Trim(d, ".")
	if d == "" || strings.ContainsAny(d, " /:\\\"'@") {
		return ""
	}
	a, err := idna.Lookup.ToASCII(d)
	if err != nil {
		if a, err = idna.Punycode.ToASCII(d); err != nil {
			return ""
		}
	}
	return a
}

// NormalizeDomains cleans and de-duplicates a domain list (keeping the
// user's spelling for display, e.g. Persian names stay Persian).
func NormalizeDomains(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, d := range in {
		n := NormalizeDomain(d)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, strings.Trim(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), "*."), "."))
	}
	return out
}

func (c *ProxyConfig) asciiDomains() []string {
	var out []string
	for _, d := range c.Domains {
		if n := NormalizeDomain(d); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// Listed reports whether host is on the listed-sites list.
func (c *ProxyConfig) Listed(host string) bool {
	h := NormalizeDomain(hostOnly(host))
	if h == "" {
		return false
	}
	for _, d := range c.asciiDomains() {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

func hostOnly(h string) string {
	if hh, _, err := net.SplitHostPort(h); err == nil {
		return hh
	}
	return strings.Trim(h, "[]")
}

// isLocalHost reports addresses that always go direct (tests may replace it).
var isLocalHost = func(h string) bool {
	h = strings.ToLower(hostOnly(h))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified())
}

// ValidVia checks a "via" argument.
func ValidVia(via string) error {
	switch via {
	case "", ViaAuto, ViaProxy, ViaDirect:
		return nil
	}
	return fmt.Errorf("via must be auto, proxy or direct (got %q)", via)
}

// Route is the proxy decision context for one tool call.
type Route struct {
	Cfg *ProxyConfig // nil = no proxy configured
	Via string       // "", auto, proxy, direct
}

// UseProxy decides whether a request to host goes through the proxy.
// Local addresses (localhost, private IPs) always go direct.
func (r *Route) UseProxy(host string) (bool, error) {
	if r == nil {
		return false, nil
	}
	if err := ValidVia(r.Via); err != nil {
		return false, err
	}
	if r.Via == ViaDirect {
		return false, nil
	}
	if r.Via == ViaProxy {
		if !r.Cfg.Configured() {
			return false, errors.New("no exit proxy is set up (Settings > Exit proxy)")
		}
		if !r.Cfg.Active() {
			return false, errors.New("the exit proxy is turned off in Settings > Exit proxy")
		}
		if isLocalHost(host) {
			return false, nil
		}
		return true, nil
	}
	if !r.Cfg.Active() || isLocalHost(host) {
		return false, nil
	}
	if r.Cfg.Mode == ProxyAll {
		return true, nil
	}
	return r.Cfg.Listed(host), nil
}

// browserMode is what the browser needs: "direct" (no forwarder), "all" or
// "rule" (the forwarder decides per host).
func (r *Route) browserMode() (string, error) {
	if r == nil || r.Via == ViaDirect {
		return "direct", nil
	}
	if r.Via == ViaProxy {
		if _, err := r.UseProxy("example.com"); err != nil {
			return "", err
		}
		return "all", nil
	}
	if !r.Cfg.Active() {
		return "direct", nil
	}
	if r.Cfg.Mode == ProxyAll {
		return "all", nil
	}
	return "rule", nil
}

type routeKey struct{}

// WithRoute attaches the exit-proxy rule to ctx; web tools read it from there.
// Without it everything goes direct.
func WithRoute(ctx context.Context, cfg *ProxyConfig, via string) context.Context {
	return context.WithValue(ctx, routeKey{}, &Route{Cfg: cfg, Via: via})
}

func routeFrom(ctx context.Context) *Route {
	r, _ := ctx.Value(routeKey{}).(*Route)
	return r
}

// proxyErr makes transport errors about the proxy readable and says that
// nothing was sent direct instead.
func proxyErr(r *Route, err error) error {
	if err == nil || r == nil || r.Cfg == nil {
		return err
	}
	s := err.Error()
	if strings.Contains(s, "proxyconnect") || strings.Contains(s, "Proxy Authentication Required") || strings.Contains(s, "exit proxy") {
		return fmt.Errorf("exit proxy %s failed (the request was not sent directly instead): %v", r.Cfg.Addr(), err)
	}
	return err
}

// httpClient returns a client that follows the route for every request
// (also after redirects). A nil route gives a plain direct client. Direct
// traffic still honours HTTP(S)_PROXY from the environment, as before.
func httpClient(r *Route) *http.Client {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 40 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
		Proxy:                 http.ProxyFromEnvironment, // as before for direct traffic
	}
	if r != nil {
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			use, err := r.UseProxy(req.URL.Host)
			if err != nil {
				return nil, err
			}
			if !use {
				return http.ProxyFromEnvironment(req)
			}
			return &url.URL{Scheme: "http", Host: r.Cfg.Addr(), User: url.UserPassword(r.Cfg.User, r.Cfg.Pass)}, nil
		}
		return &http.Client{Transport: proxyAuthCheck{tr, r}}
	}
	return &http.Client{Transport: tr}
}

// proxyAuthCheck turns a 407 from the exit proxy on a plain http:// request
// into an error (for https the transport already fails the CONNECT).
type proxyAuthCheck struct {
	rt http.RoundTripper
	r  *Route
}

func (p proxyAuthCheck) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := p.rt.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusProxyAuthRequired && req.URL.Scheme == "http" {
		if use, _ := p.r.UseProxy(req.URL.Host); use {
			resp.Body.Close()
			return nil, fmt.Errorf("exit proxy %s refused the user name or password (407)", p.r.Cfg.Addr())
		}
	}
	return resp, err
}

// ProxyIP fetches an IP-echo service through the proxy (forced) and returns
// the exit IP it reports.
func ProxyIP(ctx context.Context, cfg *ProxyConfig) (string, error) {
	if !cfg.Configured() {
		return "", errors.New("set the proxy host, port and password first")
	}
	c := cfg
	if !c.Active() { // testing works even while the mode is Off
		cp := *cfg
		cp.Mode = ProxyAll
		c = &cp
	}
	r := &Route{Cfg: c, Via: ViaProxy}
	return echoIP(ctx, httpClient(r), r)
}

// DirectIP returns this server's own public IP as an echo service sees it.
func DirectIP(ctx context.Context) (string, error) { return echoIP(ctx, httpClient(nil), nil) }

func echoIP(ctx context.Context, cl *http.Client, r *Route) (string, error) {
	var errs []string
	for _, u := range []string{"https://api.ipify.org", "https://ifconfig.co/ip"} {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		req, _ := http.NewRequestWithContext(cctx, "GET", u, nil)
		req.Header.Set("User-Agent", "curl/8")
		resp, err := cl.Do(req)
		if err != nil {
			cancel()
			perr := proxyErr(r, err)
			if perr != err { // the proxy itself failed; the next echo service would fail the same way
				return "", perr
			}
			errs = append(errs, err.Error())
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
		resp.Body.Close()
		cancel()
		if ip := net.ParseIP(strings.TrimSpace(string(b))); ip != nil && resp.StatusCode == 200 {
			return ip.String(), nil
		}
		errs = append(errs, fmt.Sprintf("%s: HTTP %d", u, resp.StatusCode))
	}
	return "", errors.New(strings.Join(errs, "; "))
}

// ---------- local forwarder for Chromium ----------

// Chromium cannot send proxy credentials given on the command line, and
// chrome-headless-shell ignores --proxy-pac-url, so Chromium sends every
// request to this forwarder on 127.0.0.1 (--proxy-server). The forwarder
// applies the route per host: through the exit proxy (adding
// Proxy-Authorization) or straight to the site. It lives for one browser run.
type forwarder struct {
	ln   net.Listener
	r    *Route
	mu   sync.Mutex
	err  error
	done chan struct{}
}

func startForwarder(r *Route) (*forwarder, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f := &forwarder{ln: ln, r: r, done: make(chan struct{})}
	go f.serve()
	return f, nil
}

func (f *forwarder) addr() string { return f.ln.Addr().String() }

func (f *forwarder) setErr(err error) {
	f.mu.Lock()
	if f.err == nil {
		f.err = err
	}
	f.mu.Unlock()
}

// Err is the first exit-proxy failure (unreachable proxy, wrong password).
func (f *forwarder) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *forwarder) Close() {
	close(f.done)
	f.ln.Close()
}

func (f *forwarder) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *forwarder) dialUpstream() (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: 15 * time.Second}).Dial("tcp", f.r.Cfg.Addr())
	if err != nil {
		err = fmt.Errorf("exit proxy %s unreachable: %v", f.r.Cfg.Addr(), err)
		f.setErr(err)
	}
	return c, err
}

func badGateway(c net.Conn, msg string) {
	io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Type: text/plain\r\nConnection: close\r\nContent-Length: "+strconv.Itoa(len(msg))+"\r\n\r\n"+msg)
}

func (f *forwarder) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	req.Header.Del("Proxy-Authorization")
	req.Header.Del("Proxy-Connection")
	host := req.Host
	if req.Method != http.MethodConnect && req.URL.Host != "" {
		host = req.URL.Host
	}
	use, err := f.r.UseProxy(host)
	if err != nil {
		f.setErr(err)
		badGateway(c, err.Error())
		return
	}
	if !use {
		f.direct(c, br, req)
		return
	}
	up, err := f.dialUpstream()
	if err != nil {
		badGateway(c, err.Error())
		return
	}
	defer up.Close()
	auth := f.r.Cfg.authHeader()
	if req.Method == http.MethodConnect {
		_ = up.SetDeadline(time.Now().Add(30 * time.Second))
		fmt.Fprintf(up, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\n", req.Host, req.Host, auth)
		ubr := bufio.NewReader(up)
		resp, err := http.ReadResponse(ubr, req)
		if err != nil {
			f.setErr(fmt.Errorf("exit proxy %s: %v", f.r.Cfg.Addr(), err))
			badGateway(c, "exit proxy error")
			return
		}
		if resp.StatusCode != 200 {
			if resp.StatusCode == http.StatusProxyAuthRequired {
				f.setErr(fmt.Errorf("exit proxy %s refused the user name or password (407)", f.r.Cfg.Addr()))
			}
			fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nConnection: close\r\nContent-Length: 0\r\n\r\n", resp.StatusCode, http.StatusText(resp.StatusCode))
			return
		}
		_ = up.SetDeadline(time.Time{})
		io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		splice(c, br, up, ubr)
		return
	}
	// plain http://: send the absolute-form request to the proxy, one per connection
	req.Close = true
	req.Header.Set("Proxy-Authorization", auth)
	if err := req.WriteProxy(up); err != nil {
		return
	}
	ubr := bufio.NewReader(up)
	resp, err := http.ReadResponse(ubr, req)
	if err != nil {
		f.setErr(fmt.Errorf("exit proxy %s: %v", f.r.Cfg.Addr(), err))
		return
	}
	if resp.StatusCode == http.StatusProxyAuthRequired {
		f.setErr(fmt.Errorf("exit proxy %s refused the user name or password (407)", f.r.Cfg.Addr()))
	}
	resp.Close = true
	_ = resp.Write(c)
	resp.Body.Close()
}

// direct serves a request the route keeps off the exit proxy.
func (f *forwarder) direct(c net.Conn, br *bufio.Reader, req *http.Request) {
	target := req.Host
	if req.Method != http.MethodConnect {
		target = req.URL.Host
		if _, _, err := net.SplitHostPort(target); err != nil {
			target = net.JoinHostPort(strings.Trim(target, "[]"), "80")
		}
	}
	up, err := (&net.Dialer{Timeout: 20 * time.Second}).Dial("tcp", target)
	if err != nil {
		badGateway(c, err.Error())
		return
	}
	defer up.Close()
	if req.Method == http.MethodConnect {
		io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		splice(c, br, up, up)
		return
	}
	req.Close = true
	if err := req.Write(up); err != nil {
		return
	}
	resp, err := http.ReadResponse(bufio.NewReader(up), req)
	if err != nil {
		return
	}
	resp.Close = true
	_ = resp.Write(c)
	resp.Body.Close()
}

// splice copies both ways until either side closes. Buffered bytes already
// read from either reader are passed on first.
func splice(a net.Conn, ar io.Reader, b net.Conn, brd io.Reader) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(b, ar); closeWrite(b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(a, brd); closeWrite(a); done <- struct{}{} }()
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if t, ok := c.(*net.TCPConn); ok {
		_ = t.CloseWrite()
		return
	}
	_ = c.Close()
}

// browserProxy prepares Chromium's proxy flags for one run. check (call
// after the run) reports an exit-proxy failure for a page that had to use it.
func browserProxy(ctx context.Context, target string) (args []string, cleanup func(), check func() error, err error) {
	cleanup, check = func() {}, func() error { return nil }
	r := routeFrom(ctx)
	mode, err := r.browserMode()
	if err != nil {
		return nil, cleanup, check, err
	}
	if mode == "direct" {
		return []string{"--no-proxy-server"}, cleanup, check, nil
	}
	host := ""
	if u, perr := url.Parse(target); perr == nil {
		host = u.Host
	}
	mainUses, _ := r.UseProxy(host)
	if mainUses { // fail fast with a clear message instead of a Chromium error page
		c, derr := (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, "tcp", r.Cfg.Addr())
		if derr != nil {
			return nil, cleanup, check, fmt.Errorf("exit proxy %s unreachable (the page was not opened directly instead): %v", r.Cfg.Addr(), derr)
		}
		c.Close()
	}
	f, err := startForwarder(r)
	if err != nil {
		return nil, cleanup, check, err
	}
	cleanup = f.Close
	check = func() error {
		if e := f.Err(); e != nil && mainUses {
			return fmt.Errorf("%v (the page was not opened directly instead)", e)
		}
		return nil
	}
	// loopback is never proxied by Chromium; keep private networks off it too
	return []string{"--proxy-server=http://" + f.addr(), "--proxy-bypass-list=<local>;10.0.0.0/8;172.16.0.0/12;192.168.0.0/16;169.254.0.0/16"}, cleanup, check, nil
}

// BrowserProxyArgs is browserProxy for the persistent browser sessions in
// package browser: Chromium flags, a cleanup and a post-run check.
func BrowserProxyArgs(ctx context.Context, target string) (args []string, cleanup func(), check func() error, err error) {
	return browserProxy(ctx, target)
}

// BrowserRouteMode names how a browser started now would route its traffic
// ("direct", "all" or "rule"), so a long-lived browser can be restarted when
// the exit-proxy rule or the call's via changes.
func BrowserRouteMode(ctx context.Context) (string, error) {
	return routeFrom(ctx).browserMode()
}
