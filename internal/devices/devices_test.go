package devices

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/sahand363/sark/internal/store"
)

func TestPairingLimits(t *testing.T) {
	p := NewPairing()
	now := time.Unix(1_800_000_000, 0)
	p.now = func() time.Time { return now }
	code, exp := p.NewCode()
	if len(code) != CodeLen || exp.Sub(now) != CodeTTL {
		t.Fatalf("code %q exp %v", code, exp)
	}
	for _, c := range code {
		if !strings.ContainsRune(codeAlphabet, c) {
			t.Fatalf("bad char %q", c)
		}
	}
	// wrong codes from one IP: locked after 5
	for i := 0; i < maxFails; i++ {
		if ok, wait := p.Try("1.1.1.1", "WRONG123"); ok || wait != 0 {
			t.Fatalf("try %d: ok=%v wait=%v", i, ok, wait)
		}
	}
	if ok, wait := p.Try("1.1.1.1", code); ok || wait <= 0 {
		t.Fatal("locked IP could still pair")
	}
	// another IP with the right code (lower case, dashed) works, once
	dashed := strings.ToLower(code[:4] + "-" + code[4:])
	if ok, _ := p.Try("2.2.2.2", dashed); !ok {
		t.Fatal("right code refused")
	}
	if ok, _ := p.Try("2.2.2.2", code); ok {
		t.Fatal("code worked twice")
	}
	// expiry
	code, _ = p.NewCode()
	now = now.Add(CodeTTL + time.Second)
	if ok, _ := p.Try("3.3.3.3", code); ok {
		t.Fatal("expired code worked")
	}
	if c, _ := p.Active(); c != "" {
		t.Fatal("expired code still active")
	}
	// global cap: 10 wrong codes from many IPs pause pairing and rotate the code
	code, _ = p.NewCode()
	for i := 0; i < globalFails; i++ {
		p.Try("10.0.0."+string(rune('a'+i)), "NOPE0000")
	}
	if p.Paused() <= 0 {
		t.Fatal("pairing not paused")
	}
	if c, _ := p.Active(); c == "" || c == code {
		t.Fatal("code was not rotated")
	}
	if ok, wait := p.Try("4.4.4.4", code); ok || wait <= 0 {
		t.Fatal("paired while paused")
	}
	now = now.Add(globalLockout + time.Second)
	if ok, _ := p.Try("4.4.4.4", code); ok {
		t.Fatal("old code survived the rotation")
	}
}

func TestTokens(t *testing.T) {
	a, b := NewToken(), NewToken()
	if len(a) != 64 || a == b {
		t.Fatal("weak tokens")
	}
	if HashToken(a) == a || len(HashToken(a)) != 64 {
		t.Fatal("hash")
	}
}

// fakeDevice is a minimal device client.
type fakeDevice struct {
	ws   *websocket.Conn
	mu   sync.Mutex
	msgs chan Message
}

func dial(t *testing.T, url string) *fakeDevice {
	t.Helper()
	ws, err := websocket.Dial(url, "", "chrome-extension://abcdef/")
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDevice{ws: ws, msgs: make(chan Message, 32)}
	go func() {
		defer close(d.msgs)
		for {
			var m Message
			if err := websocket.JSON.Receive(ws, &m); err != nil {
				return
			}
			d.msgs <- m
		}
	}()
	return d
}

func (d *fakeDevice) send(t *testing.T, m Message) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := websocket.JSON.Send(d.ws, m); err != nil {
		t.Fatal(err)
	}
}

func (d *fakeDevice) next(t *testing.T, typ string) Message {
	t.Helper()
	for {
		select {
		case m, ok := <-d.msgs:
			if !ok {
				t.Fatalf("connection closed while waiting for %s", typ)
			}
			if m.Type == TypePing {
				continue
			}
			if m.Type != typ {
				t.Fatalf("got %s (%+v), want %s", m.Type, m, typ)
			}
			return m
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout waiting for %s", typ)
		}
	}
}

func newHub(t *testing.T) (*Hub, *store.Store, string) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := NewHub(st)
	h.Config = func(store.Device) any { return map[string]any{"deny": []string{"bank.example"}} }
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	return h, st, "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/devices/ws"
}

