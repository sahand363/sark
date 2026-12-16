package browser

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/sahand363/sark/extension"
	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/store"
)

// fakeChrome plays the extension: it answers the "browser" methods by driving
// a real headless Chromium, and only touches tabs it opened itself.
type fakeChrome struct {
	old       bool          // plays a 0.3.0 extension (no "snapshot")
	snapDelay time.Duration // a slow PC link
	snaps     int
	l         *local
	mu        sync.Mutex
	created   map[string]bool
	allow     bool
	prompts   int
	ws        *websocket.Conn
	wmu       sync.Mutex
}

func (f *fakeChrome) send(m devices.Message) {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	_ = websocket.JSON.Send(f.ws, m)
}

func (f *fakeChrome) handle(ctx context.Context, method string, raw json.RawMessage) (any, *devices.Error) {
	var p struct {
		Tab      string          `json:"tab"`
		URL      string          `json:"url"`
		Method   string          `json:"method"`
		Params   json.RawMessage `json:"params"`
		Fn       string          `json:"fn"`
		ObjectID string          `json:"object_id"`
		Args     []any           `json:"args"`
	}
	_ = json.Unmarshal(raw, &p)
	fail := func(code string, err error) (any, *devices.Error) {
		return nil, &devices.Error{Code: code, Message: err.Error()}
	}
	own := func() *devices.Error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.created[p.Tab] {
			return &devices.Error{Code: devices.ErrCodeNotFound, Message: "tab " + p.Tab + " is not in the sark tab group"}
		}
		return nil
	}
	switch method {
	case "control.request":
		f.mu.Lock()
		f.prompts++
		a := f.allow
		f.mu.Unlock()
		return map[string]bool{"allowed": a}, nil
	case "tabs.list":
		tabs, err := f.l.Tabs(ctx)
		if err != nil {
			return fail("failed", err)
		}
		out := []Tab{}
		f.mu.Lock()
		for _, t := range tabs {
			if f.created[t.ID] {
				out = append(out, t)
			}
		}
		f.mu.Unlock()
		return map[string]any{"tabs": out}, nil
	case "tabs.new":
		t, err := f.l.NewTab(ctx, "")
		if err != nil {
			return fail("failed", err)
		}
		f.mu.Lock()
		f.created[t.ID] = true
		f.mu.Unlock()
		return t, nil
	case "tabs.close", "tabs.select":
		if e := own(); e != nil {
			return nil, e
		}
		var err error
		if method == "tabs.close" {
			err = f.l.CloseTab(ctx, p.Tab)
		} else {
			err = f.l.SelectTab(ctx, p.Tab)
		}
		if err != nil {
			return fail("failed", err)
		}
		return map[string]any{}, nil
	case "cdp":
		if !AllowedMethods[p.Method] {
			return fail(devices.ErrCodeDenied, errors.New("method not allowed"))
		}
		if e := own(); e != nil {
			return nil, e
		}
		var out json.RawMessage
		var params any = map[string]any{}
		if len(p.Params) > 0 {
			params = p.Params
		}
		if err := f.l.CDP(ctx, p.Tab, p.Method, params, &out); err != nil {
			return fail("failed", err)
		}
		if out == nil {
			out = json.RawMessage(`{}`)
		}
		return out, nil
	case "snapshot":
		f.mu.Lock()
		old, delay := f.old, f.snapDelay
		f.snaps++
		f.mu.Unlock()
		if old {
			return fail(devices.ErrCodeUnsupported, errors.New("unknown method snapshot"))
		}
		if e := own(); e != nil {
			return nil, e
		}
		time.Sleep(delay)
		var pi pageInfo
		_ = f.l.Call(ctx, p.Tab, "pageInfo", "", nil, &pi)
		tree, err := cdpSnapshot(ctx, f.l, p.Tab)
		if err != nil {
			return fail("failed", err)
		}
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_ = json.NewEncoder(zw).Encode(tree)
		_ = zw.Close()
		return map[string]any{"page": pi, "enc": "gzip", "data": base64.StdEncoding.EncodeToString(buf.Bytes())}, nil
	case "page.call":
		if e := own(); e != nil {
			return nil, e
		}
		var v json.RawMessage
		if err := f.l.Call(ctx, p.Tab, p.Fn, p.ObjectID, p.Args, &v); err != nil {
			return fail("failed", err)
		}
		return map[string]any{"value": v}, nil
	}
	return fail(devices.ErrCodeUnsupported, errors.New("unknown "+method))
}

