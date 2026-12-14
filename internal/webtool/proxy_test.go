package webtool

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/proxyserver"
)

func listedCfg() *ProxyConfig {
	return &ProxyConfig{Host: "203.0.113.5", Port: 8443, User: "sark", Pass: "pw-123456", Mode: ProxyListed, Domains: DefaultProxyDomains()}
}

func TestListedRule(t *testing.T) {
	c := listedCfg()
	yes := []string{"digikala.com", "www.digikala.com", "divar.ir", "x.y.gov.ir", "ir", "shop.ایران", "xn--mgba3a4f16a", "a.xn--mgba3a4f16a", "WWW.Aparat.Com:443"}
	no := []string{"github.com", "notdigikala.com", "digikala.com.evil.net", "irr", "example.com", "", "fair"}
	for _, h := range yes {
		if !c.Listed(h) {
			t.Errorf("%q should be listed", h)
		}
	}
	for _, h := range no {
		if c.Listed(h) {
			t.Errorf("%q should not be listed", h)
		}
	}
	if got := NormalizeDomains([]string{" *.Example.com ", "example.com", "", "bad host", ".ایران"}); len(got) != 2 || got[0] != "example.com" || got[1] != "ایران" {
		t.Fatalf("NormalizeDomains: %q", got)
	}
}

func TestRouteDecisions(t *testing.T) {
	c := listedCfg()
	cases := []struct {
		mode, via, host string
		want            bool
		err             bool
	}{
		{ProxyListed, "", "divar.ir", true, false},
		{ProxyListed, ViaAuto, "github.com", false, false},
		{ProxyListed, ViaProxy, "github.com", true, false},
		{ProxyListed, ViaDirect, "divar.ir", false, false},
		{ProxyAll, "", "github.com", true, false},
		{ProxyAll, "", "localhost:3000", false, false},
		{ProxyAll, "", "127.0.0.1:8080", false, false},
		{ProxyAll, "", "192.168.1.5", false, false},
		{ProxyOff, "", "divar.ir", false, false},
		{ProxyOff, ViaProxy, "divar.ir", false, true},
		{ProxyListed, "iran", "divar.ir", false, true},
	}
	for _, tc := range cases {
		cc := *c
		cc.Mode = tc.mode
		r := &Route{Cfg: &cc, Via: tc.via}
		got, err := r.UseProxy(tc.host)
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("mode=%s via=%s host=%s: got %v,%v", tc.mode, tc.via, tc.host, got, err)
		}
	}
	// not configured at all
	r := &Route{Cfg: nil, Via: ViaProxy}
	if _, err := r.UseProxy("divar.ir"); err == nil {
		t.Fatal("forcing an unconfigured proxy must fail")
	}
	if use, err := (*Route)(nil).UseProxy("divar.ir"); use || err != nil {
		t.Fatal("no route = direct")
	}
}

// fakeUpstream is an HTTP proxy that answers absolute-form requests itself
// and records the credentials it saw.
func fakeUpstream(t *testing.T, seen chan<- string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Proxy-Authorization") + " " + r.URL.String()
		if r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("sark:pw-123456")) {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><head><title>via proxy</title></head><body><p>سلام from "+r.URL.Host+"</p></body></html>")
	}))
}

func cfgFor(t *testing.T, addr string, mode string) *ProxyConfig {
	h, p, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(p)
	return &ProxyConfig{Host: h, Port: port, User: "sark", Pass: "pw-123456", Mode: mode, Domains: []string{"site.ir"}}
}

