package agent

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/sahand363/sark/internal/llm"
)

// Event is pushed to SSE subscribers.
type Event struct {
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
}

// Run is one execution of the agent loop for a chat. It outlives the HTTP
// request that started it; clients subscribe (and re-subscribe) via SSE.
type Run struct {
	ChatID int64
	ctx    context.Context
	cancel context.CancelFunc
	paused atomic.Bool
	// approveAll skips approvals for the rest of this run (user chose "Approve all").
	approveAll atomic.Bool

	mu        sync.Mutex
	events    []Event
	subs      map[chan Event]struct{}
	finished  bool
	approvals map[string]chan bool
	forced    map[string]bool // approvals "Approve all" must not answer (no sandbox)
	done      chan struct{}   // closed when the run has finished

	// Messages the user sent while this run was working. They are read
	// before the next model call; closing is set once the loop stopped
	// reading them, so a late message starts a new run instead.
	inbox   []queuedMsg
	closing bool
	saveMu  sync.Mutex // orders persisting the inbox

	// The current tool call's own context: Interrupt cancels it without
	// stopping the run.
	toolCancel  context.CancelFunc
	interrupted bool

	loaded map[string]bool // tool groups loaded on demand in this run
}

// addLoaded records tool groups loaded on demand in this run.
func (r *Run) addLoaded(groups ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loaded == nil {
		r.loaded = map[string]bool{}
	}
	for _, g := range groups {
		r.loaded[g] = true
	}
}

// loadedGroups returns the tool groups loaded on demand in this run.
func (r *Run) loadedGroups() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]bool{}
	for g := range r.loaded {
		out[g] = true
	}
	return out
}

// queuedMsg is a user message waiting in a run's inbox.
type queuedMsg struct {
	ID     int64       `json:"id"`
	Text   string      `json:"text"`
	Images []llm.Image `json:"images,omitempty"`
}

func newRun(chatID int64) *Run {
	ctx, cancel := context.WithCancel(context.Background())
	return &Run{ChatID: chatID, ctx: ctx, cancel: cancel, subs: map[chan Event]struct{}{}, approvals: map[string]chan bool{}, forced: map[string]bool{}, done: make(chan struct{})}
}

func (r *Run) emit(typ string, data any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emitLocked(typ, data)
}

func (r *Run) emitLocked(typ string, data any) {
	e := Event{Type: typ, Data: data}
	if r.finished {
		return
	}
	r.events = append(r.events, e)
	for ch := range r.subs {
		select {
		case ch <- e:
		default: // slow subscriber: drop it, the client will reconnect and replay
			close(ch)
			delete(r.subs, ch)
		}
	}
}

func (r *Run) finish(state string) {
	r.emit("end", map[string]string{"state": state})
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return
	}
	r.finished = true
	for ch := range r.subs {
		close(ch)
	}
	r.subs = map[chan Event]struct{}{}
	close(r.done)
	r.mu.Unlock()
	r.cancel()
}

// enqueue adds a message to the inbox and announces it. It returns false
// when the loop no longer reads the inbox (the run is ending).
func (r *Run) enqueue(q queuedMsg) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing || r.finished {
		return false
	}
	r.inbox = append(r.inbox, q)
	r.emitLocked("queued", map[string]any{"id": q.ID, "text": q.Text, "images": len(q.Images)})
	return true
}

// takeInbox removes and returns every waiting message.
func (r *Run) takeInbox() []queuedMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	q := r.inbox
	r.inbox = nil
	return q
}

// closeInbox stops accepting messages and returns the unread ones.
func (r *Run) closeInbox() []queuedMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closing = true
	q := r.inbox
	r.inbox = nil
	return q
}

func (r *Run) inboxSnapshot() []queuedMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]queuedMsg(nil), r.inbox...)
}

// InboxLen reports how many messages wait to be read.
func (r *Run) InboxLen() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inbox)
}

// toolContext derives the context for one tool call; Interrupt cancels it.
func (r *Run) toolContext() (context.Context, func() bool) {
	ctx, cancel := context.WithCancel(r.ctx)
	r.mu.Lock()
	r.toolCancel, r.interrupted = cancel, false
	r.mu.Unlock()
	return ctx, func() bool {
		r.mu.Lock()
		was := r.interrupted
		r.toolCancel, r.interrupted = nil, false
		r.mu.Unlock()
		cancel()
		return was
	}
}

// interrupt cancels the running tool call, if any.
func (r *Run) interrupt() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.toolCancel == nil || r.finished {
		return false
	}
	r.interrupted = true
	r.toolCancel()
	return true
}

// Subscribe returns the events so far and a channel for new ones. The
// channel is closed when the run ends. If the run already ended, ch is nil.
func (r *Run) Subscribe() (replay []Event, ch chan Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	replay = append([]Event(nil), r.events...)
	if r.finished {
		return replay, nil
	}
	ch = make(chan Event, 4096)
	r.subs[ch] = struct{}{}
	return replay, ch
}

// Unsubscribe detaches a subscriber.
func (r *Run) Unsubscribe(ch chan Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.subs[ch]; ok {
		delete(r.subs, ch)
		close(ch)
	}
}

// Finished reports whether the run ended.
func (r *Run) Finished() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.finished
}

func (r *Run) waitApproval(ctx context.Context, callID string, forced bool) (bool, error) {
	ch := make(chan bool, 1)
	r.mu.Lock()
	r.approvals[callID] = ch
	if forced {
		r.forced[callID] = true
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.approvals, callID)
		delete(r.forced, callID)
		r.mu.Unlock()
	}()
	select {
	case ok := <-ch:
		return ok, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (r *Run) answer(callID string, ok bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, found := r.approvals[callID]
	if found {
		select {
		case ch <- ok:
		default:
		}
	}
	return found
}
