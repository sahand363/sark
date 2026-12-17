package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/procx"
)

// Run modes for shell.run.
const (
	RunOff   = "off"   // refuse (default)
	RunAsk   = "ask"   // only when the server says the user approved this command
	RunAllow = "allow" // without asking
)

// DefaultModelURL is LM Studio's default OpenAI-compatible endpoint.
const DefaultModelURL = "http://localhost:1234/v1"

// Config is what the user set in the desktop app (Settings > Online server).
type Config struct {
	Enabled   bool     `json:"enabled"`
	ServerURL string   `json:"server_url"` // the online panel, e.g. https://example.com:8686
	Name      string   `json:"name"`       // how the PC shows up online
	Models    bool     `json:"models"`     // offer the local model server
	ModelURL  string   `json:"model_url"`  // must be on this PC (loopback)
	Folders   []Folder `json:"folders"`
	Run       string   `json:"run"` // off | ask | allow
	// InsecureTLS accepts a self-signed certificate on the online panel.
	InsecureTLS bool `json:"insecure_tls,omitempty"`
}

// Normalize fills defaults and checks the values.
func (c *Config) Normalize() error {
	c.ServerURL = strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	if c.ModelURL == "" {
		c.ModelURL = DefaultModelURL
	}
	c.ModelURL = strings.TrimRight(strings.TrimSpace(c.ModelURL), "/")
	if err := CheckModelURL(c.ModelURL); err != nil {
		return err
	}
	switch c.Run {
	case RunAsk, RunAllow:
	default:
		c.Run = RunOff
	}
	if c.ServerURL != "" {
		if _, err := WSURL(c.ServerURL); err != nil {
			return err
		}
	}
	return nil
}

// CheckModelURL allows only http(s) URLs on this PC's loopback interface.
func CheckModelURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("model URL must look like http://localhost:1234/v1")
	}
	h := u.Hostname()
	if h == "localhost" {
		return nil
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return nil
	}
	return errors.New("the model URL must be on this PC (localhost / 127.0.0.1)")
}

// WSURL turns the panel URL into its device socket URL.
func WSURL(server string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || u.Host == "" {
		return "", errors.New("server URL must look like https://your-server:8686")
	}
	switch u.Scheme {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", errors.New("server URL must start with https:// or http://")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/devices/ws"
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

// Status is what the desktop app shows about the link.
type Status struct {
	State    string `json:"state"` // off | connecting | online | error | revoked
	Error    string `json:"error,omitempty"`
	DeviceID int64  `json:"device_id,omitempty"`
	Name     string `json:"name,omitempty"`
	Since    int64  `json:"since,omitempty"`
	Paired   bool   `json:"paired"`
}

// Client keeps one connection to the online panel and answers its requests.
type Client struct {
	Version string
	// SaveToken stores the device token after pairing ("" forgets it).
	SaveToken func(tok string) error
	// HTTP talks to the local model server (tests swap it).
	HTTP *http.Client

	mu      sync.Mutex
	cfg     Config
	guard   *Guard
	token   string
	code    string // one-time pairing code to use on the next connect
	status  Status
	ws      *websocket.Conn
	wmu     sync.Mutex
	cancels map[string]context.CancelFunc
	kick    chan struct{}
	// requests this PC sent to the server (Request), by id
	out    map[string]*outCall
	nextID int64
	// OnOnline is called after every (re)connect; may be nil.
	OnOnline func()
}

type outCall struct {
	ch   chan devices.Message
	done chan struct{}
	ws   *websocket.Conn
}

// NewClient returns a stopped client; call Run.
func NewClient(cfg Config, token string) *Client {
	c := &Client{cancels: map[string]context.CancelFunc{}, kick: make(chan struct{}, 1), out: map[string]*outCall{},
		HTTP: &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}}}
	c.apply(cfg, token)
	return c
}

func (c *Client) apply(cfg Config, token string) {
	_ = cfg.Normalize()
	c.cfg, c.token = cfg, token
	c.guard = NewGuard(cfg.Folders)
	c.status.Paired = token != ""
	if !cfg.Enabled || cfg.ServerURL == "" {
		c.status.State, c.status.Error = "off", ""
	}
}

// Update applies new settings. A change of server, name, token or on/off
// reconnects; folders, models and run mode are pushed as a "state" event.
func (c *Client) Update(cfg Config, token string) {
	c.mu.Lock()
	old, oldTok := c.cfg, c.token
	c.apply(cfg, token)
	n := c.cfg
	ws := c.ws
	c.mu.Unlock()
	if ws != nil && old.ServerURL == n.ServerURL && old.Enabled == n.Enabled && old.Name == n.Name &&
		old.InsecureTLS == n.InsecureTLS && oldTok == token {
		c.PushState()
		return
	}
	if ws != nil {
		_ = ws.Close() // the loop reconnects with the new settings
	}
	c.poke()
}