func TestFetchThroughProxy(t *testing.T) {
	seen := make(chan string, 4)
	up := fakeUpstream(t, seen)
	defer up.Close()
	cfg := cfgFor(t, strings.TrimPrefix(up.URL, "http://"), ProxyListed)
	ctx := WithRoute(context.Background(), cfg, "")
	res, err := Fetch(ctx, "http://www.site.ir/page", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "via proxy" || !strings.Contains(res.Text, "www.site.ir") {
		t.Fatalf("%+v", res)
	}
	if s := <-seen; !strings.Contains(s, "http://www.site.ir/page") {
		t.Fatalf("upstream saw %q", s)
	}
	// wrong password: clear error, no direct fallback
	bad := *cfg
	bad.Pass = "nope-nope"
	_, err = Fetch(WithRoute(context.Background(), &bad, ViaProxy), "http://example.org/", false)
	<-seen
	if err == nil {
		t.Fatal("wrong password should fail")
	}
}

func TestFetchProxyUnreachable(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close() // nothing listens here now
	cfg := cfgFor(t, addr, ProxyAll)
	_, err := Fetch(WithRoute(context.Background(), cfg, ""), "https://example.org/", false)
	if err == nil || !strings.Contains(err.Error(), "exit proxy") || !strings.Contains(err.Error(), "not sent directly") {
		t.Fatalf("want a clear exit proxy error, got %v", err)
	}
	if _, err := Search(WithRoute(context.Background(), cfg, ""), "x", 3); err == nil || !strings.Contains(err.Error(), "exit proxy") {
		t.Fatalf("search: %v", err)
	}
	if _, _, _, err := browserProxy(WithRoute(context.Background(), cfg, ""), "https://example.org/"); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("browser preflight: %v", err)
	}
}

func TestForwarderPlainHTTP(t *testing.T) {
	seen := make(chan string, 4)
	up := fakeUpstream(t, seen)
	defer up.Close()
	f, err := startForwarder(&Route{Cfg: cfgFor(t, strings.TrimPrefix(up.URL, "http://"), ProxyAll)})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pu, _ := url.Parse("http://" + f.addr())
	cl := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}, Timeout: 5 * time.Second}
	resp, err := cl.Get("http://shop.site.ir/a")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "shop.site.ir") || f.Err() != nil {
		t.Fatalf("%d %q %v", resp.StatusCode, b, f.Err())
	}
	if s := <-seen; !strings.HasPrefix(s, "Basic ") {
		t.Fatalf("credentials not injected: %q", s)
	}
}

// Full chain for the browser: client (no credentials) -> forwarder ->
// real `sark proxy` (credentials checked) -> TLS site.
func TestForwarderConnectChain(t *testing.T) {
	orig := isLocalHost
	isLocalHost = func(string) bool { return false } // the test site is on 127.0.0.1
	defer func() { isLocalHost = orig }()
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls ok") }))
	defer site.Close()
	su, _ := url.Parse(site.URL)
	sport, _ := strconv.Atoi(su.Port())
	ps, err := proxyserver.New(proxyserver.Options{User: "sark", Pass: "pw-123456", Ports: map[int]bool{sport: true},
		Logf: func(string, ...any) {}, Guard: func(ip net.IP) error {
			if ip.IsLoopback() {
				return nil
			}
			return errors.New("test: loopback only")
		}})
	if err != nil {
		t.Fatal(err)
	}
	pln, _ := net.Listen("tcp", "127.0.0.1:0")
	go ps.Serve(pln)
	defer pln.Close()

	f, err := startForwarder(&Route{Cfg: cfgFor(t, pln.Addr().String(), ProxyAll), Via: ViaProxy})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pu, _ := url.Parse("http://" + f.addr())
	tr := site.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(pu)
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "tls ok" {
		t.Fatalf("got %q", b)
	}

	// wrong password is reported by the forwarder
	bad := cfgFor(t, pln.Addr().String(), ProxyAll)
	bad.Pass = "wrong-wrong"
	f2, _ := startForwarder(&Route{Cfg: bad, Via: ViaProxy})
	defer f2.Close()
	pu2, _ := url.Parse("http://" + f2.addr())
	tr2 := site.Client().Transport.(*http.Transport).Clone()
	tr2.Proxy = http.ProxyURL(pu2)
	if _, err := (&http.Client{Transport: tr2, Timeout: 5 * time.Second}).Get(site.URL); err == nil {
		t.Fatal("expected failure with wrong password")
	}
	if f2.Err() == nil || !strings.Contains(f2.Err().Error(), "407") {
		t.Fatalf("forwarder error: %v", f2.Err())
	}
}

