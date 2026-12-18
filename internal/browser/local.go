package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/sahand363/sark/internal/procx"
	"github.com/sahand363/sark/internal/webtool"
)

// local is a headless Chromium on the server, one per chat session, driven
// over its browser-level DevTools socket with flattened tab sessions.
type local struct {
	cmd      *exec.Cmd
	prof     string
	cleanup  func()
	c        *cdpConn
	Mode     string // exit-proxy routing it was started with
	mu       sync.Mutex
	sessions map[string]string // targetId -> sessionId
	active   string
	exited   chan struct{} // closed when Chromium has exited
}

func (l *local) Label() string { return "the server's headless Chromium" }
func (l *local) Remote() bool  { return false }

// launchLocal starts Chromium. ctx carries the exit-proxy route.
func launchLocal(ctx context.Context) (*local, error) {
	bin := webtool.Find()
	if bin == "" {
		return nil, errors.New("Chromium is not installed on the server; enable it in Settings > General > Web access")
	}
	mode, err := webtool.BrowserRouteMode(ctx)
	if err != nil {
		return nil, err
	}
	prof, err := os.MkdirTemp("", "sark-session-")
	if err != nil {
		return nil, err
	}
	pargs, pclean, _, err := webtool.BrowserProxyArgs(ctx, "")
	if err != nil {
		os.RemoveAll(prof)
		return nil, err
	}
	args := []string{"--headless", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage", "--hide-scrollbars",
		"--no-first-run", "--no-default-browser-check", "--mute-audio", "--user-data-dir=" + prof,
		"--remote-debugging-port=0", "--remote-allow-origins=*", "--window-size=1366,900", "--lang=en-US"}
	cmd := exec.Command(bin, append(append(args, pargs...), "about:blank")...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + prof, "LANG=C.UTF-8"}
	if v := os.Getenv("LD_LIBRARY_PATH"); v != "" {
		cmd.Env = append(cmd.Env, "LD_LIBRARY_PATH="+v)
	}
	errBuf := &tailBuf{max: 4096}
	cmd.Stderr = errBuf
	procx.Group(cmd)
	if err := cmd.Start(); err != nil {
		pclean()
		os.RemoveAll(prof)
		return nil, err
	}
	l := &local{cmd: cmd, prof: prof, cleanup: pclean, Mode: mode, sessions: map[string]string{}}
	fail := func(err error) (*local, error) { l.Close(); return nil, err }
	exited := make(chan struct{})
	l.exited = exited
	go func() { _ = cmd.Wait(); close(exited) }()
	var port, path string
	deadline := time.Now().Add(startWait)
	for path == "" && time.Now().Before(deadline) {
		select {
		case <-exited:
			return fail(fmt.Errorf("%w: chromium exited at start: %s", ErrChromiumStart, errBuf.String()))
		default:
		}
		if f, err := os.Open(filepath.Join(prof, "DevToolsActivePort")); err == nil {
			sc := bufio.NewScanner(f)
			if sc.Scan() {
				port = strings.TrimSpace(sc.Text())
			}
			if sc.Scan() {
				path = strings.TrimSpace(sc.Text())
			}
			f.Close()
		}
		if path == "" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if path == "" {
		return fail(fmt.Errorf("%w (no DevTools port after %s): %s", ErrChromiumStart, startWait, errBuf.String()))
	}
	cfg, err := websocket.NewConfig("ws://127.0.0.1:"+port+path, "http://127.0.0.1/")
	if err != nil {
		return fail(err)
	}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		return fail(err)
	}
	ws.MaxPayloadBytes = 256 << 20 // a heavy page's raw accessibility tree is tens of MB
	l.c = newCDPConn(ws, l.onEvent)
	if err := l.c.call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		return fail(err)
	}
	return l, nil
}