func (f *fakeChrome) run(t *testing.T, url, token string) {
	ws, err := websocket.Dial(url, "", "chrome-extension://fake/")
	if err != nil {
		t.Fatal(err)
	}
	f.ws = ws
	f.send(devices.Message{Type: devices.TypeHello, Token: token, Kind: devices.KindChrome, Version: "test", State: json.RawMessage(`{"enabled":true}`)})
	go func() {
		for {
			var m devices.Message
			if err := websocket.JSON.Receive(ws, &m); err != nil {
				return
			}
			if m.Type != devices.TypeReq {
				continue
			}
			go func(m devices.Message) {
				res, e := f.handle(context.Background(), m.Method, m.Params)
				reply := devices.Message{Type: devices.TypeRes, ID: m.ID, Error: e}
				if e == nil {
					reply.Result, _ = json.Marshal(res)
				}
				f.send(reply)
			}(m)
		}
	}()
}

func TestRemoteSessionThroughRelay(t *testing.T) {
	needChromium(t)
	page := testServer()
	defer page.Close()
	m, st := newManager(t)
	m.Hub.OnEvent = m.OnDeviceEvent
	relay := httptest.NewServer(m.Hub.Handler())
	defer relay.Close()
	wsURL := "ws" + strings.TrimPrefix(relay.URL, "http") + "/api/devices/ws"

	tok := devices.NewToken()
	dev := store.Device{Name: "Test PC", Kind: devices.KindChrome, TokenHash: devices.HashToken(tok), AskFirst: true}
	if err := st.AddDevice(&dev); err != nil {
		t.Fatal(err)
	}
	set, _ := st.GetSettings()
	set.Browser.Deny = []string{"blocked.example"}
	set.Browser.Set = true
	_ = st.SaveSettings(set)

	const chat = 7
	tgt := Target{Device: dev.ID}
	if err := m.SetCurrent(chat, &tgt); err != nil {
		t.Fatal(err)
	}
	s := m.Session(chat)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	env := Env{ChatID: chat, ChatTitle: "relay test"}

	// offline: clear error, no fallback to the server browser
	_, err := s.Snapshot(ctx, env)
	if err == nil || !strings.Contains(err.Error(), "not connected") || !strings.Contains(err.Error(), "Nothing was done on the server") {
		t.Fatalf("offline: %v", err)
	}

	l, err := launchLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fc := &fakeChrome{l: l, created: map[string]bool{}}
	fc.run(t, wsURL, tok)
	for i := 0; i < 50 && !m.Hub.Online(dev.ID); i++ {
		time.Sleep(50 * time.Millisecond)
	}

	// the user says no on the PC
	notes := []string{}
	env.Notify = func(s string) { notes = append(notes, s) }
	_, err = s.Navigate(ctx, env, page.URL)
	if err == nil || !strings.Contains(err.Error(), "did not allow") || fc.prompts != 1 || len(notes) != 1 {
		t.Fatalf("declined: %v prompts=%d notes=%v", err, fc.prompts, notes)
	}

	// allowed: the whole flow works through the relay, asked once
	fc.allow = true
	exercise(t, s, page.URL)
	if fc.prompts != 2 {
		t.Fatalf("prompts = %d, want 2 (asked once per chat)", fc.prompts)
	}
	if fc.snaps == 0 {
		t.Fatal("the compact snapshot method was not used")
	}

	// deny list and schemes are enforced on the server side too
	for _, u := range []string{"https://blocked.example/x", "https://www.blocked.example", "file:///etc/passwd", "chrome://settings"} {
		if _, err := s.Navigate(ctx, env, u); err == nil {
			t.Errorf("navigate %s allowed on the PC", u)
		}
	}
	r := &remote{hub: m.Hub, id: dev.ID, name: dev.Name}
	if err := r.CDP(ctx, "1", "Network.getAllCookies", nil, nil); err == nil {
		t.Error("cookie method went through")
	}

	// a tab the device did not open is off limits
	s.mu.Lock()
	s.tab = "not-ours"
	s.mu.Unlock()
	if _, err := s.Press(ctx, env, "Tab"); err == nil || !strings.Contains(err.Error(), "next browser action opens a new tab") {
		t.Fatalf("foreign tab: %v", err)
	}
	if _, err := s.Snapshot(ctx, env); err != nil {
		t.Fatalf("recovery after a lost tab: %v", err)
	}

	// Stop on the PC: permission is asked again next time
	fc.send(devices.Message{Type: devices.TypeEvent, Event: "control.stopped", Data: json.RawMessage(`{"reason":"stop_button"}`)})
	time.Sleep(200 * time.Millisecond)
	if _, err := s.Snapshot(ctx, env); err != nil || fc.prompts != 3 {
		t.Fatalf("after stop: %v prompts=%d", err, fc.prompts)
	}

	// switched off on the PC
	fc.send(devices.Message{Type: devices.TypeEvent, Event: "state", Data: json.RawMessage(`{"enabled":false}`)})
	time.Sleep(200 * time.Millisecond)
	if _, err := s.Snapshot(ctx, env); err == nil || !strings.Contains(err.Error(), "switched off") {
		t.Fatalf("disabled: %v", err)
	}

	// switching the chat back to the server browser works without the PC
	if err := m.SetCurrent(chat, &Target{}); err != nil {
		t.Fatal(err)
	}
	if out, err := s.Navigate(ctx, env, page.URL); err != nil || !strings.Contains(out, "headless Chromium") {
		t.Fatalf("server after switch: %v\n%s", err, out)
	}
}

