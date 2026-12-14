package proxyserver

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func auth(u, p string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+p)) }

func start(t *testing.T, o Options) (string, *Server) {
	t.Helper()
	if o.User == "" {
		o.User, o.Pass = "sark", "correct-horse-battery"
	}
	o.Logf = func(string, ...any) {}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String(), s
}

// rawConnect sends a CONNECT and returns the status code (0 = connection dropped).
func rawConnect(t *testing.T, proxy, target, authz string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.DialTimeout("tcp", proxy, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if authz != "" {
		req += "Proxy-Authorization: " + authz + "\r\n"
	}
	if _, err := io.WriteString(c, req+"\r\n"); err != nil {
		return 0, c, nil
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil {
		return 0, c, br
	}
	return resp.StatusCode, c, br
}

func TestAuth(t *testing.T) {
	s, _ := New(Options{User: "sark", Pass: "correct-horse-battery", Logf: func(string, ...any) {}})
	cases := map[string]bool{
		auth("sark", "correct-horse-battery"):                                              true,
		"basic " + base64.StdEncoding.EncodeToString([]byte("sark:correct-horse-battery")): true,
		auth("sark", "wrong"):                  false,
		auth("other", "correct-horse-battery"): false,
		auth("sark", "correct-horse-battery "): false,
		"Bearer x":                             false,
		"Basic !!!":                            false,
		"":                                     false,
		"Basic " + base64.StdEncoding.EncodeToString([]byte("sarkcorrect-horse-battery")): false,
	}
	for h, want := range cases {
		if got := s.authOK(h); got != want {
			t.Errorf("authOK(%q) = %v, want %v", h, got, want)
		}
	}
	if _, err := New(Options{User: "a", Pass: "short"}); err == nil {
		t.Fatal("short password should be refused")
	}
}

func TestAuthOverTheWire(t *testing.T) {
	addr, _ := start(t, Options{})
	code, c, _ := rawConnect(t, addr, "example.com:443", auth("sark", "nope"))
	c.Close()
	if code != http.StatusProxyAuthRequired {
		t.Fatalf("wrong password: got %d", code)
	}
	code, c, _ = rawConnect(t, addr, "example.com:443", "")
	c.Close()
	if code != http.StatusProxyAuthRequired {
		t.Fatalf("no password: got %d", code)
	}
}

func TestAllowlist(t *testing.T) {
	allow, _ := ParseCIDRs("203.0.113.7,10.0.0.0/8")
	addr, s := start(t, Options{Allow: allow})
	code, c, _ := rawConnect(t, addr, "example.com:443", auth("sark", "correct-horse-battery"))
	c.Close()
	if code != 0 {
		t.Fatalf("client 127.0.0.1 is not allowed and should be dropped, got HTTP %d", code)
	}
	for ip, want := range map[string]bool{"203.0.113.7": true, "10.1.2.3": true, "203.0.113.8": false, "::1": false} {
		if got := s.clientAllowed(net.ParseIP(ip)); got != want {
			t.Errorf("clientAllowed(%s) = %v", ip, got)
		}
	}
	if _, err := ParseCIDRs("1.2.3.4,nonsense"); err == nil {
		t.Fatal("bad allow entry should fail")
	}
}

func TestDefaultGuard(t *testing.T) {
	bad := []string{"127.0.0.1", "127.8.9.1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "100.64.0.1", "100.127.255.254",
		"169.254.169.254", "224.0.0.1", "0.0.0.0", "255.255.255.255", "::1", "::", "fd00::1", "fc00::5", "fe80::1",
		"ff02::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::7f00:1", "64:ff9b::a00:1", "198.18.0.1", "240.0.0.1"}
	for _, s := range bad {
		if DefaultGuard(net.ParseIP(s)) == nil {
			t.Errorf("%s should be refused", s)
		}
	}
	good := []string{"1.1.1.1", "8.8.8.8", "185.143.233.1", "2606:4700:4700::1111", "100.128.0.1", "64:ff9b::808:808"}
	for _, s := range good {
		if err := DefaultGuard(net.ParseIP(s)); err != nil {
			t.Errorf("%s should be allowed: %v", s, err)
		}
	}
}

func TestLocalAddrs(t *testing.T) {
	l := &LocalAddrs{list: func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("185.1.2.3"), Mask: net.CIDRMask(24, 32)}}, nil
	}}
	if l.Check(net.ParseIP("185.1.2.3")) == nil || l.Check(net.ParseIP("::ffff:185.1.2.3")) == nil {
		t.Fatal("own interface address must be refused")
	}
	if err := l.Check(net.ParseIP("185.1.2.4")); err != nil {
		t.Fatal(err)
	}
	broken := &LocalAddrs{list: func() ([]net.Addr, error) { return nil, errors.New("no netlink") }}
	if broken.Check(net.ParseIP("1.1.1.1")) == nil {
		t.Fatal("must fail closed when interfaces cannot be read")
	}
}

func TestConnectToLoopbackRefused(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secret") }))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	port, _ := strconv.Atoi(u.Port())
	// the port is allowed, so only the destination guard can stop it
	addr, _ := start(t, Options{Ports: map[int]bool{port: true}})
	for _, target := range []string{u.Host, "localhost:" + u.Port(), "[::1]:" + u.Port()} {
		code, c, _ := rawConnect(t, addr, target, auth("sark", "correct-horse-battery"))
		c.Close()
		if code != http.StatusForbidden && !(strings.HasPrefix(target, "[::1]") && code == http.StatusBadGateway) {
			t.Fatalf("CONNECT %s: got %d, want 403", target, code)
		}
	}
	// plain HTTP forwarding is guarded too
	pu, _ := url.Parse("http://sark:correct-horse-battery@" + addr)
	cl := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := cl.Get(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || strings.Contains(string(b), "secret") {
		t.Fatalf("plain http to loopback: %d %q", resp.StatusCode, b)
	}
}

func TestPortsRestricted(t *testing.T) {
	addr, _ := start(t, Options{})
	code, c, _ := rawConnect(t, addr, "example.com:22", auth("sark", "correct-horse-battery"))
	c.Close()
	if code != http.StatusForbidden {
		t.Fatalf("port 22: got %d", code)
	}
}

func TestConnectHappyPath(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "hello through tunnel %s", r.URL.Path)
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	port, _ := strconv.Atoi(u.Port())
	allowLoop := func(ip net.IP) error {
		if ip.IsLoopback() {
			return nil
		}
		return errors.New("only loopback in this test")
	}
	addr, _ := start(t, Options{Ports: map[int]bool{port: true}, Guard: allowLoop})

	// via Go's own proxy client (CONNECT + TLS through the tunnel)
	pu, _ := url.Parse("http://sark:correct-horse-battery@" + addr)
	tr := up.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(pu)
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get(up.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "hello through tunnel /x" {
		t.Fatalf("got %q", b)
	}

	// and by hand, to check the raw CONNECT response
	code, c, br := rawConnect(t, addr, u.Host, auth("sark", "correct-horse-battery"))
	defer c.Close()
	if code != 200 {
		t.Fatalf("CONNECT: %d", code)
	}
	tc := tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{InsecureSkipVerify: true})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func TestConnCap(t *testing.T) {
	addr, _ := start(t, Options{MaxConns: 1})
	c1, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	time.Sleep(100 * time.Millisecond)
	c2, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(c2, "GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n")
	buf := make([]byte, 16)
	if n, _ := c2.Read(buf); n != 0 {
		t.Fatalf("second connection over the cap should be closed, read %q", buf[:n])
	}
}