func (l *local) onEvent(method, session string, params json.RawMessage) {
	switch method {
	case "Page.javascriptDialogOpening":
		var p struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(params, &p)
		accept := p.Type == "alert" || p.Type == "beforeunload"
		go l.c.call(context.Background(), session, "Page.handleJavaScriptDialog", map[string]any{"accept": accept}, nil)
	case "Target.detachedFromTarget", "Target.targetDestroyed":
		var p struct {
			SessionID string `json:"sessionId"`
			TargetID  string `json:"targetId"`
		}
		_ = json.Unmarshal(params, &p)
		l.mu.Lock()
		for t, s := range l.sessions {
			if s == p.SessionID || t == p.TargetID {
				delete(l.sessions, t)
			}
		}
		l.mu.Unlock()
	}
}

// Close kills Chromium and removes its profile.
func (l *local) Close() {
	if l.c != nil {
		l.c.close()
	}
	if l.cmd != nil && l.cmd.Process != nil {
		_ = procx.Kill(l.cmd.Process.Pid)
		if l.exited != nil {
			<-l.exited
		} else {
			_ = l.cmd.Wait()
		}
	}
	if l.cleanup != nil {
		l.cleanup()
	}
	if l.prof != "" {
		_ = os.RemoveAll(l.prof)
	}
}

// Alive reports whether the browser connection still works.
func (l *local) Alive() bool { return l.c != nil && !l.c.isClosed() }

func (l *local) Tabs(ctx context.Context) ([]Tab, error) {
	var r struct {
		Infos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			Title    string `json:"title"`
			URL      string `json:"url"`
		} `json:"targetInfos"`
	}
	if err := l.c.call(ctx, "", "Target.getTargets", nil, &r); err != nil {
		return nil, err
	}
	l.mu.Lock()
	active := l.active
	l.mu.Unlock()
	out := []Tab{}
	for _, t := range r.Infos {
		if t.Type == "page" {
			out = append(out, Tab{ID: t.TargetID, Title: t.Title, URL: t.URL, Active: t.TargetID == active})
		}
	}
	return out, nil
}

func (l *local) NewTab(ctx context.Context, url string) (Tab, error) {
	if url == "" {
		url = "about:blank"
	}
	var r struct {
		TargetID string `json:"targetId"`
	}
	if err := l.c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &r); err != nil {
		return Tab{}, err
	}
	l.mu.Lock()
	l.active = r.TargetID
	l.mu.Unlock()
	return Tab{ID: r.TargetID, URL: "about:blank", Active: true}, nil
}

func (l *local) CloseTab(ctx context.Context, id string) error {
	if err := l.c.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": id}, nil); err != nil {
		return err
	}
	for i := 0; i < 20; i++ { // closing is asynchronous; wait until it is gone
		tabs, err := l.Tabs(ctx)
		if err != nil {
			break
		}
		gone := true
		for _, t := range tabs {
			gone = gone && t.ID != id
		}
		if gone {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	l.mu.Lock()
	delete(l.sessions, id)
	if l.active == id {
		l.active = ""
	}
	l.mu.Unlock()
	return nil
}

func (l *local) SelectTab(ctx context.Context, id string) error {
	if err := l.c.call(ctx, "", "Target.activateTarget", map[string]any{"targetId": id}, nil); err != nil {
		return err
	}
	l.mu.Lock()
	l.active = id
	l.mu.Unlock()
	return nil
}

// session attaches to a tab once and prepares it.
func (l *local) session(ctx context.Context, tab string) (string, error) {
	l.mu.Lock()
	s := l.sessions[tab]
	l.mu.Unlock()
	if s != "" {
		return s, nil
	}
	var r struct {
		SessionID string `json:"sessionId"`
	}
	actx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := l.c.call(actx, "", "Target.attachToTarget", map[string]any{"targetId": tab, "flatten": true}, &r); err != nil {
		return "", fmt.Errorf("tab %s: %w", tab, err)
	}
	s = r.SessionID
	l.mu.Lock()
	l.sessions[tab] = s
	l.mu.Unlock()
	_ = l.c.call(ctx, s, "Page.enable", nil, nil)
	_ = l.c.call(ctx, s, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}, nil)
	_ = l.c.call(ctx, s, "Network.setUserAgentOverride", map[string]any{"userAgent": webtool.UserAgent}, nil)
	return s, nil
}

