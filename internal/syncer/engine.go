package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/store"
)

// Prefs are the desktop's Settings > Online server > Sync choices.
type Prefs struct {
	Enabled   bool `json:"enabled"`
	Chats     bool `json:"chats"`     // projects, chats and messages
	Settings  bool `json:"settings"`  // general settings, pricing, model table
	Providers bool `json:"providers"` // provider definitions
	Keys      bool `json:"keys"`      // also API keys (off by default)
}

// DefaultPrefs: everything but keys.
func DefaultPrefs() Prefs {
	return Prefs{Enabled: true, Chats: true, Settings: true, Providers: true}
}

// Status is shown in the desktop panel.
type Status struct {
	State     string         `json:"state"` // off | offline | idle | syncing | error
	LastSync  int64          `json:"last_sync,omitempty"`
	Error     string         `json:"error,omitempty"`
	Pending   map[string]int `json:"pending"`
	Progress  string         `json:"progress,omitempty"`
	Pulled    int            `json:"pulled"` // items taken in by the last sync
	Pushed    int            `json:"pushed"`
	FirstDone bool           `json:"first_done"` // the initial full sync finished
}

const (
	kvPrefs   = "sync_prefs"
	kvAlias   = "sync_alias" // server provider uuid -> local provider uuid
	kvPeer    = "sync_peer"
	kvLast    = "sync_last"
	kvFirst   = "sync_first_done"
	originRem = "remote"
	batch     = 200
)

// Engine is the desktop side of sync.
type Engine struct {
	St   *store.Store
	Box  *secret.Box
	Node *node.Client
	// ServerURL returns the online panel's address (to notice a new pairing).
	ServerURL func() string
	// OnApplied is called after changes from the server were applied.
	OnApplied func()

	mu     sync.Mutex
	status Status
	alias  map[string]string
	kick   chan struct{}
	round  sync.Mutex
	lastOK time.Time
}

// NewEngine returns a stopped engine; call Run.
func NewEngine(st *store.Store, box *secret.Box, n *node.Client) *Engine {
	e := &Engine{St: st, Box: box, Node: n, kick: make(chan struct{}, 1), status: Status{State: "off", Pending: map[string]int{}}}
	e.loadAlias()
	if v, _ := st.GetKV(kvLast); v != "" {
		fmt.Sscan(v, &e.status.LastSync) //nolint:errcheck
	}
	v, _ := st.GetKV(kvFirst)
	e.status.FirstDone = v == "1"
	return e
}

// Prefs loads the sync choices.
func (e *Engine) Prefs() Prefs {
	p := DefaultPrefs()
	if v, _ := e.St.GetKV(kvPrefs); v != "" {
		_ = json.Unmarshal([]byte(v), &p)
	}
	return p
}

// SetPrefs saves the sync choices and syncs.
func (e *Engine) SetPrefs(p Prefs) error {
	old := e.Prefs()
	b, _ := json.Marshal(p)
	if err := e.St.SetKV(kvPrefs, string(b)); err != nil {
		return err
	}
	if p.Keys && !old.Keys { // send and fetch the keys that were held back before
		_, _ = e.St.SyncMarkAll(store.SyncProvider)
		e.setCursor("pull", store.SyncProvider, 0)
	}
	e.Kick()
	return nil
}

// Kick asks for a sync round soon.
func (e *Engine) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// Status reports the sync state with current pending counts.
func (e *Engine) Status() Status {
	e.mu.Lock()
	st := e.status
	e.mu.Unlock()
	st.Pending = e.pending()
	p := e.Prefs()
	switch {
	case !p.Enabled:
		st.State = "off"
	case e.Node == nil || !e.Node.Online():
		if st.State != "error" {
			st.State = "offline"
		}
	}
	return st
}

func (e *Engine) set(f func(*Status)) {
	e.mu.Lock()
	f(&e.status)
	e.mu.Unlock()
}

func (e *Engine) kinds() []string {
	p := e.Prefs()
	var out []string
	for _, k := range store.SyncKinds {
		switch k {
		case store.SyncProvider:
			if p.Providers {
				out = append(out, k)
			}
		case store.SyncModel, store.SyncSettings:
			if p.Settings {
				out = append(out, k)
			}
		default:
			if p.Chats {
				out = append(out, k)
			}
		}
	}
	return out
}

