package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/syncer"
)

// Desktop mode (sark desktop, the Windows app): the panel listens on
// localhost only, the browser opens through a link with the desktop key
// (no password to type), and the node client links this PC to an online
// sark panel (Settings > Online server).

// Options change how Run behaves.
type Options struct {
	// Desktop turns on desktop mode.
	Desktop bool
	// DesktopKey opens the panel without a password from this PC
	// (/desktop/open?k=...). Required in desktop mode.
	DesktopKey string
	// Ready is called with the panel's base URL once it listens.
	Ready func(baseURL string)
	// Node receives the node client so the tray can show its status.
	Node func(*node.Client)
}

const (
	kvNodeConfig = "node_config"
	kvNodeToken  = "node_token" // encrypted
)

func isLoopback(r *http.Request) bool {
	ip := net.ParseIP(clientIP(r))
	return ip != nil && ip.IsLoopback()
}

// desktopOpen signs the browser in when it brings the desktop key from this PC.
func (s *Server) desktopOpen(w http.ResponseWriter, r *http.Request) {
	k := r.URL.Query().Get("k")
	if !isLoopback(r) || s.opt.DesktopKey == "" || subtle.ConstantTimeCompare([]byte(k), []byte(s.opt.DesktopKey)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := s.newSession(w, r); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) loadNodeConfig() (node.Config, string) {
	var cfg node.Config
	if v, _ := s.st.GetKV(kvNodeConfig); v != "" {
		_ = json.Unmarshal([]byte(v), &cfg)
	}
	if cfg.Name == "" {
		cfg.Name, _ = os.Hostname()
	}
	if cfg.ModelURL == "" {
		cfg.ModelURL = node.DefaultModelURL
		cfg.Models = true
	}
	_ = cfg.Normalize()
	enc, _ := s.st.GetKV(kvNodeToken)
	tok, _ := s.box.Decrypt(enc)
	return cfg, tok
}

func (s *Server) saveNodeToken(tok string) error {
	enc, err := s.box.Encrypt(tok)
	if err != nil {
		return err
	}
	return s.st.SetKV(kvNodeToken, enc)
}

func (s *Server) startNode(ctx context.Context) {
	cfg, tok := s.loadNodeConfig()
	s.node = node.NewClient(cfg, tok)
	s.node.Version = app.Version
	s.node.SaveToken = s.saveNodeToken
	s.eng = syncer.NewEngine(s.st, s.box, s.node)
	s.eng.ServerURL = func() string { c, _ := s.loadNodeConfig(); return c.ServerURL }
	s.node.OnOnline = s.eng.Kick
	llm.Online = s.eng.Hooks()
	s.ag.BeforeRun, s.ag.AfterRun = s.eng.BeforeRun, s.eng.AfterRun
	go s.eng.Run(ctx)
	go s.node.Run(ctx)
	if s.opt.Node != nil {
		s.opt.Node(s.node)
	}
}

type nodeView struct {
	Config  node.Config   `json:"config"`
	Status  node.Status   `json:"status"`
	Folders []node.Folder `json:"usable_folders"`
}

func (s *Server) nodeView() nodeView {
	cfg, _ := s.loadNodeConfig()
	return nodeView{Config: cfg, Status: s.node.Status(), Folders: s.node.Folders()}
}

func (s *Server) getNode(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.nodeView())
}

// putNode saves the node settings (folders, models, run mode, server URL).
func (s *Server) putNode(w http.ResponseWriter, r *http.Request) {
	var in node.Config
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	if err := in.Normalize(); err != nil {
		httpError(w, 400, err.Error())
		return
	}
	for _, f := range in.Folders {
		if fi, err := os.Stat(f.Path); err != nil || !fi.IsDir() {
			httpError(w, 400, "not a folder on this PC: "+f.Path)
			return
		}
	}
	b, _ := json.Marshal(in)
	if err := s.st.SetKV(kvNodeConfig, string(b)); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	_, tok := s.loadNodeConfig()
	s.node.Update(in, tok)
	writeJSON(w, s.nodeView())
}

// pairNode connects to the online panel with a one-time pairing code.
func (s *Server) pairNode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ServerURL   string `json:"server_url"`
		Code        string `json:"code"`
		Name        string `json:"name"`
		InsecureTLS bool   `json:"insecure_tls"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	cfg, _ := s.loadNodeConfig()
	cfg.ServerURL, cfg.InsecureTLS, cfg.Enabled = in.ServerURL, in.InsecureTLS, true
	if n := strings.Join(strings.Fields(in.Name), " "); n != "" {
		cfg.Name = n
	}
	if err := cfg.Normalize(); err != nil || cfg.ServerURL == "" {
		httpError(w, 400, "server URL must look like https://your-server:8686")
		return
	}
	if len(strings.TrimSpace(in.Code)) < 8 {
		httpError(w, 400, "enter the pairing code shown in the online panel (Settings > Browser & PCs > Pair)")
		return
	}
	b, _ := json.Marshal(cfg)
	if err := s.st.SetKV(kvNodeConfig, string(b)); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	_ = s.saveNodeToken("")
	s.node.Pair(cfg, in.Code)
	writeJSON(w, s.nodeView())
}

// unpairNode forgets the token here (revoke it online too to be sure).
func (s *Server) unpairNode(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.loadNodeConfig()
	cfg.Enabled = false
	b, _ := json.Marshal(cfg)
	_ = s.st.SetKV(kvNodeConfig, string(b))
	_ = s.saveNodeToken("")
	s.node.Update(cfg, "")
	log.Printf("node: unpaired from %s", cfg.ServerURL)
	writeJSON(w, s.nodeView())
}
