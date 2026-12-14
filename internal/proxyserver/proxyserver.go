// Package proxyserver is `sark proxy`: a small authenticated HTTP forward
// proxy (CONNECT for HTTPS, plain forwarding for HTTP) that a sark panel uses
// as its exit to the web. It refuses to reach the machine it runs on or any
// private network, and keeps no record of URLs (only host names, and only in
// verbose mode or on refusals).
package proxyserver

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Options configure the proxy.
type Options struct {
	User, Pass string
	Allow      []*net.IPNet       // clients allowed to connect (empty = everyone, still needs the password)
	Ports      map[int]bool       // destination ports allowed (default 80, 443)
	Deny       []*net.IPNet       // extra destinations to refuse (e.g. this server's NAT public IP)
	MaxConns   int                // concurrent client connections (default 256)
	Guard      func(net.IP) error // destination check on the IP actually dialed (default DefaultGuard)
	Verbose    bool               // log each tunnel's host
	Logf       func(string, ...any)
	DialTO     time.Duration // default 15s
	IdleTO     time.Duration // tunnel idle timeout, default 5m
}

// Server is a running proxy.
type Server struct {
	o    Options
	sem  chan struct{}
	tr   *http.Transport
	fail *failLimiter
	hs   *http.Server
}

// New validates options and builds a server.
func New(o Options) (*Server, error) {
	if o.User == "" || o.Pass == "" {
		return nil, errors.New("user and password are required")
	}
	if len(o.Pass) < 8 {
		return nil, errors.New("password must be at least 8 characters")
	}
	if len(o.Ports) == 0 {
		o.Ports = map[int]bool{80: true, 443: true}
	}
	if o.MaxConns <= 0 {
		o.MaxConns = 256
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	if o.DialTO <= 0 {
		o.DialTO = 15 * time.Second
	}
	if o.IdleTO <= 0 {
		o.IdleTO = 5 * time.Minute
	}
	if o.Guard == nil {
		local := NewLocalAddrs()
		deny := o.Deny
		o.Guard = func(ip net.IP) error {
			if err := DefaultGuard(ip); err != nil {
				return err
			}
			for _, n := range deny {
				if n.Contains(ip) {
					return errors.New("destination is denied")
				}
			}
			return local.Check(ip)
		}
	}
	s := &Server{o: o, sem: make(chan struct{}, o.MaxConns), fail: newFailLimiter()}
	s.tr = &http.Transport{
		Proxy:                 nil,
		DialContext:           s.dial,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConns:          32,
		DisableCompression:    true,
	}
	s.hs = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	return s, nil
}

// Serve accepts connections on ln until it is closed.
func (s *Server) Serve(ln net.Listener) error {
	return s.hs.Serve(&gateListener{Listener: ln, s: s})
}

// Shutdown stops the server.
func (s *Server) Shutdown(ctx context.Context) error { return s.hs.Shutdown(ctx) }

// ---------- client gate: allowlist and connection cap ----------

type gateListener struct {
	net.Listener
	s *Server
}

func (l *gateListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ip := remoteIP(c.RemoteAddr())
		if !l.s.clientAllowed(ip) || l.s.fail.blocked(ip.String()) {
			c.Close() // dropped without a word
			continue
		}
		select {
		case l.s.sem <- struct{}{}:
		default:
			c.Close() // at capacity
			continue
		}
		return &gateConn{Conn: c, release: func() { <-l.s.sem }}, nil
	}
}

type gateConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *gateConn) Close() error {
	c.once.Do(c.release)
	return c.Conn.Close()
}

func remoteIP(a net.Addr) net.IP {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.IP
	}
	h, _, _ := net.SplitHostPort(a.String())
	return net.ParseIP(h)
}