func cursorKey(dir, kind string) string { return "sync_" + dir + ":" + kind }

func (e *Engine) cursor(dir, kind string) int64 {
	var n int64
	if v, _ := e.St.GetKV(cursorKey(dir, kind)); v != "" {
		fmt.Sscan(v, &n) //nolint:errcheck
	}
	return n
}

func (e *Engine) setCursor(dir, kind string, n int64) {
	_ = e.St.SetKV(cursorKey(dir, kind), fmt.Sprint(n))
}

func (e *Engine) pending() map[string]int {
	out := map[string]int{}
	for _, k := range e.kinds() {
		if n := e.St.SyncPending(k, e.cursor("push", k), originRem); n > 0 {
			out[k] = n
		}
	}
	return out
}

func (e *Engine) loadAlias() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.alias = map[string]string{}
	if v, _ := e.St.GetKV(kvAlias); v != "" {
		_ = json.Unmarshal([]byte(v), &e.alias)
	}
}

func (e *Engine) saveAlias() {
	e.mu.Lock()
	b, _ := json.Marshal(e.alias)
	e.mu.Unlock()
	_ = e.St.SetKV(kvAlias, string(b))
}

// IsLocalModelServer reports an OpenAI-compatible provider on this PC's
// loopback (LM Studio, Ollama): it stays on the PC; the server reaches it
// as its pc_node provider.
func IsLocalModelServer(kind, base string) bool {
	if kind != llm.KindOpenAICompat {
		return false
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (e *Engine) options(withKeys bool) store.SyncOptions {
	e.mu.Lock()
	alias := make(map[string]string, len(e.alias))
	for k, v := range e.alias {
		alias[k] = v
	}
	e.mu.Unlock()
	rev := map[string]string{}
	for k, v := range alias {
		if v != "" {
			rev[v] = k
		}
	}
	myID := int64(0)
	if e.Node != nil {
		myID = e.Node.Status().DeviceID
	}
	// The local model server this PC offers (the first loopback provider).
	lm := ""
	if ps, err := e.St.ListProviders(); err == nil {
		for _, p := range ps {
			if IsLocalModelServer(p.Kind, p.BaseURL) {
				if u := e.St.ProviderUUID(p.ID); u != "" {
					lm = u
					break
				}
			}
		}
	}
	return store.SyncOptions{
		Origin:      originRem,
		WithKeys:    withKeys,
		Decrypt:     e.Box.Decrypt,
		Encrypt:     e.Box.Encrypt,
		ProviderOut: func(u string) string { return rev[u] },
		ProviderIn:  func(u string) string { return alias[u] },
		SkipOut: func(p store.SyncProviderData) bool {
			return p.Kind == llm.KindOnline || p.Kind == llm.KindPCNode || IsLocalModelServer(p.Kind, p.BaseURL)
		},
		AcceptIn: func(p *store.SyncProviderData, local *store.Provider) bool {
			switch {
			case p.Kind == llm.KindOnline:
				return false
			case p.Kind == llm.KindPCNode && myID != 0 && p.BaseURL == node.Ref(myID):
				// The server's provider for this very PC is the local one.
				alias[p.UUID] = lm
				e.mu.Lock()
				e.alias[p.UUID] = lm
				e.mu.Unlock()
				return false
			case p.KeyIncluded && p.Kind != llm.KindPCNode:
				return true
			case local != nil && local.Kind != llm.KindOnline && local.HasKey:
				p.Kind, p.BaseURL = local.Kind, local.BaseURL // keep the key this PC has
				return true
			}
			// Everything else is used through the server, with its key.
			p.Kind, p.BaseURL = llm.KindOnline, "server:"+p.UUID
			return true
		},
	}
}

// Run syncs while the PC is online: soon after a change here, after
// Kick / Sync now, and every 30 s for changes on the server.
func (e *Engine) Run(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		kicked := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-e.kick:
			kicked = true
		}
		if !e.Prefs().Enabled || e.Node == nil || !e.Node.Online() {
			continue
		}
		e.mu.Lock()
		due := time.Since(e.lastOK) > 30*time.Second || e.status.State == "error" && time.Since(e.lastOK) > 10*time.Second
		e.mu.Unlock()
		if !kicked && !due && len(e.pending()) == 0 {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		if err := e.Round(rctx); err != nil && ctx.Err() == nil {
			log.Printf("sync: %v", err)
		}
		cancel()
	}
}

// Round pulls everything new from the server, then pushes everything new
// here. Cursors are saved after each batch, so a broken link resumes.
func (e *Engine) Round(ctx context.Context) error {
	e.round.Lock()
	defer e.round.Unlock()
	if e.Node == nil || !e.Node.Online() {
		return node.ErrOffline
	}
	p := e.Prefs()
	e.checkPeer()
	e.set(func(s *Status) { s.State, s.Error, s.Progress, s.Pulled, s.Pushed = "syncing", "", "", 0, 0 })
	err := e.round1(ctx, p)
	if err != nil {
		e.set(func(s *Status) { s.State, s.Error, s.Progress = "error", err.Error(), "" })
		e.mu.Lock()
		e.lastOK = time.Now()
		e.mu.Unlock()
		return err
	}
	now := time.Now()
	_ = e.St.SetKV(kvLast, fmt.Sprint(now.Unix()))
	_ = e.St.SetKV(kvFirst, "1")
	e.mu.Lock()
	e.lastOK = now
	e.mu.Unlock()
	e.set(func(s *Status) { s.State, s.LastSync, s.Progress, s.FirstDone = "idle", now.Unix(), "", true })
	return nil
}

func (e *Engine) round1(ctx context.Context, p Prefs) error {
	applied := 0
	for _, k := range e.kinds() {
		for {
			after := e.cursor("pull", k)
			raw, err := e.Node.Request(ctx, "sync.pull", PullParams{Kind: k, After: after, Limit: batch, WithKeys: p.Keys}, nil)
			if err != nil {
				return fmt.Errorf("pull %s: %w", k, err)
			}
			var res PullResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("pull %s: %w", k, err)
			}
			if len(res.Items) > 0 {
				n, err := e.St.SyncApply(ctx, res.Items, e.options(p.Keys))
				if k == store.SyncProvider {
					e.saveAlias()
				}
				if err != nil {
					return fmt.Errorf("apply %s: %w", k, err)
				}
				applied += n
				e.set(func(s *Status) { s.Pulled += len(res.Items) })
			}
			if res.Next > after {
				e.setCursor("pull", k, res.Next)
			}
			e.set(func(s *Status) { s.Progress = fmt.Sprintf("receiving %s: %d left", k, res.Remaining) })
			if res.Remaining == 0 || res.Next <= after {
				break
			}
		}
	}
	if applied > 0 && e.OnApplied != nil {
		e.OnApplied()
	}
	for _, k := range e.kinds() {
		for {
			after := e.cursor("push", k)
			items, next, rem, err := e.St.SyncExport(k, after, batch, e.options(p.Keys))
			if err != nil {
				return fmt.Errorf("export %s: %w", k, err)
			}
			if len(items) > 0 {
				if _, err := e.Node.Request(ctx, "sync.push", PushParams{Kind: k, Items: items}, nil); err != nil {
					return fmt.Errorf("push %s: %w", k, err)
				}
				e.set(func(s *Status) { s.Pushed += len(items) })
			}
			if next > after {
				e.setCursor("push", k, next)
			}
			e.set(func(s *Status) { s.Progress = fmt.Sprintf("sending %s: %d left", k, rem) })
			if rem == 0 || next <= after {
				break
			}
		}
	}
	return nil
}