func (l *local) CDP(ctx context.Context, tab, method string, params, out any) error {
	s, err := l.session(ctx, tab)
	if err != nil {
		return err
	}
	return l.c.call(ctx, s, method, params, out)
}

func (l *local) Call(ctx context.Context, tab, fn, objectID string, args []any, out any) error {
	src, err := pageFn(fn)
	if err != nil {
		return err
	}
	s, err := l.session(ctx, tab)
	if err != nil {
		return err
	}
	var r evalResult
	if objectID != "" {
		cargs := []map[string]any{}
		for _, a := range args {
			cargs = append(cargs, map[string]any{"value": a})
		}
		err = l.c.call(ctx, s, "Runtime.callFunctionOn", map[string]any{"objectId": objectID, "functionDeclaration": src,
			"arguments": cargs, "returnByValue": true, "awaitPromise": true}, &r)
	} else {
		err = l.c.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": evalExpr(src, args), "returnByValue": true, "awaitPromise": true}, &r)
	}
	if err != nil {
		return err
	}
	return r.decode(out)
}

// evalResult is a Runtime.evaluate / callFunctionOn answer.
type evalResult struct {
	Result struct {
		Value json.RawMessage `json:"value"`
	} `json:"result"`
	Exception *struct {
		Text      string `json:"text"`
		Exception struct {
			Description string `json:"description"`
		} `json:"exception"`
	} `json:"exceptionDetails"`
}

func (r *evalResult) decode(out any) error {
	if r.Exception != nil {
		d := r.Exception.Exception.Description
		if d == "" {
			d = r.Exception.Text
		}
		return errors.New("page script error: " + d)
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

// ---------- DevTools connection with flattened sessions ----------

type cdpConn struct {
	ws      *websocket.Conn
	wmu     sync.Mutex
	mu      sync.Mutex
	next    int
	wait    map[int]chan cdpMsg
	onEvent func(method, session string, params json.RawMessage)
	done    chan struct{}
	once    sync.Once
}

type cdpMsg struct {
	ID        int             `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func newCDPConn(ws *websocket.Conn, onEvent func(string, string, json.RawMessage)) *cdpConn {
	c := &cdpConn{ws: ws, wait: map[int]chan cdpMsg{}, onEvent: onEvent, done: make(chan struct{})}
	go c.loop()
	return c
}

func (c *cdpConn) close() {
	c.once.Do(func() { close(c.done); _ = c.ws.Close() })
}

func (c *cdpConn) isClosed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *cdpConn) loop() {
	defer c.close()
	for {
		var raw []byte
		if err := websocket.Message.Receive(c.ws, &raw); err != nil {
			return
		}
		var m cdpMsg
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.wait[m.ID]
			delete(c.wait, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		if c.onEvent != nil && m.Method != "" {
			c.onEvent(m.Method, m.SessionID, m.Params)
		}
	}
}

func (c *cdpConn) call(ctx context.Context, session, method string, params, out any) error {
	if params == nil {
		params = map[string]any{}
	}
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan cdpMsg, 1)
	c.wait[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.wait, id)
		c.mu.Unlock()
	}()
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, _ := json.Marshal(msg)
	c.wmu.Lock()
	err := websocket.Message.Send(c.ws, string(b))
	c.wmu.Unlock()
	if err != nil {
		return errors.New("the server browser closed")
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if out != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-c.done:
		return errors.New("the server browser closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrChromiumStart means the server's Chromium could not be started.
var ErrChromiumStart = errors.New("chromium did not start")

// startWait is how long to wait for Chromium to open its DevTools port
// (slow CI runners and first starts can take well over 15 s).
var startWait = 45 * time.Second

// tailBuf keeps the last max bytes written to it (Chromium's stderr).
type tailBuf struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}