func (s *Server) clientAllowed(ip net.IP) bool {
	if len(s.o.Allow) == 0 {
		return true
	}
	if ip == nil {
		return false
	}
	for _, n := range s.o.Allow {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseCIDRs reads "1.2.3.4,10.0.0.0/8,2001:db8::1".
func ParseCIDRs(s string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if !strings.Contains(p, "/") {
			ip := net.ParseIP(p)
			if ip == nil {
				return nil, fmt.Errorf("invalid IP %q", p)
			}
			bits := 128
			if ip.To4() != nil {
				ip, bits = ip.To4(), 32
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, n, err := net.ParseCIDR(p)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q", p)
		}
		out = append(out, n)
	}
	return out, nil
}

// ---------- auth ----------

func (s *Server) authOK(h string) bool {
	const pfx = "Basic "
	if len(h) < len(pfx) || !strings.EqualFold(h[:len(pfx)], pfx) {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(h[len(pfx):]))
	if err != nil {
		return false
	}
	u, p, ok := strings.Cut(string(raw), ":")
	if !ok {
		return false
	}
	// compare fixed-size digests so neither length nor content leaks timing
	hu, wu := sha256.Sum256([]byte(u)), sha256.Sum256([]byte(s.o.User))
	hp, wp := sha256.Sum256([]byte(p)), sha256.Sum256([]byte(s.o.Pass))
	return subtle.ConstantTimeCompare(hu[:], wu[:])&subtle.ConstantTimeCompare(hp[:], wp[:]) == 1
}

// failLimiter blocks a client IP for 15 minutes after 10 wrong passwords
// within 15 minutes.
type failLimiter struct {
	mu sync.Mutex
	m  map[string]*failEntry
}

type failEntry struct {
	n     int
	first time.Time
	until time.Time
}

func newFailLimiter() *failLimiter { return &failLimiter{m: map[string]*failEntry{}} }

func (f *failLimiter) blocked(ip string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.m[ip]
	return e != nil && time.Now().Before(e.until)
}

func (f *failLimiter) failed(ip string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if len(f.m) > 10000 { // bounded memory
		for k, e := range f.m {
			if now.After(e.until) && now.Sub(e.first) > 15*time.Minute {
				delete(f.m, k)
			}
		}
	}
	e := f.m[ip]
	if e == nil || now.Sub(e.first) > 15*time.Minute {
		e = &failEntry{first: now}
		f.m[ip] = e
	}
	e.n++
	if e.n >= 10 {
		e.until = now.Add(15 * time.Minute)
		return true
	}
	return false
}

// ---------- destination guard ----------

var extraBlocked = mustCIDRs(
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
	"203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32",
	"::/96", "::1/128", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
)

func mustCIDRs(s ...string) []*net.IPNet {
	n, err := ParseCIDRs(strings.Join(s, ","))
	if err != nil {
		panic(err)
	}
	return n
}

// DefaultGuard refuses loopback, private (RFC 1918, CGNAT), link-local,
// multicast, unspecified, documentation/benchmark ranges, IPv6 ULA and
// site-local, and IPv4 addresses hidden in NAT64 / IPv4-mapped IPv6.
func DefaultGuard(ip net.IP) error {
	if ip == nil {
		return errors.New("no address")
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	} else if len(ip) == net.IPv6len && ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b && isZero(ip[4:12]) {
		// 64:ff9b::/96 NAT64: judge the embedded IPv4 address
		if err := DefaultGuard(net.IP(ip[12:16])); err != nil {
			return err
		}
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return errors.New("destination is a local or private address")
	}
	for _, n := range extraBlocked {
		if n.Contains(ip) {
			return errors.New("destination is a reserved address")
		}
	}
	return nil
}

func isZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// LocalAddrs refuses the IPs of this machine's interfaces (refreshed at most
// every 30 seconds).
type LocalAddrs struct {
	mu   sync.Mutex
	at   time.Time
	ips  map[string]bool
	err  error
	list func() ([]net.Addr, error)
}

// NewLocalAddrs reads the interface addresses with net.InterfaceAddrs.
func NewLocalAddrs() *LocalAddrs { return &LocalAddrs{list: net.InterfaceAddrs} }

// Check refuses ip when it belongs to this machine. When the interface
// list cannot be read, every destination is refused (fail closed).
func (l *LocalAddrs) Check(ip net.IP) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ips == nil || time.Since(l.at) > 30*time.Second {
		addrs, err := l.list()
		l.at, l.err = time.Now(), err
		if err == nil {
			l.ips = map[string]bool{}
			for _, a := range addrs {
				var aip net.IP
				switch v := a.(type) {
				case *net.IPNet:
					aip = v.IP
				case *net.IPAddr:
					aip = v.IP
				}
				if aip != nil {
					l.ips[aip.String()] = true
				}
			}
		}
	}
	if l.ips == nil {
		return fmt.Errorf("cannot read this server's own addresses: %v", l.err)
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if l.ips[ip.String()] {
		return errors.New("destination is this server")
	}
	return nil
}

// dial connects with the guard applied to the address actually dialed
// (after DNS resolution), so DNS rebinding cannot slip past it.
func (s *Server) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: s.o.DialTO, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		h, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(h)
		if ip == nil {
			return errors.New("bad address")
		}
		if err := s.o.Guard(ip); err != nil {
			return &guardError{err}
		}
		return nil
	}}
	return d.DialContext(ctx, network, addr)
}

