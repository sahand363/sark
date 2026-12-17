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
	maxFrame     = 32 << 20 // one message (screenshots); Chrome sends it in ~64 KB frames
	callTimeout  = 60 * time.Second
	touchEvery   = time.Minute
	maxNameRunes = 60
	// replyGrace is how long calls sent on a socket that the same device
	// replaced stay open: the extension resends an answer it could not send
	// once it is connected again.
	replyGrace = 15 * time.Second
)

// DroppedMessage is the error for calls cut off by a lost connection.
const DroppedMessage = "PC connection dropped; it reconnects by itself, try again in a few seconds"

// Hub tracks the connected devices and relays requests to them.
type Hub struct {
	st   *store.Store
	Pair *Pairing

	// Config returns what a device gets in "welcome" and "config" events
	// (for the Chrome extension: the deny list). May be nil.
	Config func(d store.Device) any
	// OnEvent is called for every event a device sends. May be nil.
	OnEvent func(deviceID int64, event string, data json.RawMessage)
	// Handle answers requests a device sends to the server (since 0.4.0,
	// nodes only). Only methods in ServerMethods reach it, and only from a
	// device that announced the method's capability. chunk sends one part
	// of a streamed answer. May be nil (every request is unsupported).
	Handle func(ctx context.Context, dev store.Device, method string, params json.RawMessage, chunk func(any) error) (any, error)
	// ServerMethods maps each method a device may call to the capability
	// it needs ("sync", "online_models").
	ServerMethods map[string]string

	mu    sync.Mutex
	conns map[int64]*Conn
	calls map[string]*call // pending calls by id, across reconnects
	next  atomic.Int64
}

// call is one request waiting for its answer. It belongs to the device, not
// to the socket: after a reconnect the answer may arrive on the new socket.
type call struct {
	dev    int64
	conn   *Conn // socket the request went out on
	ch     chan Message
	stream bool          // chunks may arrive before the res; delivery waits for room
	done   chan struct{} // closed when the caller stops waiting
	drop   chan struct{} // closed when the socket dropped
	once   sync.Once
}

func (cl *call) dropped() { cl.once.Do(func() { close(cl.drop) }) }

// NewHub returns an empty hub.
func NewHub(st *store.Store) *Hub {
	return &Hub{st: st, Pair: NewPairing(), conns: map[int64]*Conn{}, calls: map[string]*call{}}
}

// Conn is one connected device.
type Conn struct {
	hub       *Hub
	Device    store.Device
	ws        *websocket.Conn
	wmu       sync.Mutex
	mu        sync.Mutex
	state     json.RawMessage
	done      chan struct{}
	closeOnce sync.Once
	Remote    string
	Since     time.Time
	reqs      map[string]context.CancelFunc // requests from the device being answered
}

// maxDeviceReqs bounds the requests one device may have open at once.
const maxDeviceReqs = 16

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

// DeviceVersion is the software version a connected device reported ("" when offline).
func (h *Hub) DeviceVersion(id int64) string {
	if c := h.conn(id); c != nil {
		return c.Device.Version
	}
	return ""
}

// Online reports whether a device is connected.
func (h *Hub) Online(id int64) bool { return h.Status(id).Online }

func (h *Hub) conn(id int64) *Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[id]
}

// Call sends a request to a device and waits for the answer. out may be nil.
// Errors from the device come back as *Error. When the device's connection
// drops, the call fails at once with ErrCodeDropped.
func (h *Hub) Call(ctx context.Context, id int64, method string, params, out any) error {
	c := h.conn(id)
	if c == nil {
		return errf(ErrCodeOffline, "the device is not connected")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	cid, cl, end := h.newCall(c, id, false)
	defer end()
	if err := c.send(Message{Type: TypeReq, ID: cid, Method: method, Params: raw}); err != nil {
		return errf(ErrCodeDropped, DroppedMessage)
	}
	select {
	case <-cl.drop:
		return errf(ErrCodeDropped, DroppedMessage)
	case m := <-cl.ch:
		if m.Error != nil {
			return m.Error
		}
		if out != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errf(ErrCodeTimeout, "the device did not answer %s in time", method)
		}
		return ctx.Err()
	}
}

