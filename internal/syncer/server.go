// Package syncer keeps sark desktop and the online panel in step over the
// node link (docs/device-protocol.md, "Sync and online models"): the server
// side answers sync.pull / sync.push / chat.lock / llm.models / llm.stream
// from paired PCs; the desktop side (Engine) pulls and pushes per-kind
// change batches and lends the server's models to the desktop's agent.
package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/store"
)

// Capabilities a node needs for the server methods.
const (
	CapSync   = "sync"
	CapModels = "online_models"
)

// Methods is the server-side allow-list of device requests.
func Methods() map[string]string {
	return map[string]string{
		"sync.pull":   CapSync,
		"sync.push":   CapSync,
		"chat.lock":   CapSync,
		"llm.models":  CapModels,
		"llm.stream":  CapModels,
		"sync.status": CapSync,
	}
}

// ErrCodeBusy: the chat is running on the other side.
const ErrCodeBusy = "busy"

// Server answers paired PCs.
type Server struct {
	St  *store.Store
	Box *secret.Box
	// Running reports whether a chat has an active run on the server.
	Running func(chatID int64) bool
	// PriceFor prices a model of a provider (agent.PriceFor).
	PriceFor func(ctx context.Context, p store.Provider, model string) (store.Price, bool)
	// ListModels lists a provider's models (the panel's cached listing).
	ListModels func(ctx context.Context, providerID int64) ([]llm.ModelInfo, error)

	mu    sync.Mutex
	locks map[string]int64 // chat uuid -> device running it
}

// DevSync is what the online panel shows about a PC's sync.
type DevSync struct {
	At      int64   `json:"at"`     // last pull or push (unix)
	Pulled  int64   `json:"pulled"` // items sent to the PC, total
	Pushed  int64   `json:"pushed"` // items taken from the PC, total
	Calls   int64   `json:"model_calls"`
	CostUSD float64 `json:"model_cost"` // online models used from the PC
}

func devKey(id int64) string { return fmt.Sprintf("sync_dev:%d", id) }

// DeviceSync returns the saved sync record of a PC.
func (s *Server) DeviceSync(id int64) DevSync {
	var d DevSync
	if v, _ := s.St.GetKV(devKey(id)); v != "" {
		_ = json.Unmarshal([]byte(v), &d)
	}
	return d
}

func (s *Server) noteDev(id int64, f func(*DevSync)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.DeviceSync(id)
	f(&d)
	b, _ := json.Marshal(d)
	_ = s.St.SetKV(devKey(id), string(b))
}

// DeviceGone drops the run locks of a PC that disconnected.
func (s *Server) DeviceGone(dev int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for u, d := range s.locks {
		if d == dev {
			delete(s.locks, u)
		}
	}
}

// CheckRun refuses to start a chat on the server while a PC runs it.
func (s *Server) CheckRun(chatID int64) error {
	u := s.St.ChatUUID(chatID)
	if u == "" {
		return nil
	}
	s.mu.Lock()
	dev, ok := s.locks[u]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	name := fmt.Sprintf("#%d", dev)
	if d, err := s.St.GetDevice(dev); err == nil {
		name = d.Name
	}
	return fmt.Errorf("this chat is running in sark desktop on the PC %q right now; wait until it finishes there (or stop it there), then continue here", name)
}

// LockedBy reports which PC runs a chat (0 = none).
func (s *Server) LockedBy(chatID int64) int64 {
	u := s.St.ChatUUID(chatID)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.locks[u]
}

func bad(err error) error {
	return &devices.Error{Code: devices.ErrCodeBadRequest, Message: err.Error()}
}

// PullParams / PullResult are sync.pull.
type PullParams struct {
	Kind     string `json:"kind"`
	After    int64  `json:"after"`
	Limit    int    `json:"limit"`
	WithKeys bool   `json:"with_keys"`
}

// PullResult is a batch of changes.
type PullResult struct {
	Items     []store.SyncItem `json:"items"`
	Next      int64            `json:"next"`
	Remaining int              `json:"remaining"`
}

