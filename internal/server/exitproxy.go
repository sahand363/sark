package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/proxyserver"
	"github.com/sahand363/sark/internal/pubip"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/webtool"
)

// Exit proxy ("Browse through another server"): settings, the setup command
// for the other server, and a test. The other server runs `sark proxy`.

const (
	setupTTL      = 30 * time.Minute
	setupMaxFetch = 5 // per file, per token
)

// setupToken is a short-lived, single-purpose download permission for the
// installer and binary. Only one exists at a time.
type setupToken struct {
	token   string
	expires time.Time
	script  []byte // filled-in installer
	binPath string
	binArch string
	fetches map[string]int
}

type setupState struct {
	mu  sync.Mutex
	cur *setupToken
}

var (
	userRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	hostRe  = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)
	tokenRe = regexp.MustCompile(`^[a-f0-9]{48}$`)
	passRe  = regexp.MustCompile(`^[A-Za-z0-9._~@#%^*+=:,-]{8,128}$`) // also safe in shell and systemd files
)

func randomPassword(n int) string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, n)
	for i := range b {
		v, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[v.Int64()]
	}
	return string(b)
}

// ensureExitPass returns the saved password, creating one when none exists.
func (s *Server) ensureExitPass() (string, error) {
	p, err := s.ag.ExitProxyPass()
	if err != nil {
		return "", err
	}
	if p != "" {
		return p, nil
	}
	p = randomPassword(24)
	return p, s.ag.SetExitProxyPass(p)
}

func (s *Server) exitProxyView(ctx context.Context, ep store.ExitProxy) map[string]any {
	pass, _ := s.ag.ExitProxyPass()
	return map[string]any{"host": ep.Host, "port": ep.Port, "user": ep.User, "mode": ep.Mode, "domains": ep.Domains,
		"allow_ip": ep.AllowIP, "has_password": pass != "", "password": pass,
		"default_domains": webtool.DefaultProxyDomains()}
}

func (s *Server) getExitProxy(w http.ResponseWriter, r *http.Request) {
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, s.exitProxyView(r.Context(), set.ExitProxy))
}

// validHost accepts a host name or an IP (no scheme, no port).
func validHost(h string) bool {
	if h == "" {
		return true
	}
	if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
		return true
	}
	return hostRe.MatchString(h) && !strings.HasPrefix(h, "-") && strings.Contains(h, ".")
}