// checkPeer starts over (full sync) when the PC was paired anew.
func (e *Engine) checkPeer() {
	peer := fmt.Sprint(e.Node.Status().DeviceID)
	if e.ServerURL != nil {
		peer = strings.TrimRight(e.ServerURL(), "/") + "#" + peer
	}
	old, _ := e.St.GetKV(kvPeer)
	if old == peer {
		return
	}
	for _, k := range store.SyncKinds {
		e.setCursor("pull", k, 0)
		e.setCursor("push", k, 0)
	}
	e.mu.Lock()
	e.alias = map[string]string{}
	e.mu.Unlock()
	e.saveAlias()
	_ = e.St.SetKV(kvFirst, "")
	_ = e.St.SetSettingsSyncAt(0) // the online panel's settings win the first sync
	_ = e.St.SetKV(kvPeer, peer)
	e.set(func(s *Status) { s.FirstDone = false })
}

// ---------- run locks ----------

// BeforeRun asks the server for the chat's run lock (agent.BeforeRun). It
// refuses only when the chat runs on the server or another PC; offline,
// the chat runs here.
func (e *Engine) BeforeRun(chatID int64) error {
	p := e.Prefs()
	if !p.Enabled || !p.Chats || e.Node == nil || !e.Node.Online() {
		return nil
	}
	u := e.St.ChatUUID(chatID)
	if u == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := e.Node.Request(ctx, "chat.lock", LockParams{ChatUUID: u, Lock: true}, nil)
	if devices.IsCode(err, ErrCodeBusy) {
		return errors.New(err.Error())
	}
	if err == nil {
		// Take in what the server added to this chat before running it.
		rctx, rcancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = e.Round(rctx)
		rcancel()
	}
	return nil
}

