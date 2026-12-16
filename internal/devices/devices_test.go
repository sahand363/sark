package devices

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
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

// fragWriter writes client WebSocket frames by hand, splitting each message
// into pieces of at most chunk bytes the way Chrome does above ~64 KB.
type fragWriter struct {
	c     net.Conn
	chunk int
}

func (f *fragWriter) send(t *testing.T, m Message) {
	t.Helper()
	b, _ := json.Marshal(m)
	for off := 0; off < len(b) || off == 0; off += f.chunk {
		end := min(off+f.chunk, len(b))
		op := byte(1) // text
		if off > 0 {
			op = 0 // continuation
		}
		var fin byte
		if end == len(b) {
			fin = 0x80
		}
		p := b[off:end]
		hdr := []byte{fin | op}
		switch {
		case len(p) < 126:
			hdr = append(hdr, 0x80|byte(len(p)))
		case len(p) < 1<<16:
			hdr = append(hdr, 0x80|126, byte(len(p)>>8), byte(len(p)))
		default:
			hdr = append(hdr, 0x80|127)
			hdr = binary.BigEndian.AppendUint64(hdr, uint64(len(p)))
		}
		mask := []byte{1, 2, 3, 4}
		hdr = append(hdr, mask...)
		mp := make([]byte, len(p))
		for i := range p {
			mp[i] = p[i] ^ mask[i%4]
		}
		if _, err := f.c.Write(append(hdr, mp...)); err != nil {
			t.Fatal(err)
		}
		if end == len(b) {
			break
		}
	}
}

// TestRelayFragmentedMessages: answers split over many frames (Chrome does
// this for anything above ~64 KB) arrive whole, and the stream stays in step.
func TestRelayFragmentedMessages(t *testing.T) {
	h, st, url := newHub(t)
	tok := NewToken()
	dev := store.Device{Name: "Frag PC", Kind: KindChrome, TokenHash: HashToken(tok)}
	if err := st.AddDevice(&dev); err != nil {
		t.Fatal(err)
	}
	cfg, err := websocket.NewConfig(url, "chrome-extension://abcdef/")
	if err != nil {
		t.Fatal(err)
	}
	tcp, err := net.Dial("tcp", cfg.Location.Host)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := websocket.NewClient(cfg, tcp)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	fw := &fragWriter{c: tcp, chunk: 7}
	fw.send(t, Message{Type: TypeHello, Token: tok, Kind: KindChrome, Version: "0.3.3"}) // tiny pieces
	var w Message
	if err := websocket.JSON.Receive(ws, &w); err != nil || w.Type != TypeWelcome {
		t.Fatalf("welcome: %+v %v", w, err)
	}
	fw.chunk = 61000
	big := strings.Repeat("ab€", 150000) // ~750 KB
	go func() {
		for i := 0; i < 2; i++ {
			var m Message
			if err := websocket.JSON.Receive(ws, &m); err != nil {
				return
			}
			if m.Type != TypeReq {
				i--
				continue
			}
			res, _ := json.Marshal(map[string]string{"data": big, "method": m.Method})
			fw.send(t, Message{Type: TypeRes, ID: m.ID, Result: res})
		}
	}()
	for _, method := range []string{"first", "second"} {
		var out map[string]string
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := h.Call(ctx, dev.ID, method, nil, &out)
		cancel()
		if err != nil || out["data"] != big || out["method"] != method {
			t.Fatalf("%s: %v (got %d bytes)", method, err, len(out["data"]))
		}
	}
}

// pairDevice pairs a fake device and returns it with its id and token.
func pairDevice(t *testing.T, h *Hub, url string) (*fakeDevice, int64, string) {
	t.Helper()
	code, _ := h.Pair.NewCode()
	d := dial(t, url)
	d.send(t, Message{Type: TypePair, Code: code, Kind: KindChrome, Name: "pc"})
	p := d.next(t, TypePaired)
	d.next(t, TypeWelcome)
	return d, p.DeviceID, p.Token
}

func TestDropFailsPendingCalls(t *testing.T) {
	h, _, url := newHub(t)
	d, id, _ := pairDevice(t, h, url)
	errc := make(chan error, 1)
	start := time.Now()
	go func() { errc <- h.Call(context.Background(), id, "snapshot", nil, nil) }()
	d.next(t, TypeReq)
	_ = d.ws.Close() // the PC's link drops while the call waits
	select {
	case err := <-errc:
		if !IsCode(err, ErrCodeDropped) || !strings.Contains(err.Error(), "reconnects by itself") {
			t.Fatalf("want dropped, got %v", err)
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("took %v", time.Since(start))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("call still waiting after the device dropped")
	}
}

func TestResentReplyAfterReconnect(t *testing.T) {
	h, _, url := newHub(t)
	d, id, tok := pairDevice(t, h, url)

	// A call is sent; before answering, the device comes back on a new
	// socket (the old one is half-open) and resends its answer there.
	var out map[string]int
	errc := make(chan error, 1)
	go func() { errc <- h.Call(context.Background(), id, "snapshot", nil, &out) }()
	req := d.next(t, TypeReq)
	d2 := dial(t, url)
	d2.send(t, Message{Type: TypeHello, Token: tok, Kind: KindChrome})
	d2.next(t, TypeWelcome)
	d2.send(t, Message{Type: TypeRes, ID: req.ID, Result: json.RawMessage(`{"n":3}`)})
	select {
	case err := <-errc:
		if err != nil || out["n"] != 3 {
			t.Fatalf("resent reply: %v %v", out, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resent reply not accepted")
	}

	// New calls go to the new socket.
	go func() {
		m := d2.next(t, TypeReq)
		d2.send(t, Message{Type: TypeRes, ID: m.ID, Result: json.RawMessage(`{"n":4}`)})
	}()
	if err := h.Call(context.Background(), id, "x", nil, &out); err != nil || out["n"] != 4 {
		t.Fatalf("call on new socket: %v %v", out, err)
	}

	// A late reply for a call that already ended is dropped, not misrouted.
	if h.deliver(id, Message{Type: TypeRes, ID: req.ID}) {
		t.Fatal("late reply for an ended call was accepted")
	}
	h.mu.Lock()
	n := len(h.calls)
	h.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d calls left pending", n)
	}
}