func (s *Server) putExitProxy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		store.ExitProxy
		Password      string `json:"password"`
		NewPassword   bool   `json:"new_password"`
		ResetDomains  bool   `json:"reset_domains"`
		DomainsAsText string `json:"domains_text"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	ep := in.ExitProxy
	ep.Host = strings.Trim(trim(ep.Host), "[]")
	for _, p := range []string{"http://", "https://"} {
		ep.Host = strings.TrimPrefix(ep.Host, p)
	}
	ep.Host = strings.TrimRight(ep.Host, "/")
	if !validHost(ep.Host) {
		httpError(w, 400, "host must be a host name or IP address (no http://, no port)")
		return
	}
	if ep.Port == 0 {
		ep.Port = 8443
	}
	if ep.Port < 1 || ep.Port > 65535 {
		httpError(w, 400, "invalid port")
		return
	}
	ep.User = trim(ep.User)
	if ep.User == "" {
		ep.User = "sark"
	}
	if !userRe.MatchString(ep.User) {
		httpError(w, 400, "user: letters, digits, . _ - only (max 32)")
		return
	}
	switch ep.Mode {
	case webtool.ProxyOff, webtool.ProxyListed, webtool.ProxyAll:
	case "":
		ep.Mode = webtool.ProxyOff
	default:
		httpError(w, 400, "mode must be off, listed or all")
		return
	}
	if in.DomainsAsText != "" {
		ep.Domains = strings.FieldsFunc(in.DomainsAsText, func(r rune) bool { return r == '\n' || r == ',' || r == ' ' || r == '\r' || r == '\t' })
	}
	if in.ResetDomains {
		ep.Domains = webtool.DefaultProxyDomains()
	}
	ep.Domains = webtool.NormalizeDomains(ep.Domains)
	if len(ep.Domains) > 500 {
		httpError(w, 400, "at most 500 listed sites")
		return
	}
	ep.AllowIP = strings.ReplaceAll(trim(ep.AllowIP), " ", "")
	if ep.AllowIP != "" {
		if _, err := proxyserver.ParseCIDRs(ep.AllowIP); err != nil {
			httpError(w, 400, "allowed sark IP: "+err.Error())
			return
		}
	}
	in.Password = trim(in.Password)
	switch {
	case in.NewPassword:
		if err := s.ag.SetExitProxyPass(randomPassword(24)); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	case in.Password != "":
		if !passRe.MatchString(in.Password) {
			httpError(w, 400, "password: 8-128 characters; letters, digits and . _ ~ @ # % ^ * + = : , - only")
			return
		}
		if err := s.ag.SetExitProxyPass(in.Password); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	default:
		if _, err := s.ensureExitPass(); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	}
	if ep.Mode != webtool.ProxyOff && ep.Host == "" {
		httpError(w, 400, "enter the other server's host or IP before turning the proxy on")
		return
	}
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	set.ExitProxy = ep
	if err := s.st.SaveSettings(set); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, s.exitProxyView(r.Context(), ep))
}

// testExitProxy loads an IP-echo page through the proxy.
func (s *Server) testExitProxy(w http.ResponseWriter, r *http.Request) {
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	cfg := s.ag.ExitProxyConfig(set)
	if !cfg.Configured() {
		writeJSON(w, map[string]any{"ok": false, "error": "Enter the host, port and password, save, then test."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	ip, err := webtool.ProxyIP(ctx, cfg)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	direct := pubip.Detect(ctx)
	writeJSON(w, map[string]any{"ok": true, "ip": ip, "direct_ip": direct, "same": direct != "" && direct == ip})
}

// ---------- setup command ----------

// exePath is the binary the panel offers for download: the installed one,
// or the running executable.
func exePath() string {
	if fi, err := os.Stat(app.BinPath()); err == nil && fi.Mode().IsRegular() {
		return app.BinPath()
	}
	p, _ := os.Executable()
	return p
}

var shaCache struct {
	sync.Mutex
	key, sum string
}

func fileSHA256(p string) (string, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("%s|%d|%d", p, fi.Size(), fi.ModTime().UnixNano())
	shaCache.Lock()
	defer shaCache.Unlock()
	if shaCache.key == key {
		return shaCache.sum, nil
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	shaCache.key, shaCache.sum = key, hex.EncodeToString(h.Sum(nil))
	return shaCache.sum, nil
}

func shQuote(v string) string { return "'" + strings.ReplaceAll(v, "'", `'"'"'`) + "'" }

// releaseVersion is the GitHub release the fallback should install: this
// build's own tag when it looks like one, otherwise the latest.
func releaseVersion() string {
	if regexp.MustCompile(`^v\d+\.\d+\.\d+$`).MatchString(app.Version) {
		return app.Version
	}
	return ""
}

// buildInstallScript fills in proxy-install.sh with the settings and the
// panel's download URL and checksum.
func buildInstallScript(tmpl []byte, vars [][2]string) []byte {
	body := tmpl
	if bytes.HasPrefix(body, []byte("#!")) {
		if i := bytes.IndexByte(body, '\n'); i >= 0 {
			body = body[i+1:]
		}
	}
	var b bytes.Buffer
	b.WriteString("#!/usr/bin/env bash\n# Generated by the " + app.Name + " panel (Settings > Exit proxy). The download link inside expires 30 minutes after it was made.\n")
	for _, kv := range vars {
		b.WriteString(kv[0] + "=" + shQuote(kv[1]) + "\n")
	}
	b.Write(body)
	return b.Bytes()
}