// Real Chromium through the forwarder: listed hosts via the PAC go to the
// proxy, others go direct; "all" mode and the CDP session too.
// Run with SARK_TEST_CHROME=1 and chrome-headless-shell on PATH.
func TestBrowserThroughProxy(t *testing.T) {
	if os.Getenv("SARK_TEST_CHROME") == "" || Find() == "" {
		t.Skip("set SARK_TEST_CHROME=1 with chrome-headless-shell on PATH")
	}
	seen := make(chan string, 64)
	up := fakeUpstream(t, seen)
	defer up.Close()
	listed := cfgFor(t, strings.TrimPrefix(up.URL, "http://"), ProxyListed)

	res, err := Render(WithRoute(context.Background(), listed, ""), "http://shop.site.ir/x", 1500)
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "via proxy" || !strings.Contains(res.Text, "shop.site.ir") {
		t.Fatalf("listed host not proxied: %+v", res)
	}
	// a host that is not listed must not reach the proxy
	for len(seen) > 0 {
		<-seen
	}
	_, _ = Render(WithRoute(context.Background(), listed, ""), "http://not-listed.invalid/", 500)
	select {
	case s := <-seen:
		if strings.Contains(s, "not-listed.invalid") {
			t.Fatalf("unlisted host went through the proxy: %s", s)
		}
	default:
	}
	// forced via=proxy sends an unlisted host through it
	res, err = Render(WithRoute(context.Background(), listed, ViaProxy), "http://forced.example.org/", 1500)
	if err != nil || !strings.Contains(res.Text, "forced.example.org") {
		t.Fatalf("via=proxy: %v %+v", err, res)
	}
	// CDP session in "all" mode
	all := *listed
	all.Mode = ProxyAll
	sres, err := Session(WithRoute(context.Background(), &all, ""), "http://anything.example.net/", "desktop", nil, false)
	if err != nil || !strings.Contains(sres.Text, "anything.example.net") {
		t.Fatalf("session all-mode: %v %+v", err, sres)
	}
	// screenshot path takes the flags as well
	if _, _, err := Screenshot(WithRoute(context.Background(), &all, ""), "http://shot.example.net/", "phone", 0, 800); err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	// wrong password: clear error instead of a Chromium error page
	bad := all
	bad.Pass = "wrong-wrong"
	if _, err := Render(WithRoute(context.Background(), &bad, ""), "http://anything.example.net/", 800); err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("wrong password: %v", err)
	}
}

// Real HTTPS site through a real `sark proxy` with its default destination
// guard. Needs internet: SARK_TEST_NET=1 (and SARK_TEST_CHROME=1 for the browser part).
func TestRealProxyHTTPS(t *testing.T) {
	if os.Getenv("SARK_TEST_NET") == "" {
		t.Skip("set SARK_TEST_NET=1 (needs internet)")
	}
	ps, err := proxyserver.New(proxyserver.Options{User: "sark", Pass: "pw-123456", Logf: t.Logf, Verbose: true})
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go ps.Serve(ln)
	defer ln.Close()
	cfg := cfgFor(t, ln.Addr().String(), ProxyAll)
	ip, err := ProxyIP(context.Background(), cfg)
	if err != nil || net.ParseIP(ip) == nil {
		t.Fatalf("ProxyIP: %q %v", ip, err)
	}
	res, err := Fetch(WithRoute(context.Background(), cfg, ""), "https://example.com/", false)
	if err != nil || !strings.Contains(res.Title, "Example") {
		t.Fatalf("fetch: %v %+v", err, res)
	}
	if os.Getenv("SARK_TEST_CHROME") != "" && Find() != "" {
		r2, err := Render(WithRoute(context.Background(), cfg, ""), "https://example.com/", 1500)
		if err != nil || !strings.Contains(r2.Title, "Example") {
			t.Fatalf("render: %v %+v", err, r2)
		}
	}
}