// PushParams are sync.push.
type PushParams struct {
	Kind  string           `json:"kind"`
	Items []store.SyncItem `json:"items"`
}

// LockParams are chat.lock.
type LockParams struct {
	ChatUUID string `json:"chat_uuid"`
	Lock     bool   `json:"lock"`
}

// StreamParams are llm.stream.
type StreamParams struct {
	ProviderUUID string      `json:"provider_uuid"`
	Request      llm.Request `json:"request"`
}

// StreamResult is the end of llm.stream.
type StreamResult struct {
	Message    llm.Message `json:"message"`
	Usage      llm.Usage   `json:"usage"`
	StopReason string      `json:"stop_reason"`
	CostUSD    float64     `json:"cost_usd"`
	Priced     bool        `json:"priced"`
}

// StreamChunk is one part of llm.stream: text, or a keep-alive.
type StreamChunk struct {
	T string `json:"t,omitempty"`
	K int    `json:"k,omitempty"`
}

func validKind(k string) bool {
	for _, x := range store.SyncKinds {
		if x == k {
			return true
		}
	}
	return false
}

// Handle is devices.Hub.Handle.
func (s *Server) Handle(ctx context.Context, dev store.Device, method string, params json.RawMessage, chunk func(any) error) (any, error) {
	origin := fmt.Sprintf("dev:%d", dev.ID)
	switch method {
	case "sync.status":
		return map[string]any{"max_seq": s.St.SyncMaxSeq(), "device_id": dev.ID}, nil
	case "sync.pull":
		var p PullParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, bad(err)
		}
		if !validKind(p.Kind) {
			return nil, bad(fmt.Errorf("unknown kind %q", p.Kind))
		}
		items, next, rem, err := s.St.SyncExport(p.Kind, p.After, p.Limit, store.SyncOptions{Origin: origin, WithKeys: p.WithKeys, Decrypt: s.Box.Decrypt})
		if err != nil {
			return nil, err
		}
		s.noteDev(dev.ID, func(d *DevSync) { d.At, d.Pulled = time.Now().Unix(), d.Pulled+int64(len(items)) })
		return PullResult{Items: items, Next: next, Remaining: rem}, nil
	case "sync.push":
		var p PushParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, bad(err)
		}
		if !validKind(p.Kind) {
			return nil, bad(fmt.Errorf("unknown kind %q", p.Kind))
		}
		for _, it := range p.Items {
			if it.Kind != p.Kind {
				return nil, bad(errors.New("item of another kind in the batch"))
			}
		}
		n, err := s.St.SyncApply(ctx, p.Items, store.SyncOptions{Origin: origin, Encrypt: s.Box.Encrypt, AcceptIn: serverAccept})
		if err != nil {
			return nil, err
		}
		s.noteDev(dev.ID, func(d *DevSync) { d.At, d.Pushed = time.Now().Unix(), d.Pushed+int64(len(p.Items)) })
		return map[string]int{"applied": n}, nil
	case "chat.lock":
		var p LockParams
		if err := json.Unmarshal(params, &p); err != nil || p.ChatUUID == "" {
			return nil, bad(errors.New("chat_uuid is required"))
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.locks == nil {
			s.locks = map[string]int64{}
		}
		if !p.Lock {
			if s.locks[p.ChatUUID] == dev.ID {
				delete(s.locks, p.ChatUUID)
			}
			return map[string]bool{"ok": true}, nil
		}
		if id := s.St.ChatIDByUUID(p.ChatUUID); id != 0 && s.Running != nil && s.Running(id) {
			return nil, &devices.Error{Code: ErrCodeBusy, Message: "this chat is running on the online server right now; wait until it finishes there (or stop it there), then continue here"}
		}
		if d, ok := s.locks[p.ChatUUID]; ok && d != dev.ID {
			return nil, &devices.Error{Code: ErrCodeBusy, Message: "this chat is running on another PC right now"}
		}
		s.locks[p.ChatUUID] = dev.ID
		return map[string]bool{"ok": true}, nil
	case "llm.models":
		var p struct {
			ProviderUUID string `json:"provider_uuid"`
		}
		_ = json.Unmarshal(params, &p)
		prov, err := s.provider(dev, p.ProviderUUID)
		if err != nil {
			return nil, err
		}
		return s.ListModels(ctx, prov.ID)
	case "llm.stream":
		var p StreamParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, bad(err)
		}
		prov, err := s.provider(dev, p.ProviderUUID)
		if err != nil {
			return nil, err
		}
		key, err := s.Box.Decrypt(prov.APIKeyEnc)
		if err != nil {
			return nil, fmt.Errorf("the server cannot read this provider's API key: %v", err)
		}
		pc := llm.ProviderConfig{Kind: prov.Kind, BaseURL: prov.BaseURL, APIKey: key}
		req := p.Request
		req.IdleTimeout = 0 // the PC watches for silence itself
		var cmu sync.Mutex
		send := func(c StreamChunk) error {
			cmu.Lock()
			defer cmu.Unlock()
			return chunk(c)
		}
		stop := make(chan struct{})
		defer close(stop)
		go func() { // keep-alives tell the PC the call is alive while the model thinks
			t := time.NewTicker(10 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ctx.Done():
					return
				case <-t.C:
					_ = send(StreamChunk{K: 1})
				}
			}
		}()
		resp, err := llm.Stream(ctx, pc, req, func(t string) { _ = send(StreamChunk{T: t}) })
		if resp == nil {
			if err == nil {
				err = errors.New("no answer from the model")
			}
			return nil, err
		}
		price, priced := store.Price{}, false
		if s.PriceFor != nil {
			price, priced = s.PriceFor(ctx, prov, req.Model)
		}
		cost := cost(price, resp.Usage)
		s.noteDev(dev.ID, func(d *DevSync) { d.Calls++; d.CostUSD += cost })
		if err != nil { // partial answer: the PC keeps what came and reports the error
			if resp.Message.Content == "" && len(resp.Message.ToolCalls) == 0 {
				return nil, err
			}
			resp.StopReason = "error: " + err.Error()
		}
		return StreamResult{Message: resp.Message, Usage: resp.Usage, StopReason: resp.StopReason, CostUSD: cost, Priced: priced}, nil
	}
	return nil, &devices.Error{Code: devices.ErrCodeUnsupported, Message: "unknown method " + method}
}