// Pair makes the next connection pair with a one-time code from the online
// panel instead of using a token.
func (c *Client) Pair(cfg Config, code string) {
	c.mu.Lock()
	c.apply(cfg, "")
	c.code = devices.NormalizeCode(code)
	c.status.State, c.status.Error = "connecting", ""
	ws := c.ws
	c.mu.Unlock()
	if ws != nil {
		_ = ws.Close()
	}
	c.poke()
}

func (c *Client) poke() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// Status reports the link state.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Folders returns the usable shared folders.
func (c *Client) Folders() []Folder {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.guard.Roots()
}

func (c *Client) setStatus(f func(*Status)) {
	c.mu.Lock()
	f(&c.status)
	c.mu.Unlock()
}

// Run connects and reconnects until ctx ends.
func (c *Client) Run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		c.mu.Lock()
		cfg, tok, code := c.cfg, c.token, c.code
		c.mu.Unlock()
		if !cfg.Enabled || cfg.ServerURL == "" || (tok == "" && code == "") {
			select {
			case <-ctx.Done():
				return
			case <-c.kick:
			}
			continue
		}
		start := time.Now()
		err := c.session(ctx, cfg, tok, code)
		if ctx.Err() != nil {
			return
		}
		var bye *byeError
		if errors.As(err, &bye) {
			switch bye.reason {
			case "revoked":
				c.mu.Lock()
				c.token = ""
				c.mu.Unlock()
				if c.SaveToken != nil {
					_ = c.SaveToken("")
				}
				c.setStatus(func(s *Status) { s.State, s.Error, s.Paired = "revoked", bye.msg, false })
				continue
			case "bad_code", "locked":
				c.mu.Lock()
				c.code = ""
				c.mu.Unlock()
				c.setStatus(func(s *Status) { s.State, s.Error = "error", bye.msg })
				continue
			}
		}
		c.mu.Lock()
		on := c.cfg.Enabled && c.cfg.ServerURL != ""
		c.mu.Unlock()
		if !on {
			c.setStatus(func(s *Status) { s.State, s.Error = "off", "" })
			continue
		}
		if err != nil {
			c.setStatus(func(s *Status) {
				if s.State != "revoked" {
					s.State, s.Error = "error", err.Error()
				}
			})
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		wait := time.Duration(float64(backoff) * (0.75 + rand.Float64()/2))
		backoff = min(backoff*2, time.Minute)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-c.kick:
			backoff = time.Second
		}
	}
}

type byeError struct{ reason, msg string }

func (e *byeError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return "server closed the connection: " + e.reason
}

// Capabilities this node offers with its settings.
func capabilities(cfg Config) []string {
	// sync and online_models are requests this PC makes to the server.
	caps := []string{"files", "sync", "online_models"}
	if cfg.Models {
		caps = append(caps, "models")
	}
	if cfg.Run != RunOff {
		caps = append(caps, "shell")
	}
	return caps
}

// State is reported to the server in hello and "state" events; the server
// shows it and uses Run to decide whether pc_run asks first.
type State struct {
	Enabled bool     `json:"enabled"`
	OS      string   `json:"os"`
	Models  bool     `json:"models"`
	Folders []Folder `json:"folders"`
	Run     string   `json:"run"`
}

func (c *Client) state() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return State{Enabled: true, OS: runtime.GOOS, Models: c.cfg.Models, Folders: c.guard.Roots(), Run: c.cfg.Run}
}

