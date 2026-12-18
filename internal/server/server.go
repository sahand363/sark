// Package server is the web panel: auth, JSON API, SSE streaming, static UI.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/sahand363/sark/internal/agent"
	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/config"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/pbot"
	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/syncer"
	"github.com/sahand363/sark/internal/tg"
	"github.com/sahand363/sark/web"
)

const sessionTTL = 14 * 24 * time.Hour

// Server holds shared state.
type Server struct {
	mu     sync.RWMutex
	cfg    *config.Config
	cfgMod time.Time

	st  *store.Store
	box *secret.Box
	ag  *agent.Agent
	tg  *tg.Bot
	pb  *pbot.Bot

	lim   *limiter
	setup setupState // exit-proxy setup download token

	opt  Options
	node *node.Client   // desktop mode: link to the online panel
	sync *syncer.Server // answers paired PCs (sync, online models)
	eng  *syncer.Engine // desktop mode: sync with the online panel

	certMu  sync.Mutex
	cert    *tls.Certificate
	certMod time.Time
}

func cookieName() string { return app.Name + "_session" }

// Run starts the server and blocks until ctx is done.
func Run(ctx context.Context) error { return RunWith(ctx, Options{}) }

// RunWith is Run with options (desktop mode).
func RunWith(ctx context.Context, opt Options) error {
	cfg, err := config.Load()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("config %s not found; run `%s setup` (or the installer) first", app.ConfigFile(), app.Name)
		}
		return err
	}
	if cfg.AdminHash == "" {
		return fmt.Errorf("no admin password set; run `%s menu` or `%s setup`", app.Name, app.Name)
	}
	box, err := secret.Load(app.KeyFile())
	if err != nil {
		return fmt.Errorf("load key file: %w", err)
	}
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if w := agent.SandboxWarning(); w != "" {
		log.Printf("WARNING: %s", w)
	}
	_ = st.ResetRunningStates()
	st.PruneSessions()
	ensureDefaultWorkspace(st, cfg)

	s := &Server{cfg: cfg, st: st, box: box, ag: agent.New(st, box), lim: newLimiter(), opt: opt}
	s.initSyncServer()
	if opt.Desktop {
		s.startNode(ctx)
	}
	s.ag.RecoverInboxes()
	s.fxFetcher().Current() // starts fetching the USD→Toman rate in the background
	s.tg = tg.New(st, box, s.ag)
	s.tg.Start()
	s.pb = pbot.New(st, box)
	s.pb.Start()
	if fi, err := os.Stat(app.ConfigFile()); err == nil {
		s.cfgMod = fi.ModTime()
	}
	go s.watchConfig(ctx)

	srv := &http.Server{
		Addr:              net.JoinHostPort(cfg.Bind, fmt.Sprint(cfg.Port)),
		Handler:           s.routes(),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       5 * time.Minute,
		// No ReadTimeout/WriteTimeout: SSE streams and slow models run for a long time.
	}
	useTLS := cfg.TLSEnabled()
	if useTLS {
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: s.getCert}
	}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	errc := make(chan error, 1)
	go func() {
		log.Printf("%s %s listening on %s (tls=%v)", app.Name, app.Version, srv.Addr, useTLS)
		if useTLS {
			errc <- srv.ServeTLS(ln, "", "")
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	if opt.Ready != nil {
		host := cfg.Bind
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		scheme := "http"
		if useTLS {
			scheme = "https"
		}
		opt.Ready(scheme + "://" + net.JoinHostPort(host, fmt.Sprint(cfg.Port)))
	}
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		s.ag.Browsers.CloseAll()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}

// ensureDefaultWorkspace adds <datadir>/workspace as an allowed dir on first run.
func ensureDefaultWorkspace(st *store.Store, cfg *config.Config) {
	set, err := st.GetSettings()
	if err != nil || len(set.AllowedDirs) > 0 {
		return
	}
	ws := cfg.DataDir + "/workspace"
	if err := os.MkdirAll(ws, 0o750); err != nil {
		return
	}
	set.AllowedDirs = []string{ws}
	_ = st.SaveSettings(set)
}

func (s *Server) config() *config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// watchConfig reloads config.json when the menu edits it; a changed admin
// user or password invalidates all sessions.
func (s *Server) watchConfig(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		fi, err := os.Stat(app.ConfigFile())
		if err != nil || !fi.ModTime().After(s.cfgMod) {
			continue
		}
		nc, err := config.Load()
		if err != nil {
			continue
		}
		s.mu.Lock()
		old := s.cfg
		s.cfg, s.cfgMod = nc, fi.ModTime()
		s.mu.Unlock()
		if old.AdminUser != nc.AdminUser || old.AdminHash != nc.AdminHash {
			_ = s.st.DeleteAllSessions()
			log.Printf("admin credentials changed; sessions cleared")
		}
		s.st.PruneSessions()
	}
}