// AfterRun releases the lock and sends the finished turn.
func (e *Engine) AfterRun(chatID int64) {
	u := e.St.ChatUUID(chatID)
	if u == "" || e.Node == nil || !e.Node.Online() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = e.Node.Request(ctx, "chat.lock", LockParams{ChatUUID: u, Lock: false}, nil)
		e.Kick()
	}()
}

// ---------- online models ----------

// Hooks are llm.Online for sark desktop: online providers go through the
// node link to the server, which calls the model with its own key.
func (e *Engine) Hooks() *llm.OnlineHooks {
	return &llm.OnlineHooks{Models: e.models, Stream: e.stream}
}

func serverUUID(p llm.ProviderConfig) (string, error) {
	u, ok := strings.CutPrefix(p.BaseURL, "server:")
	if !ok || u == "" {
		return "", errors.New("online provider without a server reference")
	}
	return u, nil
}

func offlineErr(err error) error {
	if devices.IsCode(err, devices.ErrCodeOffline) {
		return errors.New("the online server is not connected: models of the online panel need the link in Settings > Online server (local models still work)")
	}
	return err
}

func (e *Engine) models(ctx context.Context, p llm.ProviderConfig) ([]llm.ModelInfo, error) {
	u, err := serverUUID(p)
	if err != nil {
		return nil, err
	}
	if e.Node == nil {
		return nil, offlineErr(node.ErrOffline)
	}
	raw, err := e.Node.Request(ctx, "llm.models", map[string]string{"provider_uuid": u}, nil)
	if err != nil {
		return nil, offlineErr(err)
	}
	var out []llm.ModelInfo
	return out, json.Unmarshal(raw, &out)
}

func (e *Engine) stream(ctx context.Context, p llm.ProviderConfig, req llm.Request, onText func(string), activity func()) (*llm.Response, error) {
	u, err := serverUUID(p)
	if err != nil {
		return nil, err
	}
	if e.Node == nil {
		return nil, offlineErr(node.ErrOffline)
	}
	var text strings.Builder
	raw, err := e.Node.Request(ctx, "llm.stream", StreamParams{ProviderUUID: u, Request: req}, func(b json.RawMessage) error {
		activity()
		var c StreamChunk
		if json.Unmarshal(b, &c) == nil && c.T != "" {
			text.WriteString(c.T)
			onText(c.T)
		}
		return nil
	})
	if err != nil {
		if text.Len() > 0 { // keep what streamed before the break
			return &llm.Response{Message: llm.Message{Role: "assistant", Content: text.String()}}, offlineErr(err)
		}
		return nil, offlineErr(err)
	}
	var res StreamResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	c := res.CostUSD
	resp := &llm.Response{Message: res.Message, Usage: res.Usage, StopReason: res.StopReason, CostUSD: &c}
	if strings.HasPrefix(res.StopReason, "error: ") {
		return resp, errors.New(strings.TrimPrefix(res.StopReason, "error: "))
	}
	return resp, nil
}