func (c *Client) session(ctx context.Context, cfg Config, tok, code string) error {
	c.setStatus(func(s *Status) { s.State, s.Error = "connecting", "" })
	wsu, err := WSURL(cfg.ServerURL)
	if err != nil {
		return err
	}
	origin := strings.Replace(strings.Replace(wsu, "wss://", "https://", 1), "ws://", "http://", 1)
	wc, err := websocket.NewConfig(wsu, origin)
	if err != nil {
		return err
	}
	if cfg.InsecureTLS {
		wc.TlsConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // user opted in for a self-signed panel
	}
	wc.Dialer = &net.Dialer{Timeout: 20 * time.Second}
	ws, err := websocket.DialConfig(wc)
	if err != nil {
		return fmt.Errorf("cannot reach %s: %v", cfg.ServerURL, err)
	}
	ws.MaxPayloadBytes = 32 << 20
	defer ws.Close()
	c.mu.Lock()
	c.ws = ws
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.ws == ws {
			c.ws = nil
		}
		for id, cancel := range c.cancels {
			cancel()
			delete(c.cancels, id)
		}
		for id, oc := range c.out {
			if oc.ws == ws {
				delete(c.out, id)
				close(oc.done)
			}
		}
		c.mu.Unlock()
	}()
	go func() {
		<-ctx.Done()
		_ = ws.Close()
	}()

	st, _ := json.Marshal(c.state())
	first := devices.Message{Kind: devices.KindNode, Name: cfg.Name, Version: c.Version, Capabilities: capabilities(cfg), State: st}
	if code != "" {
		first.Type, first.Code = devices.TypePair, code
	} else {
		first.Type, first.Token = devices.TypeHello, tok
	}
	if err := c.send(ws, first); err != nil {
		return err
	}
	dec := json.NewDecoder(ws)
	read := func(m *devices.Message, idle time.Duration) error {
		_ = ws.SetReadDeadline(time.Now().Add(idle))
		return dec.Decode(m)
	}
	for {
		var m devices.Message
		if err := read(&m, 30*time.Second); err != nil {
			return fmt.Errorf("no answer from the server: %v", err)
		}
		if m.Type == devices.TypeBye {
			msg := ""
			if m.Error != nil {
				msg = m.Error.Message
			}
			return &byeError{reason: m.Reason, msg: msg}
		}
		if m.Type == devices.TypePaired {
			c.mu.Lock()
			c.token, c.code = m.Token, ""
			c.mu.Unlock()
			if c.SaveToken != nil {
				if err := c.SaveToken(m.Token); err != nil {
					log.Printf("node: could not save the device token: %v", err)
				}
			}
			continue
		}
		if m.Type == devices.TypeWelcome {
			c.setStatus(func(s *Status) {
				s.State, s.Error, s.DeviceID, s.Name, s.Since, s.Paired = "online", "", m.DeviceID, m.Name, time.Now().Unix(), true
			})
			break
		}
	}
	log.Printf("node: connected to %s", cfg.ServerURL)
	if c.OnOnline != nil {
		go c.OnOnline()
	}
	go func() { // pings keep the relay (and NAT on the phone hotspot) alive
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if c.send(ws, devices.Message{Type: devices.TypePing}) != nil {
					_ = ws.Close()
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		var m devices.Message
		if err := read(&m, 90*time.Second); err != nil {
			return fmt.Errorf("connection lost: %v", err)
		}
		switch m.Type {
		case devices.TypePing:
			_ = c.send(ws, devices.Message{Type: devices.TypePong})
		case devices.TypeBye:
			return &byeError{reason: m.Reason}
		case devices.TypeRes, devices.TypeChunk:
			c.mu.Lock()
			oc := c.out[m.ID]
			c.mu.Unlock()
			if oc != nil {
				select { // keeps chunks in order; a slow reader paces the socket
				case oc.ch <- m:
				case <-oc.done:
				}
			}
		case devices.TypeEvent:
			if m.Event == "cancel" {
				var d struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(m.Data, &d)
				c.mu.Lock()
				if cancel := c.cancels[d.ID]; cancel != nil {
					cancel()
				}
				c.mu.Unlock()
			}
		case devices.TypeReq:
			rctx, cancel := context.WithCancel(ctx)
			c.mu.Lock()
			c.cancels[m.ID] = cancel
			c.mu.Unlock()
			go func(m devices.Message) {
				defer func() {
					c.mu.Lock()
					delete(c.cancels, m.ID)
					c.mu.Unlock()
					cancel()
				}()
				res, err := c.handle(rctx, ws, m)
				out := devices.Message{Type: devices.TypeRes, ID: m.ID}
				if err != nil {
					out.Error = toDevErr(err)
				} else {
					out.Result, _ = json.Marshal(res)
				}
				_ = c.send(ws, out)
			}(m)
		}
	}
}

// Online reports whether the link to the online panel is up.
func (c *Client) Online() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ws != nil && c.status.State == "online"
}

// ErrOffline is returned by Request when the PC is not connected.
var ErrOffline = &devices.Error{Code: devices.ErrCodeOffline, Message: "not connected to the online server (Settings > Online server)"}