func (h *Hub) newCall(c *Conn, dev int64, stream bool) (string, *call, func()) {
	cid := "s" + strconv.FormatInt(h.next.Add(1), 10)
	n := 1
	if stream {
		n = 64
	}
	cl := &call{dev: dev, conn: c, ch: make(chan Message, n), stream: stream, done: make(chan struct{}), drop: make(chan struct{})}
	h.mu.Lock()
	h.calls[cid] = cl
	h.mu.Unlock()
	return cid, cl, func() {
		h.mu.Lock()
		delete(h.calls, cid)
		h.mu.Unlock()
		close(cl.done)
	}
}

// CallStream sends a request whose answer arrives as any number of "chunk"
// messages and then one "res" (kind node: http.request, shell.run). onChunk
// runs for each chunk in order; when it fails, or ctx ends, the device gets
// a "cancel" event for the call. There is no default deadline: the caller's
// ctx decides. A dropped connection fails at once.
func (h *Hub) CallStream(ctx context.Context, id int64, method string, params any, onChunk func(json.RawMessage) error) (json.RawMessage, error) {
	c := h.conn(id)
	if c == nil {
		return nil, errf(ErrCodeOffline, "the device is not connected")
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	cid, cl, end := h.newCall(c, id, true)
	defer end()
	cancel := func() {
		_ = c.send(Message{Type: TypeEvent, Event: "cancel", Data: json.RawMessage(`{"id":"` + cid + `"}`)})
	}
	if err := c.send(Message{Type: TypeReq, ID: cid, Method: method, Params: raw}); err != nil {
		return nil, errf(ErrCodeDropped, DroppedMessage)
	}
	for {
		select {
		case <-cl.drop:
			return nil, errf(ErrCodeDropped, DroppedMessage)
		case <-ctx.Done():
			cancel()
			return nil, ctx.Err()
		case m := <-cl.ch:
			if m.Type == TypeChunk {
				if err := onChunk(m.Data); err != nil {
					cancel()
					return nil, err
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

// deliver hands an answer to its call. An answer for a call that already
// ended (timed out, failed on a drop) or another device's call is dropped.
func (h *Hub) deliver(dev int64, m Message) bool {
	h.mu.Lock()
	cl := h.calls[m.ID]
	h.mu.Unlock()
	if cl == nil || cl.dev != dev {
		return false
	}
	if cl.stream {
		// Keep chunks in order and never drop one: wait for room (this
		// paces the device's socket) unless the caller has gone.
		select {
		case cl.ch <- m:
		case <-cl.done:
		}
		return true
	}
	if m.Type == TypeChunk {
		return false
	}
	select {
	case cl.ch <- m:
	default:
	}
	return true
}

// failCalls ends the pending calls sent on socket c with ErrCodeDropped.
func (h *Hub) failCalls(c *Conn) {
	h.mu.Lock()
	var cs []*call
	for _, cl := range h.calls {
		if cl.conn == c {
			cs = append(cs, cl)
		}
	}
	h.mu.Unlock()
	for _, cl := range cs {
		cl.dropped()
	}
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

// msgReader reads JSON messages from a device socket. Chrome splits a
// WebSocket message larger than ~64 KB into several frames; websocket.Message
// reads only one frame, so every larger answer (a page's accessibility tree,
// a screenshot) arrived cut, failed to parse, was dropped, and the call timed
// out ("the device did not answer in time"). Conn.Read joins frames, and a
// JSON decoder finds where each message ends.
type msgReader struct {
	ws  *websocket.Conn
	cr  *countReader
	dec *json.Decoder
}

func newMsgReader(ws *websocket.Conn, max int64) *msgReader {
	cr := &countReader{r: ws, max: max}
	return &msgReader{ws: ws, cr: cr, dec: json.NewDecoder(cr)}
}

// next reads one message, waiting at most idle for it.
func (r *msgReader) next(m *Message, idle time.Duration) error {
	_ = r.ws.SetReadDeadline(time.Now().Add(idle))
	r.cr.n = 0
	return r.dec.Decode(m)
}

var errTooLarge = errors.New("device message too large")

// countReader fails once a message would pass max bytes.
type countReader struct {
	r      interface{ Read([]byte) (int, error) }
	n, max int64
}

func (c *countReader) Read(p []byte) (int, error) {
	if c.n >= c.max {
		return 0, errTooLarge
	}
	if int64(len(p)) > c.max-c.n {
		p = p[:c.max-c.n]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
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
	rd := newMsgReader(ws, maxFrame)
	var first Message
	if err := rd.next(&first, authTimeout); err != nil {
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

	c := &Conn{hub: h, Device: dev, ws: ws, done: make(chan struct{}), Remote: ip, Since: time.Now(), state: first.State}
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
		replaced := h.conns[dev.ID] != c
		if !replaced {
			delete(h.conns, dev.ID)
		}
		h.mu.Unlock()
		c.close()
		if replaced {
			// The device is back on a new socket and resends answers it
			// could not send there; give them a moment, then fail the rest.
			time.AfterFunc(replyGrace, func() { h.failCalls(c) })
		} else {
			h.failCalls(c)
		}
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
		var m Message
		if err := rd.next(&m, readIdle); err != nil {
			if errors.Is(err, errTooLarge) {
				log.Printf("devices: %s sent a message over %d MB; closing", c, maxFrame>>20)
			}
			return // a broken stream cannot be resynchronised
		}
		switch m.Type {
		case TypeRes, TypeChunk:
			h.deliver(dev.ID, m)
		case TypePing:
			_ = c.send(Message{Type: TypePong})
		case TypePong:
		case TypeEvent:
			if m.Event == "cancel" { // the device gives up one of its own requests
				var d struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(m.Data, &d)
				c.mu.Lock()
				if cancel := c.reqs[d.ID]; cancel != nil {
					cancel()
				}
				c.mu.Unlock()
				continue
			}
			if m.Event == "state" && len(m.Data) > 0 {
				c.mu.Lock()
				c.state = m.Data
				c.mu.Unlock()
			}
			if h.OnEvent != nil {
				h.OnEvent(dev.ID, m.Event, m.Data)
			}
		case TypeReq:
			h.serveReq(c, m)
		}
	}
}

// serveReq answers one request from a device: method on the allow-list,
// capability announced by the device, at most maxDeviceReqs at a time.
// The answer is res (after any chunks); the device may cancel with the
// event "cancel" {id}; requests end when the socket closes.
func (h *Hub) serveReq(c *Conn, m Message) {
	need, ok := h.ServerMethods[m.Method]
	if !ok || h.Handle == nil || c.Device.Kind != KindNode {
		_ = c.send(Message{Type: TypeRes, ID: m.ID, Error: errf(ErrCodeUnsupported, "the server does not take %q from this device", m.Method)})
		return
	}
	has := false
	for _, x := range c.Device.Capabilities {
		has = has || x == need
	}
	if !has {
		_ = c.send(Message{Type: TypeRes, ID: m.ID, Error: errf(ErrCodeDenied, "%s needs the %q capability", m.Method, need)})
		return
	}
	if m.ID == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	if c.reqs == nil {
		c.reqs = map[string]context.CancelFunc{}
	}
	if len(c.reqs) >= maxDeviceReqs || c.reqs[m.ID] != nil {
		c.mu.Unlock()
		cancel()
		_ = c.send(Message{Type: TypeRes, ID: m.ID, Error: errf(ErrCodeFailed, "too many requests at once")})
		return
	}
	c.reqs[m.ID] = cancel
	c.mu.Unlock()
	go func() {
		select {
		case <-c.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.reqs, m.ID)
			c.mu.Unlock()
			cancel()
		}()
		res, err := h.Handle(ctx, c.Device, m.Method, m.Params, func(v any) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			return c.send(Message{Type: TypeChunk, ID: m.ID, Data: b})
		})
		out := Message{Type: TypeRes, ID: m.ID}
		if err != nil {
			var de *Error
			switch {
			case errors.As(err, &de):
				out.Error = de
			case ctx.Err() != nil:
				out.Error = errf(ErrCodeStopped, "cancelled")
			default:
				out.Error = errf(ErrCodeFailed, "%s", err.Error())
			}
		} else {
			out.Result, _ = json.Marshal(res)
		}
		_ = c.send(out)
	}()
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// String names a device for messages.
func (c *Conn) String() string { return fmt.Sprintf("%s %q", c.Device.Kind, c.Device.Name) }
