package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/net/websocket"

	"github.com/sahand363/sark/internal/store"
)

const (
	authTimeout  = 15 * time.Second // first frame (hello / pair) must arrive by then
	readIdle     = 90 * time.Second // devices ping every ~20 s
	pingEvery    = 30 * time.Second
	maxFrame     = 32 << 20 // screenshots
	callTimeout  = 60 * time.Second
	touchEvery   = time.Minute
	maxNameRunes = 60
)

// Hub tracks the connected devices and relays requests to them.
type Hub struct {
	st   *store.Store
	Pair *Pairing

	// Config returns what a device gets in "welcome" and "config" events
	// (for the Chrome extension: the deny list). May be nil.
	Config func(d store.Device) any
	// OnEvent is called for every event a device sends. May be nil.
	OnEvent func(deviceID int64, event string, data json.RawMessage)

	mu    sync.Mutex
	conns map[int64]*Conn
}

// NewHub returns an empty hub.
func NewHub(st *store.Store) *Hub {
	return &Hub{st: st, Pair: NewPairing(), conns: map[int64]*Conn{}}
}

// Conn is one connected device.
type Conn struct {
	hub       *Hub
	Device    store.Device
	ws        *websocket.Conn
	wmu       sync.Mutex
	mu        sync.Mutex
	pending   map[string]chan Message
	state     json.RawMessage
	next      atomic.Int64
	done      chan struct{}
	closeOnce sync.Once
	Remote    string
	Since     time.Time
}

// Status is what the panel shows about a device's connection.
type Status struct {
	Online bool            `json:"online"`
	Since  int64           `json:"since,omitempty"`
	Remote string          `json:"remote,omitempty"`
	State  json.RawMessage `json:"state,omitempty"` // as reported by the device (e.g. {"enabled":true})
}

// Status reports whether a device is connected and what it last reported.
func (h *Hub) Status(id int64) Status {
	h.mu.Lock()
	c := h.conns[id]
	h.mu.Unlock()
	if c == nil {
		return Status{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{Online: true, Since: c.Since.Unix(), Remote: c.Remote, State: c.state}
}

// Online reports whether a device is connected.
func (h *Hub) Online(id int64) bool { return h.Status(id).Online }

func (h *Hub) conn(id int64) *Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[id]
}

// Call sends a request to a device and waits for the answer. out may be nil.
// Errors from the device come back as *Error.
func (h *Hub) Call(ctx context.Context, id int64, method string, params, out any) error {
	c := h.conn(id)
	if c == nil {
		return errf(ErrCodeOffline, "the device is not connected")
	}
	return c.Call(ctx, method, params, out)
}

// Notify sends an event to a device (no answer).
func (h *Hub) Notify(id int64, event string, data any) error {
	c := h.conn(id)
	if c == nil {
		return errf(ErrCodeOffline, "the device is not connected")
	}
	b, _ := json.Marshal(data)
	return c.send(Message{Type: TypeEvent, Event: event, Data: b})
}

// PushConfig sends the current config to every connected device.
func (h *Hub) PushConfig() {
	if h.Config == nil {
		return
	}
	h.mu.Lock()
	cs := make([]*Conn, 0, len(h.conns))
	for _, c := range h.conns {
		cs = append(cs, c)
	}
	h.mu.Unlock()
	for _, c := range cs {
		b, _ := json.Marshal(h.Config(c.Device))
		_ = c.send(Message{Type: TypeEvent, Event: "config", Data: b})
	}
}

// Disconnect closes a device's connection, telling it why ("revoked" makes
// the extension forget its token).
func (h *Hub) Disconnect(id int64, reason string) {
	if c := h.conn(id); c != nil {
		_ = c.send(Message{Type: TypeBye, Reason: reason})
		c.close()
	}
}

// Call sends one request on this connection.
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	id := "s" + strconv.FormatInt(c.next.Add(1), 10)
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	ch := make(chan Message, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if err := c.send(Message{Type: TypeReq, ID: id, Method: method, Params: raw}); err != nil {
		return errf(ErrCodeOffline, "the device disconnected")
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return m.Error
		}
		if out != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-c.done:
		return errf(ErrCodeOffline, "the device disconnected")
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errf(ErrCodeTimeout, "the device did not answer %s in time", method)
		}
		return ctx.Err()
	}
}

func (c *Conn) send(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(20 * time.Second))
	return websocket.Message.Send(c.ws, string(b))
}

func (c *Conn) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.ws.Close()
	})
}

// Handler is the device socket endpoint (no panel login: a device proves
// itself with its token, or pairs with the one-time code).
func (h *Hub) Handler() http.Handler {
	return websocket.Server{
		// Any Origin: the extension's is chrome-extension://<id>. A web page
		// opening this socket gets nowhere without a token or the code.
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   h.serve,
	}
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func cleanName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if !utf8.ValidString(s) {
		s = ""
	}
	if r := []rune(s); len(r) > maxNameRunes {
		s = string(r[:maxNameRunes])
	}
	if s == "" {
		s = "My PC"
	}
	return s
}

func receive(ws *websocket.Conn, m *Message) error {
	var raw []byte
	if err := websocket.Message.Receive(ws, &raw); err != nil {
		return err
	}
	return json.Unmarshal(raw, m)
}

func sendRaw(ws *websocket.Conn, m Message) {
	b, _ := json.Marshal(m)
	_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_ = websocket.Message.Send(ws, string(b))
}