// Request sends a request to the online panel and waits for its answer.
// onChunk (may be nil) receives the parts of a streamed answer in order.
// When ctx ends the server is told to cancel. A dropped connection fails
// the call at once with "dropped".
func (c *Client) Request(ctx context.Context, method string, params any, onChunk func(json.RawMessage) error) (json.RawMessage, error) {
	c.mu.Lock()
	ws := c.ws
	if ws == nil || c.status.State != "online" {
		c.mu.Unlock()
		return nil, ErrOffline
	}
	c.nextID++
	id := fmt.Sprintf("d%d", c.nextID)
	oc := &outCall{ch: make(chan devices.Message, 16), done: make(chan struct{}), ws: ws}
	c.out[id] = oc
	c.mu.Unlock()
	finish := func() {
		c.mu.Lock()
		if c.out[id] == oc {
			delete(c.out, id)
			close(oc.done)
		}
		c.mu.Unlock()
	}
	defer finish()
	b, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if err := c.send(ws, devices.Message{Type: devices.TypeReq, ID: id, Method: method, Params: b}); err != nil {
		return nil, &devices.Error{Code: devices.ErrCodeDropped, Message: "connection to the online server dropped"}
	}
	for {
		select {
		case <-ctx.Done():
			d, _ := json.Marshal(map[string]string{"id": id})
			_ = c.send(ws, devices.Message{Type: devices.TypeEvent, Event: "cancel", Data: d})
			return nil, ctx.Err()
		case <-oc.done:
			return nil, &devices.Error{Code: devices.ErrCodeDropped, Message: "connection to the online server dropped; it reconnects by itself"}
		case m := <-oc.ch:
			if m.Type == devices.TypeChunk {
				if onChunk != nil {
					if err := onChunk(m.Data); err != nil {
						d, _ := json.Marshal(map[string]string{"id": id})
						_ = c.send(ws, devices.Message{Type: devices.TypeEvent, Event: "cancel", Data: d})
						return nil, err
					}
				}
				continue
			}
			if m.Error != nil {
				return nil, m.Error
			}
			return m.Result, nil
		}
	}
}

// PushState tells the server about changed settings (folders, run mode).
func (c *Client) PushState() {
	c.mu.Lock()
	ws := c.ws
	c.mu.Unlock()
	if ws == nil {
		return
	}
	b, _ := json.Marshal(c.state())
	_ = c.send(ws, devices.Message{Type: devices.TypeEvent, Event: "state", Data: b})
}

func (c *Client) send(ws *websocket.Conn, m devices.Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = ws.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return websocket.Message.Send(ws, string(b))
}

func toDevErr(err error) *devices.Error {
	var de *devices.Error
	switch {
	case errors.As(err, &de):
		return de
	case errors.Is(err, ErrDenied):
		return &devices.Error{Code: devices.ErrCodeDenied, Message: err.Error()}
	case errors.Is(err, context.Canceled):
		return &devices.Error{Code: devices.ErrCodeStopped, Message: "cancelled"}
	}
	return &devices.Error{Code: devices.ErrCodeFailed, Message: err.Error()}
}

func decode(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return &devices.Error{Code: devices.ErrCodeBadRequest, Message: err.Error()}
	}
	return nil
}

func (c *Client) handle(ctx context.Context, ws *websocket.Conn, m devices.Message) (any, error) {
	c.mu.Lock()
	cfg, g := c.cfg, c.guard
	c.mu.Unlock()
	switch m.Method {
	case "node.info":
		return c.state(), nil
	case "files.list":
		var p ListParams
		if err := decode(m.Params, &p); err != nil {
			return nil, err
		}
		return listDir(g, p)
	case "files.read":
		var p ReadParams
		if err := decode(m.Params, &p); err != nil {
			return nil, err
		}
		return readFile(g, p)
	case "files.write":
		var p WriteParams
		if err := decode(m.Params, &p); err != nil {
			return nil, err
		}
		return writeFile(g, p)
	case "files.search":
		var p SearchParams
		if err := decode(m.Params, &p); err != nil {
			return nil, err
		}
		return searchFiles(ctx, g, p)
	case "shell.run":
		var p RunParams
		if err := decode(m.Params, &p); err != nil {
			return nil, err
		}
		return runCommand(ctx, cfg, g, p)
	case "http.request":
		if !cfg.Models {
			return nil, &devices.Error{Code: devices.ErrCodeDisabled, Message: "local models are switched off in the sark desktop app"}
		}
		var p HTTPParams
		if err := decode(m.Params, &p); err != nil {
			return nil, err
		}
		return nil, c.forward(ctx, cfg.ModelURL, p, func(v any) error {
			b, _ := json.Marshal(v)
			return c.send(ws, devices.Message{Type: devices.TypeChunk, ID: m.ID, Data: b})
		})
	}
	return nil, &devices.Error{Code: devices.ErrCodeUnsupported, Message: "unknown method " + m.Method}
}