type guardError struct{ err error }

func (g *guardError) Error() string { return g.err.Error() }

func isGuard(err error) bool {
	var g *guardError
	return errors.As(err, &g)
}

func (s *Server) portOK(hostport, defPort string) (string, bool) {
	h, p, err := net.SplitHostPort(hostport)
	if err != nil {
		h, p = strings.Trim(hostport, "[]"), defPort
	}
	n, err := strconv.Atoi(p)
	if err != nil || h == "" || !s.o.Ports[n] {
		return "", false
	}
	return net.JoinHostPort(h, p), true
}

// ---------- requests ----------

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(addrOf(r.RemoteAddr))
	ipStr := ""
	if ip != nil {
		ipStr = ip.String()
	}
	if !s.authOK(r.Header.Get("Proxy-Authorization")) {
		if s.fail.failed(ipStr) {
			s.o.Logf("client %s blocked for 15 minutes after repeated wrong passwords", ipStr)
		}
		w.Header().Set("Proxy-Authenticate", `Basic realm="proxy"`)
		w.Header().Set("Connection", "close")
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		s.connect(w, r, ipStr)
		return
	}
	s.forward(w, r, ipStr)
}

func addrOf(s string) net.Addr {
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		return &net.TCPAddr{}
	}
	port, _ := strconv.Atoi(p)
	return &net.TCPAddr{IP: net.ParseIP(h), Port: port}
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request, client string) {
	target, ok := s.portOK(r.Host, "443")
	if !ok {
		s.o.Logf("refused CONNECT %s from %s: port not allowed", hostOf(r.Host), client)
		http.Error(w, "destination port not allowed", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.o.DialTO)
	up, err := s.dial(ctx, "tcp", target)
	cancel()
	if err != nil {
		if isGuard(err) {
			s.o.Logf("refused CONNECT %s from %s: %v", hostOf(target), client, unwrapGuard(err))
			http.Error(w, "destination not allowed", http.StatusForbidden)
			return
		}
		http.Error(w, "could not reach destination", http.StatusBadGateway)
		return
	}
	defer up.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	cc, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer cc.Close()
	if s.o.Verbose {
		s.o.Logf("tunnel %s from %s", hostOf(target), client)
	}
	_ = cc.SetDeadline(time.Time{})
	if _, err := io.WriteString(cc, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	s.splice(cc, brw.Reader, up)
}

func unwrapGuard(err error) error {
	var g *guardError
	if errors.As(err, &g) {
		return g.err
	}
	return err
}

func hostOf(hp string) string {
	if h, _, err := net.SplitHostPort(hp); err == nil {
		return h
	}
	return hp
}

// splice relays bytes both ways; a tunnel idle for IdleTO is closed.
func (s *Server) splice(client net.Conn, cr *bufio.Reader, up net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst net.Conn, src io.Reader, srcConn net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			_ = srcConn.SetReadDeadline(time.Now().Add(s.o.IdleTO))
			n, err := src.Read(buf)
			if n > 0 {
				_ = dst.SetWriteDeadline(time.Now().Add(s.o.IdleTO))
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		if t, ok := dst.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go cp(up, cr, client)
	go cp(client, up, up)
	<-done
	// give the other direction a moment to finish, then tear down
	select {
	case <-done:
	case <-time.After(s.o.IdleTO):
	}
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (s *Server) forward(w http.ResponseWriter, r *http.Request, client string) {
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "only absolute http:// URLs (use CONNECT for https)", http.StatusBadRequest)
		return
	}
	if _, ok := s.portOK(r.URL.Host, "80"); !ok {
		s.o.Logf("refused %s from %s: port not allowed", hostOf(r.URL.Host), client)
		http.Error(w, "destination port not allowed", http.StatusForbidden)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	if c := r.Header.Get("Connection"); c != "" {
		for _, f := range strings.Split(c, ",") {
			out.Header.Del(strings.TrimSpace(f))
		}
	}
	if s.o.Verbose {
		s.o.Logf("http %s from %s", hostOf(r.URL.Host), client)
	}
	resp, err := s.tr.RoundTrip(out)
	if err != nil {
		if isGuard(err) {
			s.o.Logf("refused %s from %s: %v", hostOf(r.URL.Host), client, unwrapGuard(err))
			http.Error(w, "destination not allowed", http.StatusForbidden)
			return
		}
		http.Error(w, "could not reach destination", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// InstallScript is proxy-install.sh, set by package main (embedded at build
// time). The panel serves a filled-in copy of it.
var InstallScript []byte