func (s *Server) getCert(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	cfg := s.config()
	s.certMu.Lock()
	defer s.certMu.Unlock()
	fi, err := os.Stat(cfg.TLSCert)
	if err != nil {
		if s.cert != nil {
			return s.cert, nil
		}
		return nil, err
	}
	if s.cert == nil || fi.ModTime().After(s.certMod) {
		c, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			if s.cert != nil {
				return s.cert, nil
			}
			return nil, err
		}
		s.cert, s.certMod = &c, fi.ModTime()
	}
	return s.cert, nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(web.FS, "static")
	files := http.FileServer(http.FS(static))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"name": app.Name, "version": app.Version})
	})
	mux.HandleFunc("GET /proxy-setup/{token}/{file}", s.serveProxySetup) // token is the permission, no login
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/logout", s.handleLogout)
	mux.Handle("GET /api/devices/ws", s.ag.Devices.Handler()) // device token or pairing code, no panel login
	if s.opt.Desktop {
		mux.HandleFunc("GET /desktop/open", s.desktopOpen) // desktop key, loopback only
	}

	api := http.NewServeMux()
	api.HandleFunc("GET /api/me", s.handleMe)
	api.HandleFunc("GET /api/settings", s.getSettings)
	api.HandleFunc("PUT /api/settings", s.putSettings)
	api.HandleFunc("GET /api/providers", s.listProviders)
	api.HandleFunc("POST /api/providers", s.saveProvider)
	api.HandleFunc("PUT /api/providers/{id}", s.saveProvider)
	api.HandleFunc("DELETE /api/providers/{id}", s.deleteProvider)
	api.HandleFunc("POST /api/providers/{id}/test", s.testProvider)
	api.HandleFunc("GET /api/providers/{id}/models", s.providerModels)
	api.HandleFunc("POST /api/providers/preview-models", s.previewModels)
	api.HandleFunc("GET /api/providers/{id}/model-cards", s.modelCards)
	api.HandleFunc("GET /api/fx/usd-toman", s.usdToman)
	api.HandleFunc("POST /api/providers/{id}/model-test", s.testModel)
	api.HandleFunc("PUT /api/providers/{id}/model-enabled", s.setModelEnabled)
	api.HandleFunc("GET /api/servers", s.listServers)
	api.HandleFunc("POST /api/servers", s.saveServer)
	api.HandleFunc("PUT /api/servers/{id}", s.saveServer)
	api.HandleFunc("DELETE /api/servers/{id}", s.deleteServer)
	api.HandleFunc("POST /api/servers/{id}/test", s.testServer)
	api.HandleFunc("GET /api/projects", s.listProjects)
	api.HandleFunc("POST /api/projects", s.saveProject)
	api.HandleFunc("PUT /api/projects/{id}", s.saveProject)
	api.HandleFunc("DELETE /api/projects/{id}", s.deleteProject)
	api.HandleFunc("GET /api/chats", s.listChats)
	api.HandleFunc("POST /api/chats", s.createChat)
	api.HandleFunc("GET /api/chats/{id}", s.getChat)
	api.HandleFunc("GET /api/chats/{id}/messages", s.chatMessages)
	api.HandleFunc("PUT /api/chats/{id}", s.updateChat)
	api.HandleFunc("DELETE /api/chats/{id}", s.deleteChat)
	api.HandleFunc("POST /api/chats/{id}/send", s.sendMessage)
	api.HandleFunc("POST /api/chats/{id}/resume", s.resumeChat)
	api.HandleFunc("POST /api/chats/{id}/undo", s.undoChat)
	api.HandleFunc("POST /api/chats/{id}/stop", s.stopChat)
	api.HandleFunc("POST /api/chats/{id}/pause", s.pauseChat)
	api.HandleFunc("POST /api/chats/{id}/interrupt", s.interruptChat)
	api.HandleFunc("POST /api/chats/{id}/approve", s.approve)
	api.HandleFunc("GET /api/chats/{id}/stream", s.stream)
	api.HandleFunc("GET /api/chats/{id}/context", s.getChatContext)
	api.HandleFunc("GET /api/chats/{id}/usage", s.chatUsage)
	api.HandleFunc("POST /api/context/preview", s.previewDefaultContext)
	api.HandleFunc("PUT /api/chats/{id}/context", s.putChatContext)
	api.HandleFunc("GET /api/chats/{id}/inspect/{mid}", s.inspectMessage)
	api.HandleFunc("GET /api/traces", s.traces)
	api.HandleFunc("GET /api/host-info", s.hostInfo)
	api.HandleFunc("POST /api/default-model", s.applyDefaultModel)
	api.HandleFunc("GET /api/github", s.githubStatus)
	api.HandleFunc("GET /api/projects/{id}/files", s.listFiles)
	api.HandleFunc("GET /api/projects/{id}/file", s.readFile)
	api.HandleFunc("PUT /api/projects/{id}/file", s.writeFile)
	api.HandleFunc("GET /api/memories", s.listMemories)
	api.HandleFunc("POST /api/memories", s.saveMemory)
	api.HandleFunc("PUT /api/memories/{id}", s.saveMemory)
	api.HandleFunc("DELETE /api/memories/{id}", s.deleteMemory)
	api.HandleFunc("DELETE /api/memories", s.deleteAllMemories)
	api.HandleFunc("POST /api/memories/{id}/approve", s.approveMemory)
	api.HandleFunc("GET /api/browser", s.browserStatus)
	api.HandleFunc("POST /api/browser", s.browserAction)
	api.HandleFunc("PUT /api/github", s.putGitHubToken)
	api.HandleFunc("GET /api/exit-proxy", s.getExitProxy)
	api.HandleFunc("PUT /api/exit-proxy", s.putExitProxy)
	api.HandleFunc("POST /api/exit-proxy/setup", s.setupExitProxy)
	api.HandleFunc("POST /api/exit-proxy/test", s.testExitProxy)
	api.HandleFunc("GET /api/devices", s.listDevices)
	api.HandleFunc("POST /api/devices/pair-code", s.newPairCode)
	api.HandleFunc("DELETE /api/devices/pair-code", s.cancelPairCode)
	api.HandleFunc("PUT /api/devices/{id}", s.updateDevice)
	api.HandleFunc("DELETE /api/devices/{id}", s.revokeDevice)
	api.HandleFunc("GET /api/browser/prefs", s.getBrowserPrefs)
	api.HandleFunc("PUT /api/browser/prefs", s.putBrowserPrefs)
	api.HandleFunc("GET /api/extension.zip", s.extensionZip)
	api.HandleFunc("GET /api/chats/{id}/browser", s.chatBrowser)
	api.HandleFunc("PUT /api/chats/{id}/browser", s.setChatBrowser)
	api.HandleFunc("GET /api/telegram", s.telegramStatus)
	api.HandleFunc("PUT /api/telegram", s.putTelegram)
	api.HandleFunc("POST /api/telegram/unpair", s.unpairTelegram)
	api.HandleFunc("GET /api/persona", s.getPersona)
	api.HandleFunc("PUT /api/persona", s.putPersona)
	api.HandleFunc("GET /api/persona/users", s.personaUsers)
	api.HandleFunc("POST /api/persona/preview", s.personaPreview)
	api.HandleFunc("GET /api/persona/suggestions", s.personaSuggestions)
	api.HandleFunc("POST /api/persona/suggest", s.personaSuggest)
	api.HandleFunc("POST /api/persona/suggestions/{id}", s.personaDecide)
	api.HandleFunc("GET /api/persona/users/{id}/messages", s.personaMessages)
	api.HandleFunc("POST /api/persona/users/{id}/block", s.personaBlock)
	api.HandleFunc("POST /api/persona/users/{id}/owner", s.personaOwner)
	api.HandleFunc("POST /api/persona/stickers/clear", s.personaClearStickers)
	api.HandleFunc("DELETE /api/persona/users/{id}", s.personaDelete)
	api.HandleFunc("POST /api/projects/{id}/github-test", s.testProjectGitHub)
	if s.opt.Desktop {
		api.HandleFunc("GET /api/node", s.getNode)
		api.HandleFunc("PUT /api/node", s.putNode)
		api.HandleFunc("POST /api/node/pair", s.pairNode)
		api.HandleFunc("POST /api/node/unpair", s.unpairNode)
		api.HandleFunc("GET /api/sync", s.getSync)
		api.HandleFunc("PUT /api/sync", s.putSync)
		api.HandleFunc("POST /api/sync/now", s.syncNow)
	}
	mux.Handle("/api/", s.requireAuth(api))
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