func TestRelay(t *testing.T) {
	h, st, url := newHub(t)
	events := make(chan string, 16)
	h.OnEvent = func(id int64, ev string, data json.RawMessage) { events <- ev + ":" + string(data) }

	// wrong code
	d := dial(t, url)
	d.send(t, Message{Type: TypePair, Code: "ZZZZZZZZ", Kind: KindChrome, Name: "x"})
	if m := d.next(t, TypeBye); m.Reason != "bad_code" {
		t.Fatalf("bye %+v", m)
	}

	// pair
	code, _ := h.Pair.NewCode()
	d = dial(t, url)
	d.send(t, Message{Type: TypePair, Code: code, Kind: KindChrome, Name: "  Sahand's   PC ", Version: "0.3.0", Capabilities: []string{"browser"}})
	paired := d.next(t, TypePaired)
	if paired.Token == "" || paired.DeviceID == 0 || paired.Name != "Sahand's PC" {
		t.Fatalf("paired %+v", paired)
	}
	w := d.next(t, TypeWelcome)
	if w.Protocol != ProtocolVersion || !strings.Contains(string(w.Config), "bank.example") {
		t.Fatalf("welcome %+v", w)
	}
	dev, err := st.GetDevice(paired.DeviceID)
	if err != nil || dev.TokenHash != HashToken(paired.Token) || !dev.AskFirst || dev.Kind != KindChrome {
		t.Fatalf("stored %+v %v", dev, err)
	}
	if !h.Online(dev.ID) {
		t.Fatal("not online")
	}

	// request / response, both ways of failing
	go func() {
		for i := 0; i < 2; i++ {
			m := d.next(t, TypeReq)
			if m.Method == "echo" {
				d.send(t, Message{Type: TypeRes, ID: m.ID, Result: m.Params})
			} else {
				d.send(t, Message{Type: TypeRes, ID: m.ID, Error: &Error{Code: ErrCodeDenied, Message: "nope"}})
			}
		}
	}()
	var out map[string]int
	if err := h.Call(context.Background(), dev.ID, "echo", map[string]int{"n": 7}, &out); err != nil || out["n"] != 7 {
		t.Fatalf("echo %v %v", out, err)
	}
	err = h.Call(context.Background(), dev.ID, "other", nil, nil)
	if !IsCode(err, ErrCodeDenied) {
		t.Fatalf("want denied, got %v", err)
	}

	// event from the device
	d.send(t, Message{Type: TypeEvent, Event: "state", Data: json.RawMessage(`{"enabled":false}`)})
	waitEvent(t, events, "state:")
	if s := h.Status(dev.ID); !strings.Contains(string(s.State), `"enabled":false`) {
		t.Fatalf("state %s", s.State)
	}

	// timeout
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	err = h.Call(ctx, dev.ID, "silent", nil, nil)
	cancel()
	if !IsCode(err, ErrCodeTimeout) {
		t.Fatalf("want timeout, got %v", err)
	}
	d.next(t, TypeReq) // drain the silent request

	// reconnect with the token replaces the old socket
	d2 := dial(t, url)
	d2.send(t, Message{Type: TypeHello, Token: paired.Token, Kind: KindChrome, Version: "0.3.1"})
	d2.next(t, TypeWelcome)
	if m := d.next(t, TypeBye); m.Reason != "replaced" {
		t.Fatalf("old socket got %+v", m)
	}
	if dev, _ = st.GetDevice(dev.ID); dev.Version != "0.3.1" {
		t.Fatalf("version not updated: %q", dev.Version)
	}

	// bad token
	d3 := dial(t, url)
	d3.send(t, Message{Type: TypeHello, Token: "f00"})
	if m := d3.next(t, TypeBye); m.Reason != "revoked" {
		t.Fatalf("bad token got %+v", m)
	}

	// revoke: device told, then disconnected; token useless
	_ = st.DeleteDevice(dev.ID)
	h.Disconnect(dev.ID, "revoked")
	if m := d2.next(t, TypeBye); m.Reason != "revoked" {
		t.Fatalf("revoke got %+v", m)
	}
	time.Sleep(100 * time.Millisecond)
	if h.Online(dev.ID) {
		t.Fatal("still online after revoke")
	}
	if err := h.Call(context.Background(), dev.ID, "echo", nil, nil); !IsCode(err, ErrCodeOffline) {
		t.Fatalf("want offline, got %v", err)
	}
	d4 := dial(t, url)
	d4.send(t, Message{Type: TypeHello, Token: paired.Token})
	if m := d4.next(t, TypeBye); m.Reason != "revoked" {
		t.Fatalf("revoked token got %+v", m)
	}
}

func TestRelayNeedsAuthFirst(t *testing.T) {
	_, _, url := newHub(t)
	d := dial(t, url)
	d.send(t, Message{Type: TypeReq, ID: "1", Method: "tabs.list"})
	if m := d.next(t, TypeBye); m.Reason != "bad_request" {
		t.Fatalf("got %+v", m)
	}
}

func waitEvent(t *testing.T, ch chan string, prefix string) {
	t.Helper()
	for {
		select {
		case e := <-ch:
			if strings.HasPrefix(e, prefix) {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s event", prefix)
		}
	}
}