func (h *Hub) serve(ws *websocket.Conn) {
	defer ws.Close()
	ws.MaxPayloadBytes = maxFrame
	r := ws.Request()
	ip := remoteIP(r)
	_ = ws.SetReadDeadline(time.Now().Add(authTimeout))
	var first Message
	if err := receive(ws, &first); err != nil {
		return
	}
	var dev store.Device
	switch first.Type {
	case TypePair:
		ok, wait := h.Pair.Try(ip, first.Code)
		if wait > 0 {
			sendRaw(ws, Message{Type: TypeBye, Reason: "locked", Error: errf(ErrCodeDenied, "too many wrong codes; try again in %d minutes", int(wait.Minutes())+1)})
			return
		}
		if !ok {
			sendRaw(ws, Message{Type: TypeBye, Reason: "bad_code", Error: errf(ErrCodeDenied, "wrong or expired pairing code; make a new one in Settings > Browser")})
			return
		}
		kind := first.Kind
		if kind != KindChrome && kind != KindNode {
			kind = KindChrome
		}
		tok := NewToken()
		dev = store.Device{Name: cleanName(first.Name), Kind: kind, TokenHash: HashToken(tok), Capabilities: first.Capabilities,
			Version: clip(first.Version, 40), AskFirst: true}
		if err := h.st.AddDevice(&dev); err != nil {
			sendRaw(ws, Message{Type: TypeBye, Reason: "error", Error: errf(ErrCodeFailed, "could not save the device: %v", err)})
			return
		}
		log.Printf("devices: paired %s device %q (#%d) from %s", dev.Kind, dev.Name, dev.ID, ip)
		sendRaw(ws, Message{Type: TypePaired, DeviceID: dev.ID, Token: tok, Name: dev.Name})
	case TypeHello:
		d, err := h.st.DeviceByTokenHash(HashToken(first.Token))
		if first.Token == "" || err != nil {
			sendRaw(ws, Message{Type: TypeBye, Reason: "revoked", Error: errf(ErrCodeDenied, "this device is not paired (or was revoked); pair it again")})
			return
		}
		dev = d
		_ = h.st.TouchDevice(dev.ID, clip(first.Version, 40), first.Capabilities)
		dev.Version, dev.Capabilities = clip(first.Version, 40), first.Capabilities
	default:
		sendRaw(ws, Message{Type: TypeBye, Reason: "bad_request", Error: errf(ErrCodeBadRequest, "expected hello or pair")})
		return
	}

	c := &Conn{hub: h, Device: dev, ws: ws, pending: map[string]chan Message{}, done: make(chan struct{}), Remote: ip, Since: time.Now(), state: first.State}
	h.mu.Lock()
	old := h.conns[dev.ID]
	h.conns[dev.ID] = c
	h.mu.Unlock()
	if old != nil { // the same device reconnected; the old socket is dead or a duplicate
		_ = old.send(Message{Type: TypeBye, Reason: "replaced"})
		old.close()
	}
	defer func() {
		h.mu.Lock()
		if h.conns[dev.ID] == c {
			delete(h.conns, dev.ID)
		}
		h.mu.Unlock()
		c.close()
		_ = h.st.TouchDevice(dev.ID, "", nil)
		if h.OnEvent != nil {
			h.OnEvent(dev.ID, "disconnected", nil)
		}
	}()
	var cfg json.RawMessage
	if h.Config != nil {
		cfg, _ = json.Marshal(h.Config(dev))
	}
	if err := c.send(Message{Type: TypeWelcome, DeviceID: dev.ID, Name: dev.Name, Protocol: ProtocolVersion, Config: cfg}); err != nil {
		return
	}
	if h.OnEvent != nil {
		h.OnEvent(dev.ID, "connected", nil)
	}
	go func() { // server pings and last_seen
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		lastTouch := time.Now()
		for {
			select {
			case <-c.done:
				return
			case <-t.C:
			}
			if c.send(Message{Type: TypePing}) != nil {
				c.close()
				return
			}
			if time.Since(lastTouch) >= touchEvery {
				_ = h.st.TouchDevice(dev.ID, "", nil)
				lastTouch = time.Now()
			}
		}
	}()
	for {
		_ = ws.SetReadDeadline(time.Now().Add(readIdle))
		var m Message
		if err := receive(ws, &m); err != nil {
			var se *json.SyntaxError
			if errors.As(err, &se) {
				continue
			}
			return
		}
		switch m.Type {
		case TypeRes:
			c.mu.Lock()
			ch := c.pending[m.ID]
			c.mu.Unlock()
			if ch != nil {
				select {
				case ch <- m:
				default:
				}
			}
		case TypePing:
			_ = c.send(Message{Type: TypePong})
		case TypePong:
		case TypeEvent:
			if m.Event == "state" && len(m.Data) > 0 {
				c.mu.Lock()
				c.state = m.Data
				c.mu.Unlock()
			}
			if h.OnEvent != nil {
				h.OnEvent(dev.ID, m.Event, m.Data)
			}
		case TypeReq: // devices may not call the server yet
			_ = c.send(Message{Type: TypeRes, ID: m.ID, Error: errf(ErrCodeUnsupported, "the server does not take requests from devices (%s)", m.Method)})
		}
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// String names a device for messages.
func (c *Conn) String() string { return fmt.Sprintf("%s %q", c.Device.Kind, c.Device.Name) }