func (s *Server) panelBase(ctx context.Context) (base, warn string) {
	cfg := s.config()
	scheme, host := "http", cfg.Domain
	if cfg.TLSEnabled() {
		scheme = "https"
	}
	if host == "" {
		host = pubip.Detect(ctx)
		if host == "" {
			host = "SARK_SERVER_IP"
			warn = "Could not detect this server's public IP; replace SARK_SERVER_IP in the command."
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if cfg.LocalOnly() {
		warn = "The panel listens on 127.0.0.1 only, so the other server cannot download from it. Use the GitHub command, or make the panel public (menu → Panel access)."
	} else if scheme == "http" {
		warn = "The panel uses plain HTTP, so this download (which contains the proxy password) is not encrypted. Prefer HTTPS (menu → Issue SSL certificate)."
	}
	return fmt.Sprintf("%s://%s:%d", scheme, host, cfg.Port), warn
}

func (s *Server) setupExitProxy(w http.ResponseWriter, r *http.Request) {
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	ep := set.ExitProxy
	pass, err := s.ensureExitPass()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	if len(proxyserver.InstallScript) == 0 {
		httpError(w, 500, "this build has no embedded installer")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	allow := ep.AllowIP
	var notes []string
	if allow == "" {
		allow = pubip.Detect(ctx)
		if allow == "" {
			notes = append(notes, "Could not detect this server's public IP, so the proxy will accept any client that has the password. Enter it under \"Allowed sark IP\" to restrict it.")
		}
	}
	base, warn := s.panelBase(ctx)
	if warn != "" {
		notes = append(notes, warn)
	}
	tb := make([]byte, 24)
	_, _ = rand.Read(tb)
	tok := hex.EncodeToString(tb)
	t := &setupToken{token: tok, expires: time.Now().Add(setupTTL), fetches: map[string]int{}}
	vars := [][2]string{{"PRESET_PORT", strconv.Itoa(ep.Port)}, {"PRESET_USER", ep.User}, {"PRESET_PASS", pass},
		{"PRESET_ALLOW", allow}, {"PRESET_VERSION", releaseVersion()}}
	if runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") {
		p := exePath()
		if sum, err := fileSHA256(p); err == nil {
			t.binPath, t.binArch = p, runtime.GOARCH
			vars = append(vars, [2]string{"PRESET_BIN_URL", base + "/proxy-setup/" + tok + "/" + app.Name + "-linux-" + runtime.GOARCH},
				[2]string{"PRESET_BIN_ARCH", runtime.GOARCH}, [2]string{"PRESET_BIN_SHA256", sum})
		}
	}
	t.script = buildInstallScript(proxyserver.InstallScript, vars)
	s.setup.mu.Lock()
	s.setup.cur = t
	s.setup.mu.Unlock()

	// piped into "sudo bash -s --": process substitution (bash <(…)) breaks under sudo
	fallback := fmt.Sprintf("curl -fsSL https://raw.githubusercontent.com/%s/main/proxy-install.sh | sudo bash -s -- --port %d --user %s --pass %s",
		app.Repo, ep.Port, ep.User, shQuote(pass))
	if allow != "" {
		fallback += " --allow " + allow
	}
	if v := releaseVersion(); v != "" {
		fallback += " --version " + v
	}
	writeJSON(w, map[string]any{
		"primary":    "curl -fsSL " + base + "/proxy-setup/" + tok + "/install.sh | sudo bash",
		"fallback":   fallback,
		"uninstall":  "sudo /usr/local/sbin/sark-proxy-uninstall",
		"expires_at": t.expires.Unix(),
		"allow_ip":   allow,
		"bin_arch":   t.binArch,
		"notes":      notes,
	})
}

// serveProxySetup serves the installer and binary for a valid token. No
// login: the token is the permission. Wrong tokens count as failed logins.
func (s *Server) serveProxySetup(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if wait := s.lim.blocked(ip); wait > 0 {
		http.Error(w, "too many attempts", http.StatusTooManyRequests)
		return
	}
	tok, file := r.PathValue("token"), r.PathValue("file")
	s.setup.mu.Lock()
	t := s.setup.cur
	valid := t != nil && tokenRe.MatchString(tok) && subtle.ConstantTimeCompare([]byte(tok), []byte(t.token)) == 1 && time.Now().Before(t.expires)
	if !valid {
		s.setup.mu.Unlock()
		s.lim.fail(ip)
		http.Error(w, "this setup link is invalid or expired; generate a new command in the panel", http.StatusNotFound)
		return
	}
	binName := ""
	if t.binArch != "" {
		binName = app.Name + "-linux-" + t.binArch
	}
	if file != "install.sh" && (binName == "" || file != binName) {
		s.setup.mu.Unlock()
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if t.fetches[file] >= setupMaxFetch {
		s.setup.mu.Unlock()
		http.Error(w, "this setup link was used too often; generate a new command in the panel", http.StatusGone)
		return
	}
	t.fetches[file]++
	script, binPath := t.script, t.binPath
	s.setup.mu.Unlock()

	w.Header().Set("Cache-Control", "no-store")
	if file == "install.sh" {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		_, _ = w.Write(script)
		return
	}
	f, err := os.Open(binPath)
	if err != nil {
		http.Error(w, "binary not available", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		http.Error(w, "binary not available", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, file, fi.ModTime(), f)
}