// ---------- auth ----------

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func (s *Server) requireAuth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName())
		if err != nil || !s.st.ValidSession(hashToken(c.Value)) {
			httpError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		// CSRF: state-changing requests must carry a custom header, which
		// browsers will not send cross-origin without a CORS preflight.
		if r.Method != http.MethodGet && r.Header.Get("X-Requested-With") != app.Name {
			httpError(w, http.StatusForbidden, "missing CSRF header")
			return
		}
		h.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != app.Name {
		httpError(w, http.StatusForbidden, "missing CSRF header")
		return
	}
	ip := clientIP(r)
	if wait := s.lim.blocked(ip); wait > 0 {
		httpError(w, http.StatusTooManyRequests, fmt.Sprintf("too many attempts; try again in %ds", int(wait.Seconds())+1))
		return
	}
	var in struct{ Username, Password string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		httpError(w, http.StatusBadRequest, "bad request")
		return
	}
	if !s.config().CheckLogin(in.Username, in.Password) {
		s.lim.fail(ip)
		httpError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	s.lim.reset(ip)
	if err := s.newSession(w, r); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) newSession(w http.ResponseWriter, r *http.Request) error {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	if err := s.st.CreateSession(hashToken(tok), sessionTTL); err != nil {
		return err
	}
	same := http.SameSiteStrictMode
	if s.opt.Desktop {
		same = http.SameSiteLaxMode
	}
	// Desktop: Lax (not Strict) so the desktop link opened from the tray keeps the
	// cookie on its redirect; every state-changing call still needs the
	// CSRF header.
	http.SetCookie(w, &http.Cookie{Name: cookieName(), Value: tok, Path: "/", HttpOnly: true,
		Secure: r.TLS != nil, SameSite: same, MaxAge: int(sessionTTL.Seconds())})
	return nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName()); err == nil {
		_ = s.st.DeleteSession(hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName(), Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"user": s.config().AdminUser, "name": app.Name, "version": app.Version,
		"sandbox": agent.SandboxAvailable(), "sandbox_warning": agent.SandboxWarning(), "desktop": s.opt.Desktop, "os": runtime.GOOS})
}

// limiter: exponential lockout per IP after repeated failures.
type limiter struct {
	mu sync.Mutex
	m  map[string]*limEntry
}

type limEntry struct {
	fails int
	until time.Time
}

func newLimiter() *limiter { return &limiter{m: map[string]*limEntry{}} }

func (l *limiter) blocked(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.m[ip]; e != nil {
		return time.Until(e.until)
	}
	return 0
}

func (l *limiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.m[ip]
	if e == nil {
		e = &limEntry{}
		l.m[ip] = e
	}
	e.fails++
	if e.fails >= 5 {
		d := time.Minute << min(e.fails-5, 5) // 1m .. 32m
		e.until = time.Now().Add(d)
	}
}

func (l *limiter) reset(ip string) {
	l.mu.Lock()
	delete(l.m, ip)
	l.mu.Unlock()
}

// ---------- helpers ----------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(v); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func trim(s string) string { return strings.TrimSpace(s) }