// HTTPParams is one HTTP request to the local model server ("http.request").
// The answer is chunks: first {"status", "headers"}, then {"b": base64 body
// part}..., then an empty res.
type HTTPParams struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"` // relative to the model URL: /models, /chat/completions
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

// HTTPHead is the first chunk of an http.request answer.
type HTTPHead struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
}

// HTTPBody is a later chunk.
type HTTPBody struct {
	B []byte `json:"b"` // base64 in JSON
}

// allowedModelCall lists what the server may ask of the model server.
func allowedModelCall(method, path string) bool {
	switch path {
	case "/models":
		return method == http.MethodGet
	case "/chat/completions", "/completions", "/embeddings":
		return method == http.MethodPost
	}
	return false
}

func (c *Client) forward(ctx context.Context, base string, p HTTPParams, chunk func(any) error) error {
	if p.Method == "" {
		p.Method = http.MethodGet
	}
	if !allowedModelCall(p.Method, p.Path) {
		return &devices.Error{Code: devices.ErrCodeDenied, Message: fmt.Sprintf("%s %s is not allowed on the PC's model server", p.Method, p.Path)}
	}
	if err := CheckModelURL(base); err != nil {
		return &devices.Error{Code: devices.ErrCodeDenied, Message: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, p.Method, base+p.Path, bytes.NewReader([]byte(p.Body)))
	if err != nil {
		return err
	}
	for k, v := range p.Headers {
		switch http.CanonicalHeaderKey(k) {
		case "Content-Type", "Accept": // nothing else reaches the local server
			req.Header.Set(k, v)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &devices.Error{Code: devices.ErrCodeFailed, Message: "the PC's model server (" + base + ") is not answering; is LM Studio running with its server started? " + err.Error()}
	}
	defer resp.Body.Close()
	h := HTTPHead{Status: resp.StatusCode, Headers: map[string]string{}}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		h.Headers["Content-Type"] = ct
	}
	if err := chunk(h); err != nil {
		return err
	}
	buf := make([]byte, 32<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if err := chunk(HTTPBody{B: append([]byte(nil), buf[:n]...)}); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rerr
		}
	}
}

func runCommand(ctx context.Context, cfg Config, g *Guard, p RunParams) (RunResult, error) {
	switch cfg.Run {
	case RunAllow:
	case RunAsk:
		if !p.Approved {
			return RunResult{}, &devices.Error{Code: devices.ErrCodeDeclined, Message: "commands on this PC need the user's approval"}
		}
	default:
		return RunResult{}, &devices.Error{Code: devices.ErrCodeDisabled, Message: "running commands is switched off in the sark desktop app"}
	}
	if strings.TrimSpace(p.Command) == "" {
		return RunResult{}, &devices.Error{Code: devices.ErrCodeBadRequest, Message: "empty command"}
	}
	dir, err := g.Resolve(p.Path, true) // a command can change files: read-write folders only
	if err != nil {
		return RunResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, clampTimeout(p.TimeoutSec))
	defer cancel()
	name, args := procx.Shell(p.Command, p.Shell == "powershell")
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	procx.Group(cmd)
	cmd.Cancel = func() error { return procx.Kill(cmd.Process.Pid) }
	cmd.WaitDelay = 5 * time.Second
	var out capBuf
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := cmd.Run()
	res := RunResult{Output: out.String(), ExitCode: -1}
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	if ctx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
		return res, nil
	}
	var ee *exec.ExitError
	if runErr != nil && !errors.As(runErr, &ee) {
		if errors.Is(ctx.Err(), context.Canceled) {
			return res, ctx.Err()
		}
		return res, runErr
	}
	return res, nil
}

// capBuf keeps the first MaxRunOutput bytes.
type capBuf struct {
	mu  sync.Mutex
	b   bytes.Buffer
	cut bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := MaxRunOutput - c.b.Len(); room > 0 {
		if len(p) > room {
			c.b.Write(p[:room])
			c.cut = true
		} else {
			c.b.Write(p)
		}
	} else {
		c.cut = true
	}
	return len(p), nil
}

func (c *capBuf) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.b.String()
	if c.cut {
		s += "\n…[output cut at " + fmt.Sprint(MaxRunOutput>>10) + " KB]"
	}
	return s
}

// Token returns the device token ("" when not paired).
func (c *Client) Token() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}