// TestRemoteSnapshotFallbackAndTimeout: an old extension without "snapshot"
// still works (raw DevTools path, with an update hint), and a PC that is too
// slow gets a clear error instead of a generic one.
func TestRemoteSnapshotFallbackAndTimeout(t *testing.T) {
	needChromium(t)
	page := testServer()
	defer page.Close()
	m, st := newManager(t)
	m.Hub.OnEvent = m.OnDeviceEvent
	relay := httptest.NewServer(m.Hub.Handler())
	defer relay.Close()
	wsURL := "ws" + strings.TrimPrefix(relay.URL, "http") + "/api/devices/ws"
	tok := devices.NewToken()
	dev := store.Device{Name: "Old PC", Kind: devices.KindChrome, TokenHash: devices.HashToken(tok)}
	if err := st.AddDevice(&dev); err != nil {
		t.Fatal(err)
	}
	const chat = 9
	if err := m.SetCurrent(chat, &Target{Device: dev.ID}); err != nil {
		t.Fatal(err)
	}
	s := m.Session(chat)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	env := Env{ChatID: chat, ChatTitle: "old ext"}
	l, err := launchLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fc := &fakeChrome{l: l, created: map[string]bool{}, allow: true, old: true}
	fc.run(t, wsURL, tok)
	for i := 0; i < 50 && !m.Hub.Online(dev.ID); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	out, err := s.Navigate(ctx, env, page.URL)
	if err != nil || !strings.Contains(out, `button "Order"`) || !strings.Contains(out, "update it to v"+extension.Version()) {
		t.Fatalf("old extension: %v\n%s", err, out)
	}
	out, err = s.Snapshot(ctx, env)
	if err != nil || strings.Contains(out, "update it to") || fc.snaps != 1 {
		t.Fatalf("hint should show once and snapshot asked once: %v snaps=%d\n%s", err, fc.snaps, out)
	}

	// new extension, slow link: the snapshot runs out of time with a clear message
	s.mu.Lock()
	s.drv.(*remote).noSnap.Store(false)
	s.mu.Unlock()
	fc.mu.Lock()
	fc.old, fc.snapDelay = false, 3*time.Second
	fc.mu.Unlock()
	saved := pcSlowCallTimeout
	pcSlowCallTimeout = time.Second
	defer func() { pcSlowCallTimeout = saved }()
	_, err = s.Snapshot(ctx, env)
	if err == nil || !strings.Contains(err.Error(), "did not answer the page snapshot within") || !strings.Contains(err.Error(), "heavy") || !devices.IsCode(err, devices.ErrCodeTimeout) {
		t.Fatalf("timeout: %v", err)
	}
	pcSlowCallTimeout = saved
	fc.mu.Lock()
	fc.snapDelay = 0
	fc.mu.Unlock()
	if out, err := s.Snapshot(ctx, env); err != nil || !strings.Contains(out, `button "Order"`) {
		t.Fatalf("after timeout: %v\n%s", err, out)
	}
}