// cost mirrors agent.Cost (no import cycle).
func cost(pr store.Price, u llm.Usage) float64 {
	in := float64(u.InputTokens - u.CacheRead - u.CacheWrite)
	if in < 0 {
		in = 0
	}
	rf, wf := u.ReadFactor, u.WriteFactor
	if rf == 0 {
		rf = 1
	}
	if wf == 0 {
		wf = 1
	}
	in += float64(u.CacheRead)*rf + float64(u.CacheWrite)*wf
	return in*pr.Input/1e6 + float64(u.OutputTokens)*pr.Output/1e6
}

func (s *Server) provider(dev store.Device, uuid string) (store.Provider, error) {
	p, err := s.St.ProviderByUUID(uuid)
	if err != nil {
		return p, &devices.Error{Code: devices.ErrCodeNotFound, Message: "the online server has no such provider (it was deleted or not synced yet)"}
	}
	if p.Kind == llm.KindPCNode && p.BaseURL == node.Ref(dev.ID) {
		return p, &devices.Error{Code: devices.ErrCodeDenied, Message: "this provider is this PC's own model server; use the local provider here"}
	}
	if p.Kind == llm.KindOnline {
		return p, &devices.Error{Code: devices.ErrCodeDenied, Message: "not a provider of the online server"}
	}
	return p, nil
}

// serverAccept: providers from a PC are kept only with their key (a
// keyless copy could not be used here), never the PC's view of server or
// node providers.
func serverAccept(p *store.SyncProviderData, local *store.Provider) bool {
	if p.Kind == llm.KindOnline || p.Kind == llm.KindPCNode || strings.HasPrefix(p.BaseURL, "server:") {
		return false
	}
	if local != nil && (local.Kind == llm.KindPCNode || local.Kind == llm.KindOnline) {
		return false
	}
	return p.KeyIncluded || local != nil
}
