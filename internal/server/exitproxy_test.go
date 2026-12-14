package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/agent"
	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/config"
	"github.com/sahand363/sark/internal/proxyserver"
	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/store"
)

func testServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "secret.key")
	if err := secret.GenerateKeyFile(key); err != nil {
		t.Fatal(err)
	}
	box, err := secret.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	script, err := os.ReadFile("../../proxy-install.sh")
	if err != nil {
		t.Fatal(err)
	}
	proxyserver.InstallScript = script
	s := &Server{cfg: &config.Config{Domain: "panel.example.com", Port: 8686, Bind: "0.0.0.0"}, st: st, box: box,
		ag: agent.New(st, box), lim: newLimiter()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /proxy-setup/{token}/{file}", s.serveProxySetup)
	mux.HandleFunc("GET /api/exit-proxy", s.getExitProxy)
	mux.HandleFunc("PUT /api/exit-proxy", s.putExitProxy)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	mux.HandleFunc("POST /api/exit-proxy/setup", s.setupExitProxy)
	return s, mux
}

func do(t *testing.T, h http.Handler, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = "198.51.100.9:5555"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w, m
}

func TestExitProxySettingsAndSetup(t *testing.T) {
	s, h := testServer(t)
	// validation
	if w, _ := do(t, h, "PUT", "/api/exit-proxy", map[string]any{"host": "http://x y", "mode": "listed"}); w.Code != 400 {
		t.Fatalf("bad host accepted: %d", w.Code)
	}
	if w, _ := do(t, h, "PUT", "/api/exit-proxy", map[string]any{"mode": "listed"}); w.Code != 400 {
		t.Fatalf("mode on without host accepted: %d", w.Code)
	}
	if w, _ := do(t, h, "PUT", "/api/exit-proxy", map[string]any{"host": "proxy.example.net", "mode": "iran"}); w.Code != 400 {
		t.Fatalf("bad mode accepted: %d", w.Code)
	}
	w, v := do(t, h, "PUT", "/api/exit-proxy", map[string]any{"host": "https://proxy.example.net/", "port": 8443, "user": "sark",
		"mode": "listed", "allow_ip": "203.0.113.7", "domains": []string{"*.Digikala.com", "ir", "ایران", "digikala.com"}})
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if v["host"] != "proxy.example.net" || v["has_password"] != true || len(v["password"].(string)) != 24 {
		t.Fatalf("saved view: %v", v)
	}
	if d := v["domains"].([]any); len(d) != 3 {
		t.Fatalf("domains not normalized: %v", d)
	}
	pass := v["password"].(string)
	// the general settings form must not wipe it
	set, _ := s.st.GetSettings()
	stale := set
	stale.ExitProxy = store.DefaultExitProxy()
	if w, _ := do(t, h, "PUT", "/api/settings", stale); w.Code != 200 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	if set2, _ := s.st.GetSettings(); set2.ExitProxy.Host != "proxy.example.net" {
		t.Fatal("general settings save overwrote the exit proxy")
	}
	cfg := s.ag.ExitProxyConfig(set)
	if !cfg.Active() || cfg.Pass != pass || !cfg.Listed("www.digikala.com") {
		t.Fatalf("agent config: %+v", cfg)
	}

	// setup command
	w, r := do(t, h, "POST", "/api/exit-proxy/setup", nil)
	if w.Code != 200 {
		t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	primary := r["primary"].(string)
	m := regexp.MustCompile(`^curl -fsSL http://panel\.example\.com:8686/proxy-setup/([a-f0-9]{48})/install\.sh \| sudo bash$`).FindStringSubmatch(primary)
	if m == nil {
		t.Fatalf("primary: %q", primary)
	}
	fb := r["fallback"].(string)
	for _, want := range []string{"raw.githubusercontent.com/" + app.Repo + "/main/proxy-install.sh", "--port 8443", "--user sark", "--pass '" + pass + "'", "--allow 203.0.113.7"} {
		if !strings.Contains(fb, want) {
			t.Fatalf("fallback missing %q: %s", want, fb)
		}
	}
	tok := m[1]
	w, _ = do(t, h, "GET", "/proxy-setup/"+tok+"/install.sh", nil)
	if w.Code != 200 {
		t.Fatalf("install.sh: %d", w.Code)
	}
	script := w.Body.String()
	for _, want := range []string{"PRESET_PASS='" + pass + "'", "PRESET_ALLOW='203.0.113.7'", "PRESET_PORT='8443'", "set -euo pipefail"} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing %q", want)
		}
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated script does not parse: %v %s", err, out)
		}
	}
	if runtime.GOOS == "linux" {
		sum := regexp.MustCompile(`PRESET_BIN_SHA256='([a-f0-9]{64})'`).FindStringSubmatch(script)
		if sum == nil || !strings.Contains(script, "PRESET_BIN_URL='http://panel.example.com:8686/proxy-setup/"+tok+"/sark-linux-"+runtime.GOARCH+"'") {
			t.Fatal("script has no binary URL / checksum")
		}
		w, _ = do(t, h, "GET", "/proxy-setup/"+tok+"/sark-linux-"+runtime.GOARCH, nil)
		got := sha256.Sum256(w.Body.Bytes())
		if w.Code != 200 || hex.EncodeToString(got[:]) != sum[1] {
			t.Fatalf("binary: %d, checksum mismatch", w.Code)
		}
		other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH]
		if w, _ = do(t, h, "GET", "/proxy-setup/"+tok+"/sark-linux-"+other, nil); w.Code != 404 {
			t.Fatalf("other arch should 404, got %d", w.Code)
		}
	}
	if w, _ = do(t, h, "GET", "/proxy-setup/"+tok+"/secret.key", nil); w.Code != 404 {
		t.Fatalf("other files must 404, got %d", w.Code)
	}
	// fetch limit
	for i := 0; i < setupMaxFetch; i++ {
		w, _ = do(t, h, "GET", "/proxy-setup/"+tok+"/install.sh", nil)
	}
	if w.Code != http.StatusGone {
		t.Fatalf("fetch limit: got %d", w.Code)
	}
	// wrong token and expiry
	if w, _ = do(t, h, "GET", "/proxy-setup/"+strings.Repeat("a", 48)+"/install.sh", nil); w.Code != 404 {
		t.Fatalf("wrong token: %d", w.Code)
	}
	s.setup.mu.Lock()
	s.setup.cur.expires = time.Now().Add(-time.Second)
	s.setup.cur.fetches = map[string]int{}
	s.setup.mu.Unlock()
	if w, _ = do(t, h, "GET", "/proxy-setup/"+tok+"/install.sh", nil); w.Code != 404 {
		t.Fatalf("expired token: %d", w.Code)
	}
	// a new command replaces the old token
	do(t, h, "POST", "/api/exit-proxy/setup", nil)
	s.setup.mu.Lock()
	newTok := s.setup.cur.token
	s.setup.mu.Unlock()
	if newTok == tok {
		t.Fatal("token not replaced")
	}
}

func TestSetupTokenBruteForceLimited(t *testing.T) {
	_, h := testServer(t)
	var w *httptest.ResponseRecorder
	for i := 0; i < 6; i++ {
		w, _ = do(t, h, "GET", "/proxy-setup/"+strings.Repeat("b", 48)+"/install.sh", nil)
	}
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("repeated wrong tokens should be rate limited, got %d", w.Code)
	}
}
