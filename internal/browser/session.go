package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/textdiff"
)

const (
	idleClose      = 10 * time.Minute // a chat's server Chromium closes after this long unused
	permissionWait = 2 * time.Minute
	actionSnapMax  = 20000 // default snapshot chars attached to an action result (Settings > Browser)
	fullSnapMax    = 40000 // default chars of a browser_snapshot
	diffMaxPct     = 60    // default: send only changed lines when at most this % of the page changed
)

// Target says which browser a chat uses.
type Target struct {
	Device int64 // 0 = the server's Chromium
	Ask    bool  // no choice yet: the agent must ask the user
}

// ParseTarget reads "server", "device:<id>" or "ask".
func ParseTarget(s string) (Target, error) {
	switch s = strings.TrimSpace(s); {
	case s == "" || s == "server":
		return Target{}, nil
	case s == "ask":
		return Target{Ask: true}, nil
	case strings.HasPrefix(s, "device:"):
		id, err := strconv.ParseInt(strings.TrimPrefix(s, "device:"), 10, 64)
		if err != nil || id <= 0 {
			return Target{}, fmt.Errorf("bad browser %q", s)
		}
		return Target{Device: id}, nil
	}
	return Target{}, fmt.Errorf("bad browser %q (use server or device:<id>)", s)
}

func (t Target) String() string {
	switch {
	case t.Ask:
		return "ask"
	case t.Device > 0:
		return "device:" + strconv.FormatInt(t.Device, 10)
	}
	return "server"
}

// Env is what one tool call knows about its chat.
type Env struct {
	ChatID    int64
	ChatTitle string
	Notify    func(string) // shows a short note in the chat (may be nil)
}

// Manager owns the per-chat browser sessions.
type Manager struct {
	St  *store.Store
	Hub *devices.Hub

	mu      sync.Mutex
	sess    map[int64]*Session
	allowed map[[2]int64]bool // (device, chat) the user allowed on the PC
	stop    chan struct{}

	// Busy reports whether a chat has a task running (set by the agent).
	// PC tabs are never released while a chat that used them is busy.
	Busy func(chatID int64) bool
	// release detaches sark from a PC's tabs (the extension's "release").
	// Replaced in tests.
	release func(ctx context.Context, dev int64) error
}

// NewManager starts the idle reaper.
func NewManager(st *store.Store, hub *devices.Hub) *Manager {
	m := &Manager{St: st, Hub: hub, sess: map[int64]*Session{}, allowed: map[[2]int64]bool{}, stop: make(chan struct{})}
	m.release = func(ctx context.Context, dev int64) error {
		if m.Hub == nil || !m.Hub.Online(dev) {
			return errors.New("offline")
		}
		return m.Hub.Call(ctx, dev, "release", nil, nil)
	}
	go m.reaper()
	return m
}

func (m *Manager) reaper() {
	t := time.NewTicker(releaseTick)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
		}
		m.releaseIdle(time.Now())
		m.mu.Lock()
		ss := make([]*Session, 0, len(m.sess))
		for _, s := range m.sess {
			ss = append(ss, s)
		}
		m.mu.Unlock()
		for _, s := range ss {
			if s.mu.TryLock() {
				if l, ok := s.drv.(*local); ok && time.Since(s.lastUse) > idleClose {
					l.Close()
					s.resetDriver()
				}
				s.mu.Unlock()
			}
		}
	}
}

// CloseAll closes every server browser (at shutdown).
func (m *Manager) CloseAll() {
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sess {
		s.mu.Lock()
		if s.drv != nil {
			s.drv.Close()
		}
		s.resetDriver()
		s.mu.Unlock()
	}
}

func chatKey(chatID int64) string { return "chat_browser:" + strconv.FormatInt(chatID, 10) }

// Current is the browser a chat uses: its own choice, else the default.
func (m *Manager) Current(chatID int64) (Target, bool, error) {
	if v, _ := m.St.GetKV(chatKey(chatID)); v != "" {
		t, err := ParseTarget(v)
		return t, true, err
	}
	set, err := m.St.GetSettings()
	if err != nil {
		return Target{}, false, err
	}
	t, err := ParseTarget(set.Browser.Default)
	return t, false, err
}

// SetCurrent switches a chat's browser ("" goes back to the default).
func (m *Manager) SetCurrent(chatID int64, t *Target) error {
	if t == nil {
		return m.St.SetKV(chatKey(chatID), "")
	}
	if t.Device > 0 {
		if _, err := m.St.GetDevice(t.Device); err != nil {
			return fmt.Errorf("no paired device #%d", t.Device)
		}
	}
	return m.St.SetKV(chatKey(chatID), t.String())
}

// Describe names a target for people ("server", "Sahand's PC (online)").
func (m *Manager) Describe(t Target) (label string, online bool) {
	if t.Ask {
		return "not chosen (ask)", false
	}
	if t.Device == 0 {
		return "server", true
	}
	d, err := m.St.GetDevice(t.Device)
	if err != nil {
		return fmt.Sprintf("device #%d (removed)", t.Device), false
	}
	return d.Name, m.Hub.Online(d.ID)
}

// Session returns (creating) a chat's session.
func (m *Manager) Session(chatID int64) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sess[chatID]
	if s == nil {
		s = &Session{m: m, chat: chatID, refs: map[string]refInfo{}, nodeRef: map[string]string{}, docs: map[string]int64{}, prepared: map[string]bool{}}
		m.sess[chatID] = s
	}
	return s
}

// Forget closes and drops a chat's session (chat deleted).
func (m *Manager) Forget(chatID int64) {
	m.mu.Lock()
	s := m.sess[chatID]
	delete(m.sess, chatID)
	m.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		if s.drv != nil {
			s.drv.Close()
		}
		s.resetDriver()
		s.mu.Unlock()
	}
	_ = m.St.SetKV(chatKey(chatID), "")
}

// OnDeviceEvent reacts to what the extension reports.
func (m *Manager) OnDeviceEvent(dev int64, event string, data json.RawMessage) {
	switch event {
	case "control.stopped": // Stop in the popup, or the user closed Chrome's debugging bar
		m.mu.Lock()
		for k := range m.allowed {
			if k[0] == dev {
				delete(m.allowed, k)
			}
		}
		m.mu.Unlock()
		log.Printf("browser: the user stopped sark on device #%d", dev)
	case "tab.closed", "tab.blocked", "tab.released":
		var p struct {
			Tab string `json:"tab"`
		}
		if json.Unmarshal(data, &p) != nil {
			var q struct {
				Tab int64 `json:"tab"`
			}
			_ = json.Unmarshal(data, &q)
			p.Tab = strconv.FormatInt(q.Tab, 10)
		}
		m.mu.Lock()
		ss := make([]*Session, 0, len(m.sess))
		for _, s := range m.sess {
			ss = append(ss, s)
		}
		m.mu.Unlock()
		for _, s := range ss {
			s.tabGone(dev, p.Tab)
		}
	}
}

// ForgetDevice drops permissions and sessions bound to a revoked device.
func (m *Manager) ForgetDevice(dev int64) {
	m.mu.Lock()
	for k := range m.allowed {
		if k[0] == dev {
			delete(m.allowed, k)
		}
	}
	m.mu.Unlock()
}

// IsPasswordRef reports whether ref (from the chat's last snapshot) is a
// password field, for the approval check before browser_type.
func (m *Manager) IsPasswordRef(chatID int64, ref string) bool {
	m.mu.Lock()
	s := m.sess[chatID]
	m.mu.Unlock()
	if s == nil {
		return false
	}
	s.refMu.Lock()
	defer s.refMu.Unlock()
	return s.refs[strings.TrimSpace(ref)].Password
}

// Session is one chat's browser state.
type Session struct {
	m    *Manager
	chat int64
	mu   sync.Mutex // one browser action at a time

	target   Target
	drv      Driver
	tab      string
	prepared map[string]bool
	lastUse  time.Time
	pcDev    atomic.Int64 // PC device whose tabs this chat may hold attached (0 = none / released)

	refMu   sync.Mutex
	refs    map[string]refInfo
	nodeRef map[string]string // tab/backend -> ref
	docs    map[string]int64  // tab -> document backend id at the last snapshot
	nextRef int

	// last whole snapshot sent, per tab, for change-only action results
	lastSnap map[string]string
	lastTab  string
}

func (s *Session) resetDriver() {
	s.drv, s.tab = nil, ""
	s.prepared = map[string]bool{}
	s.refMu.Lock()
	s.refs, s.nodeRef, s.docs = map[string]refInfo{}, map[string]string{}, map[string]int64{}
	s.lastSnap, s.lastTab = nil, ""
	s.refMu.Unlock()
}

func (s *Session) tabGone(dev int64, tab string) {
	if !s.mu.TryLock() { // busy: the running action will see the error itself
		return
	}
	defer s.mu.Unlock()
	if s.target.Device == dev && s.tab == tab {
		s.tab = ""
	}
}

// Lock runs fn with the session locked and the browser ready.
func (s *Session) do(ctx context.Context, env Env, fn func(d Driver) (string, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastUse = time.Now()
	defer func() { s.lastUse = time.Now() }()
	d, err := s.ensure(ctx, env)
	if err != nil {
		return "", err
	}
	if d.Remote() && s.target.Device > 0 {
		s.pcDev.Store(s.target.Device) // attached on the PC: release it later
	}
	out, err := fn(d)
	if err != nil && d.Remote() && devices.IsCode(err, devices.ErrCodeNotFound) && s.tab != "" {
		s.clearTabRefs(s.tab)
		s.tab = ""
		return "", fmt.Errorf("%v (the tab sark was using is gone or was moved out of the sark tab group; the next browser action opens a new tab)", err)
	}
	if devices.IsCode(err, devices.ErrCodeStopped) {
		return "", fmt.Errorf("the user pressed Stop in the sark extension on their PC: %v. Do not continue on the PC unless they ask again", err)
	}
	return out, err
}

func (s *Session) prefs() store.BrowserPrefs {
	set, err := s.m.St.GetSettings()
	if err != nil {
		return store.DefaultBrowserPrefs()
	}
	return set.Browser
}

// ensure picks the chat's browser and makes sure it can be used.
func (s *Session) ensure(ctx context.Context, env Env) (Driver, error) {
	t, _, err := s.m.Current(s.chat)
	if err != nil {
		return nil, err
	}
	if t.Ask {
		return nil, errors.New("no browser is chosen for this chat yet: ask the user whether to use the server's browser or their PC's Chrome, then call browser_use")
	}
	if t != s.target && s.drv != nil {
		if l, ok := s.drv.(*local); ok {
			l.Close()
		}
		s.resetDriver()
	}
	s.target = t
	if t.Device == 0 {
		if l, ok := s.drv.(*local); ok {
			mode, merr := webtoolMode(ctx)
			if merr != nil {
				return nil, merr
			}
			if !l.Alive() || l.Mode != mode {
				l.Close()
				s.resetDriver()
			}
		}
		if s.drv == nil {
			l, err := launchLocal(ctx)
			if err != nil {
				return nil, err
			}
			s.drv = l
		}
		return s.drv, nil
	}
	dev, err := s.m.St.GetDevice(t.Device)
	if err != nil {
		return nil, fmt.Errorf("the chosen PC (device #%d) is no longer paired; pair it again in Settings > Browser or switch this chat to the server browser", t.Device)
	}
	r := &remote{hub: s.m.Hub, id: dev.ID, name: dev.Name}
	st := s.m.Hub.Status(dev.ID)
	if !st.Online {
		return nil, fmt.Errorf("your PC (%q) is not connected right now: Chrome is closed, the PC is off, or the extension lost its connection. Nothing was done on the server browser instead. Ask the user to open Chrome on that PC, or to switch this chat to the server browser", dev.Name)
	}
	var state struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(st.State, &state) == nil && state.Enabled != nil && !*state.Enabled {
		return nil, fmt.Errorf("sark is switched off on %q (the \"Allow sark on this PC\" switch in the extension). Ask the user to turn it on, or to use the server browser", dev.Name)
	}
	key := [2]int64{dev.ID, s.chat}
	s.m.mu.Lock()
	ok := s.m.allowed[key]
	s.m.mu.Unlock()
	if dev.AskFirst && !ok {
		if env.Notify != nil {
			env.Notify(fmt.Sprintf("Waiting for you to allow sark on %s (a notification from the sark extension in Chrome)…", dev.Name))
		}
		pctx, cancel := context.WithTimeout(ctx, permissionWait+10*time.Second)
		defer cancel()
		var ans struct {
			Allowed bool `json:"allowed"`
		}
		err := r.callT(pctx, 0, "the permission prompt", "control.request", map[string]any{"chat_id": s.chat, "chat_title": env.ChatTitle, "timeout_sec": int(permissionWait.Seconds())}, &ans)
		if err != nil {
			return nil, err
		}
		if !ans.Allowed {
			return nil, fmt.Errorf("the user did not allow sark to use Chrome on %q for this chat. Do not retry unless they ask", dev.Name)
		}
		s.m.mu.Lock()
		s.m.allowed[key] = true
		s.m.mu.Unlock()
	}
	if s.drv == nil {
		s.drv = r
	}
	return s.drv, nil
}

// curTab returns the tab to act on, opening one when there is none.
func (s *Session) curTab(ctx context.Context, d Driver) (string, error) {
	if s.tab != "" {
		return s.tab, nil
	}
	if !d.Remote() { // reuse the blank page Chromium starts with
		if tabs, err := d.Tabs(ctx); err == nil && len(tabs) > 0 {
			s.tab = tabs[0].ID
			return s.tab, nil
		}
	}
	t, err := d.NewTab(ctx, "")
	if err != nil {
		return "", err
	}
	s.tab = t.ID
	return s.tab, nil
}

func (s *Session) prepare(ctx context.Context, d Driver, tab string) {
	if s.prepared[tab] {
		return
	}
	for _, m := range []string{"Page.enable", "DOM.enable", "Accessibility.enable"} {
		_ = d.CDP(ctx, tab, m, nil, nil)
	}
	s.prepared[tab] = true
}

type pageInfo struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Ready string `json:"ready"`
}

func (s *Session) info(ctx context.Context, d Driver, tab string) pageInfo {
	var pi pageInfo
	_ = d.Call(ctx, tab, "pageInfo", "", nil, &pi)
	return pi
}

// readyGrace is how long a page may sit at "interactive" (DOM parsed,
// images/ads/trackers still loading) before sark treats it as ready. Heavy
// shop pages on a slow link may take minutes to reach "complete".
const readyGrace = 2 * time.Second

// waitReady waits for the page to finish loading (best effort). It never
// blocks longer than max.
func waitReady(ctx context.Context, d Driver, tab string, max time.Duration) {
	end := time.Now().Add(max)
	var interactiveSince time.Time
	for {
		left := time.Until(end)
		if left <= 0 || ctx.Err() != nil {
			return
		}
		var st string
		cctx, cancel := context.WithTimeout(ctx, min(3*time.Second, left))
		err := d.Call(cctx, tab, "readyState", "", nil, &st)
		cancel()
		if err == nil {
			switch st {
			case "complete":
				return
			case "interactive":
				if interactiveSince.IsZero() {
					interactiveSince = time.Now()
				} else if time.Since(interactiveSince) >= readyGrace {
					return
				}
			default:
				interactiveSince = time.Time{}
			}
		}
		pause := min(250*time.Millisecond, time.Until(end))
		if pause <= 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

func (s *Session) refFor(tab string) func(int64) string {
	return func(b int64) string {
		k := tab + "/" + strconv.FormatInt(b, 10)
		if r, ok := s.nodeRef[k]; ok {
			return r
		}
		s.nextRef++
		r := "e" + strconv.Itoa(s.nextRef)
		s.nodeRef[k] = r
		return r
	}
}

func (s *Session) clearTabRefs(tab string) {
	s.refMu.Lock()
	defer s.refMu.Unlock()
	for r, i := range s.refs {
		if i.Tab == tab {
			delete(s.refs, r)
		}
	}
	for k := range s.nodeRef {
		if strings.HasPrefix(k, tab+"/") {
			delete(s.nodeRef, k)
		}
	}
}

// cdpSnapshot builds the compact tree with plain DevTools calls: the
// server's Chromium, and the user's Chrome with an extension older than
// 0.3.3 (one round trip per call, and the whole raw tree over the link).
func cdpSnapshot(ctx context.Context, d Driver, tab string) (*compactTree, error) {
	var tree struct {
		Nodes []axNode `json:"nodes"`
	}
	if err := d.CDP(ctx, tab, "Accessibility.getFullAXTree", nil, &tree); err != nil {
		return nil, err
	}
	var pw []int64
	var doc struct {
		Root struct {
			NodeID  int64 `json:"nodeId"`
			Backend int64 `json:"backendNodeId"`
		} `json:"root"`
	}
	if d.CDP(ctx, tab, "DOM.getDocument", map[string]any{"depth": 0}, &doc) != nil {
		doc.Root.Backend = 0
	} else {
		var q struct {
			NodeIDs []int64 `json:"nodeIds"`
		}
		if d.CDP(ctx, tab, "DOM.querySelectorAll", map[string]any{"nodeId": doc.Root.NodeID, "selector": "input[type=password]"}, &q) == nil {
			for i, id := range q.NodeIDs {
				if i >= compactMaxPw {
					break
				}
				var dn struct {
					Node struct {
						Backend int64 `json:"backendNodeId"`
					} `json:"node"`
				}
				if d.CDP(ctx, tab, "DOM.describeNode", map[string]any{"nodeId": id}, &dn) == nil {
					pw = append(pw, dn.Node.Backend)
				}
			}
		}
	}
	return compactAX(tree.Nodes, pw, doc.Root.Backend), nil
}

// snapshot renders the current tab.
func (s *Session) snapshot(ctx context.Context, d Driver, max int) (string, error) {
	out, _, _, err := s.snapshotN(ctx, d, max)
	if err != nil {
		return "", err
	}
	return out[0], nil
}

// snapshotN reads the current tab once and renders it at each size.
func (s *Session) snapshotN(ctx context.Context, d Driver, maxes ...int) ([]string, pageInfo, string, error) {
	fail := func(err error) ([]string, pageInfo, string, error) { return nil, pageInfo{}, "", err }
	tab, err := s.curTab(ctx, d)
	if err != nil {
		return fail(err)
	}
	s.prepare(ctx, d, tab)
	var tree *compactTree
	var pi pageInfo
	note := ""
	if r, ok := d.(*remote); ok {
		old := r.noSnap.Load()
		tree, pi, err = r.Snapshot(ctx, tab)
		if errors.Is(err, errNoSnapshot) {
			tree, err = nil, nil
			if !old { // say it once per session
				note = "\nNote: " + r.updateHint()
			}
		} else if err != nil {
			return fail(err)
		}
	}
	if tree == nil {
		pi = s.info(ctx, d, tab)
		if d.Remote() && pi.URL != "" {
			if err := CheckURL(pi.URL, true, s.prefs().Deny); err != nil {
				return fail(fmt.Errorf("the current tab is %s: %v", pi.URL, err))
			}
		}
		if tree, err = cdpSnapshot(ctx, d, tab); err != nil {
			return fail(err)
		}
	}
	if d.Remote() && pi.URL != "" {
		if err := CheckURL(pi.URL, true, s.prefs().Deny); err != nil {
			return fail(fmt.Errorf("the current tab is %s: %v", pi.URL, err))
		}
	}
	if tree.Doc != 0 {
		// A new document (navigation) invalidates every ref of this tab, even
		// when Chrome reuses backend node ids across documents.
		s.refMu.Lock()
		old, seen := s.docs[tab]
		s.refMu.Unlock()
		if seen && old != tree.Doc {
			s.clearTabRefs(tab)
		}
		s.refMu.Lock()
		s.docs[tab] = tree.Doc
		s.refMu.Unlock()
	}
	var outs []string
	for _, max := range maxes {
		s.refMu.Lock()
		text, cut := renderAX(tree.toAX(), snapshotOpts{MaxChars: max, doc: tree.Doc, Passwords: tree.passwordSet(), tab: tab, refFor: s.refFor(tab),
			onRef: func(ref string, i refInfo) { s.refs[ref] = i }})
		s.refMu.Unlock()
		var b strings.Builder
		fmt.Fprintf(&b, "Page URL: %s\nPage title: %s\n", pi.URL, pi.Title)
		b.WriteString("Page snapshot (use the [ref=…] values with browser_click / browser_type / browser_select / browser_hover):\n")
		b.WriteString(text)
		if cut || tree.Cut {
			fmt.Fprintf(&b, "\n… (snapshot cut here at %d chars, Settings > Browser; the page is long. Act on what you see, or scroll with browser_press PageDown and snapshot again)", max)
		}
		if pi.Ready != "" && pi.Ready != "complete" {
			b.WriteString("\n(the page is still loading; if content you expect is missing, call browser_wait with time_sec 3–5 and look again)")
		}
		b.WriteString(note)
		outs = append(outs, b.String())
	}
	return outs, pi, tab, nil
}

func (s *Session) header(d Driver) string {
	return "Browser: " + d.Label() + "\n"
}

// lookup finds a ref from the last snapshot of the current tab.
func (s *Session) lookup(ref string) (refInfo, error) {
	ref = strings.TrimSpace(ref)
	s.refMu.Lock()
	i, ok := s.refs[ref]
	s.refMu.Unlock()
	if !ok {
		return i, fmt.Errorf("unknown ref %q: take a browser_snapshot first and use a ref from it", ref)
	}
	if i.Tab != s.tab {
		return i, fmt.Errorf("ref %s belongs to another tab; switch with browser_tabs select or take a new snapshot", ref)
	}
	return i, nil
}

func stale(err error, ref string) error {
	if err == nil {
		return nil
	}
	m := err.Error()
	if strings.Contains(m, "No node") || strings.Contains(m, "Could not find node") || strings.Contains(m, "not found") && strings.Contains(m, "node") {
		return fmt.Errorf("element %s is gone (the page changed); take a new browser_snapshot", ref)
	}
	return err
}

// sameDoc fails when the tab now shows a different document than the one
// the ref was taken in (the page navigated since the snapshot).
func sameDoc(ctx context.Context, d Driver, tab string, i refInfo, ref string) error {
	if i.Doc == 0 {
		return nil
	}
	var doc struct {
		Root struct {
			Backend int64 `json:"backendNodeId"`
		} `json:"root"`
	}
	if err := d.CDP(ctx, tab, "DOM.getDocument", map[string]any{"depth": 0}, &doc); err != nil {
		return err
	}
	if doc.Root.Backend != i.Doc {
		return fmt.Errorf("element %s is gone (the page changed); take a new browser_snapshot", ref)
	}
	return nil
}

// point scrolls an element into view and returns its center.
func point(ctx context.Context, d Driver, tab string, i refInfo, ref string) (float64, float64, error) {
	if err := sameDoc(ctx, d, tab, i, ref); err != nil {
		return 0, 0, err
	}
	_ = d.CDP(ctx, tab, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": i.Backend}, nil)
	var q struct {
		Quads [][]float64 `json:"quads"`
	}
	if err := d.CDP(ctx, tab, "DOM.getContentQuads", map[string]any{"backendNodeId": i.Backend}, &q); err != nil {
		return 0, 0, stale(err, ref)
	}
	for _, qd := range q.Quads {
		if len(qd) == 8 {
			x := (qd[0] + qd[2] + qd[4] + qd[6]) / 4
			y := (qd[1] + qd[3] + qd[5] + qd[7]) / 4
			return x, y, nil
		}
	}
	return 0, 0, fmt.Errorf("element %s is not visible on the page", ref)
}

func (s *Session) after(ctx context.Context, d Driver, did string) (string, error) {
	return s.afterWait(ctx, d, did, 10*time.Second)
}

// afterWait is after with its own load wait (Navigate already waited).
func (s *Session) afterWait(ctx context.Context, d Driver, did string, wait time.Duration) (string, error) {
	time.Sleep(400 * time.Millisecond)
	waitReady(ctx, d, s.tab, wait)
	p := s.prefs()
	am, fm := SnapLimits(p)
	outs, _, tab, err := s.snapshotN(ctx, d, fm, am)
	if err != nil {
		return s.header(d) + did + "\n(could not read the page afterwards: " + err.Error() + ")", nil
	}
	full, action := outs[0], outs[1]
	prev, had := s.lastSnap[tab]
	had = had && s.lastTab == tab
	s.remember(tab, full)
	if had {
		if diff, ok := ChangeOnly(prev, full, p.DiffMaxPct, am); ok {
			return s.header(d) + did + "\n\n" + diff, nil
		}
	}
	return s.header(d) + did + "\n\n" + action, nil
}

func (s *Session) remember(tab, full string) {
	if s.lastSnap == nil {
		s.lastSnap = map[string]string{}
	}
	s.lastSnap[tab], s.lastTab = full, tab
}

// SnapLimits returns the action and full snapshot sizes in characters.
func SnapLimits(p store.BrowserPrefs) (action, full int) {
	action, full = actionSnapMax, fullSnapMax
	if p.ActionSnapMax > 0 {
		action = max(p.ActionSnapMax, 1000)
	}
	if p.FullSnapMax > 0 {
		full = max(p.FullSnapMax, 1000)
	}
	return action, max(full, action)
}

// ChangeOnly turns a new snapshot into the list of lines that changed since
// prev (same page URL), with a header the agent's context trimming knows.
// It returns false when the URL changed, the change is larger than pct % of
// the page, or the list would not fit in limit characters.
func ChangeOnly(prev, cur string, pct, limit int) (string, bool) {
	if pct < 0 {
		return "", false
	}
	if pct == 0 {
		pct = diffMaxPct
	}
	pu, pt, pb := splitSnap(prev)
	cu, ct, cb := splitSnap(cur)
	if pu != cu || pu == "" {
		return "", false
	}
	diff, changed, ok := textdiff.Lines(pb, cb, 1)
	if !ok {
		return "", false
	}
	n := strings.Count(cb, "\n") + 1
	if changed*100 > pct*n {
		return "", false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Page URL: %s\n", cu)
	if ct != pt {
		fmt.Fprintf(&b, "Page title: %s\n", ct)
	}
	if changed == 0 {
		b.WriteString("Page changes since the previous snapshot of this tab: none (the page looks the same; its [ref=…] values are still valid).")
		return b.String(), true
	}
	fmt.Fprintf(&b, "Page changes since the previous snapshot of this tab (%d of %d lines; \"+ \" added, \"- \" removed, other lines unchanged; every [ref=…] you saw is still valid; call browser_snapshot for the whole page):\n", changed, n)
	b.WriteString(diff)
	fmt.Fprintf(&b, "(changes only: %d chars instead of the whole page's %d)", b.Len(), len(cur))
	if b.Len() > limit {
		return "", false
	}
	return b.String(), true
}

// splitSnap splits a rendered snapshot into URL, title and the lines after
// the "Page snapshot" header.
func splitSnap(s string) (url, title, body string) {
	for {
		line, rest, ok := strings.Cut(s, "\n")
		switch {
		case strings.HasPrefix(line, "Page URL: "):
			url = strings.TrimPrefix(line, "Page URL: ")
		case strings.HasPrefix(line, "Page title: "):
			title = strings.TrimPrefix(line, "Page title: ")
		case strings.HasPrefix(line, "Page snapshot ("):
			return url, title, rest
		}
		if !ok {
			return url, title, ""
		}
		s = rest
	}
}

// ---------- tool actions ----------

// Snapshot returns the accessibility snapshot of the current tab.
func (s *Session) Snapshot(ctx context.Context, env Env) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		_, fm := SnapLimits(s.prefs())
		outs, _, tab, err := s.snapshotN(ctx, d, fm)
		if err != nil {
			return "", err
		}
		s.remember(tab, outs[0])
		return s.header(d) + outs[0], nil
	})
}

// Navigate opens a URL in the current tab, or goes back / forward / reloads.
func (s *Session) Navigate(ctx context.Context, env Env, target string) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		tab, err := s.curTab(ctx, d)
		if err != nil {
			return "", err
		}
		s.prepare(ctx, d, tab)
		did := ""
		switch target = strings.TrimSpace(target); target {
		case "back", "forward":
			var h struct {
				Current int `json:"currentIndex"`
				Entries []struct {
					ID  int    `json:"id"`
					URL string `json:"url"`
				} `json:"entries"`
			}
			if err := d.CDP(ctx, tab, "Page.getNavigationHistory", nil, &h); err != nil {
				return "", err
			}
			i := h.Current - 1
			if target == "forward" {
				i = h.Current + 1
			}
			if i < 0 || i >= len(h.Entries) {
				return "", fmt.Errorf("there is no page to go %s to", target)
			}
			if d.Remote() {
				if err := CheckURL(h.Entries[i].URL, true, s.prefs().Deny); err != nil {
					return "", err
				}
			}
			if err := d.CDP(ctx, tab, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[i].ID}, nil); err != nil {
				return "", err
			}
			did = "Went " + target + "."
		case "reload":
			if err := d.CDP(ctx, tab, "Page.reload", nil, nil); err != nil {
				return "", err
			}
			did = "Reloaded."
		default:
			if !strings.Contains(target, "://") && target != "about:blank" {
				target = "https://" + target
			}
			if err := CheckURL(target, d.Remote(), s.prefs().Deny); err != nil {
				return "", err
			}
			var r struct {
				ErrorText string `json:"errorText"`
			}
			if err := d.CDP(ctx, tab, "Page.navigate", map[string]any{"url": target}, &r); err != nil {
				return "", err
			}
			if r.ErrorText != "" {
				return "", fmt.Errorf("could not open %s: %s", target, r.ErrorText)
			}
			did = "Opened " + target + "."
		}
		s.clearTabRefs(tab)
		time.Sleep(300 * time.Millisecond)
		waitReady(ctx, d, tab, 20*time.Second)
		return s.afterWait(ctx, d, did, 3*time.Second)
	})
}

// ClickOpts are browser_click options.
type ClickOpts struct {
	Double bool
	Button string // left | right | middle
}

// Click clicks an element by ref.
func (s *Session) Click(ctx context.Context, env Env, ref string, o ClickOpts) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		i, err := s.lookup(ref)
		if err != nil {
			return "", err
		}
		x, y, err := point(ctx, d, s.tab, i, ref)
		if err != nil {
			return "", err
		}
		btn := o.Button
		if btn != "right" && btn != "middle" {
			btn = "left"
		}
		count := 1
		if o.Double {
			count = 2
		}
		_ = d.CDP(ctx, s.tab, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x, "y": y}, nil)
		for c := 1; c <= count; c++ {
			for _, t := range []string{"mousePressed", "mouseReleased"} {
				if err := d.CDP(ctx, s.tab, "Input.dispatchMouseEvent", map[string]any{"type": t, "x": x, "y": y, "button": btn, "clickCount": c}, nil); err != nil {
					return "", err
				}
			}
		}
		what := "Clicked"
		if o.Double {
			what = "Double-clicked"
		}
		return s.after(ctx, d, fmt.Sprintf("%s %s %q [%s].", what, i.Role, clipRunes(i.Name, 80), ref))
	})
}

// Hover moves the mouse over an element.
func (s *Session) Hover(ctx context.Context, env Env, ref string) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		i, err := s.lookup(ref)
		if err != nil {
			return "", err
		}
		x, y, err := point(ctx, d, s.tab, i, ref)
		if err != nil {
			return "", err
		}
		if err := d.CDP(ctx, s.tab, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x, "y": y}, nil); err != nil {
			return "", err
		}
		return s.after(ctx, d, fmt.Sprintf("Hovered over %s %q [%s].", i.Role, clipRunes(i.Name, 80), ref))
	})
}

func resolve(ctx context.Context, d Driver, tab string, i refInfo, ref string) (string, func(), error) {
	if err := sameDoc(ctx, d, tab, i, ref); err != nil {
		return "", func() {}, err
	}
	var r struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := d.CDP(ctx, tab, "DOM.resolveNode", map[string]any{"backendNodeId": i.Backend}, &r); err != nil {
		return "", func() {}, stale(err, ref)
	}
	id := r.Object.ObjectID
	return id, func() {
		_ = d.CDP(context.WithoutCancel(ctx), tab, "Runtime.releaseObject", map[string]any{"objectId": id}, nil)
	}, nil
}

// Type replaces an input's text (and presses Enter when submit is set).
func (s *Session) Type(ctx context.Context, env Env, ref, text string, submit bool) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		i, err := s.lookup(ref)
		if err != nil {
			return "", err
		}
		if _, _, err := point(ctx, d, s.tab, i, ref); err != nil {
			return "", err
		}
		if err := d.CDP(ctx, s.tab, "DOM.focus", map[string]any{"backendNodeId": i.Backend}, nil); err != nil {
			return "", stale(err, ref)
		}
		obj, release, err := resolve(ctx, d, s.tab, i, ref)
		if err != nil {
			return "", err
		}
		defer release()
		_ = d.Call(ctx, s.tab, "selectAll", obj, nil, nil)
		if text == "" {
			_ = pressKey(ctx, d, s.tab, "Delete")
		} else if err := d.CDP(ctx, s.tab, "Input.insertText", map[string]any{"text": text}, nil); err != nil {
			return "", err
		}
		var ok bool
		_ = d.Call(ctx, s.tab, "setValue", obj, []any{text}, &ok) // when key events did not reach the field
		shown := fmt.Sprintf("%q", clipRunes(text, 60))
		if i.Password {
			shown = "the password"
		}
		did := fmt.Sprintf("Typed %s into %s %q [%s].", shown, i.Role, clipRunes(i.Name, 80), ref)
		if submit {
			if err := pressKey(ctx, d, s.tab, "Enter"); err != nil {
				return "", err
			}
			did += " Pressed Enter."
		}
		return s.after(ctx, d, did)
	})
}

// Select picks options in a <select> by value or visible label.
func (s *Session) Select(ctx context.Context, env Env, ref string, values []string) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		i, err := s.lookup(ref)
		if err != nil {
			return "", err
		}
		obj, release, err := resolve(ctx, d, s.tab, i, ref)
		if err != nil {
			return "", err
		}
		defer release()
		args := make([]any, 0, len(values))
		for _, v := range values {
			args = append(args, v)
		}
		var r struct {
			Selected []string `json:"selected"`
			Error    string   `json:"error"`
		}
		if err := d.Call(ctx, s.tab, "selectOptions", obj, []any{args}, &r); err != nil {
			return "", err
		}
		if r.Error != "" {
			return "", errors.New(r.Error)
		}
		return s.after(ctx, d, fmt.Sprintf("Selected %q in %s %q [%s].", strings.Join(r.Selected, ", "), i.Role, clipRunes(i.Name, 80), ref))
	})
}

// Press presses a key in the focused element.
func (s *Session) Press(ctx context.Context, env Env, key string) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		tab, err := s.curTab(ctx, d)
		if err != nil {
			return "", err
		}
		if err := pressKey(ctx, d, tab, key); err != nil {
			return "", err
		}
		return s.after(ctx, d, "Pressed "+key+".")
	})
}

// Wait waits for a time, for text to appear, or for text to go away.
func (s *Session) Wait(ctx context.Context, env Env, sec float64, text, gone string) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		tab, err := s.curTab(ctx, d)
		if err != nil {
			return "", err
		}
		if text == "" && gone == "" {
			sec = min(max(sec, 0.1), 30)
			select {
			case <-time.After(time.Duration(sec * float64(time.Second))):
			case <-ctx.Done():
				return "", ctx.Err()
			}
			return s.after(ctx, d, fmt.Sprintf("Waited %.1f s.", sec))
		}
		if sec <= 0 {
			sec = 15
		}
		end := time.Now().Add(time.Duration(min(sec, 60) * float64(time.Second)))
		want, t := text != "", text
		if !want {
			t = gone
		}
		for {
			var has bool
			_ = d.Call(ctx, tab, "hasText", "", []any{t}, &has)
			if has == want {
				if want {
					return s.after(ctx, d, fmt.Sprintf("%q appeared.", t))
				}
				return s.after(ctx, d, fmt.Sprintf("%q is gone.", t))
			}
			if time.Now().After(end) || ctx.Err() != nil {
				if want {
					return "", fmt.Errorf("%q did not appear within %.0f s", t, sec)
				}
				return "", fmt.Errorf("%q was still there after %.0f s", t, sec)
			}
			time.Sleep(300 * time.Millisecond)
		}
	})
}

// Tabs lists, opens, closes or switches tabs.
func (s *Session) Tabs(ctx context.Context, env Env, action, id, url string) (string, error) {
	return s.do(ctx, env, func(d Driver) (string, error) {
		switch action {
		case "new":
			if url != "" && !strings.Contains(url, "://") {
				url = "https://" + url
			}
			if err := CheckURL(url, d.Remote(), s.prefs().Deny); err != nil {
				return "", err
			}
			t, err := d.NewTab(ctx, "")
			if err != nil {
				return "", err
			}
			s.tab = t.ID
			if url != "" {
				s.prepare(ctx, d, t.ID)
				var r struct {
					ErrorText string `json:"errorText"`
				}
				if err := d.CDP(ctx, t.ID, "Page.navigate", map[string]any{"url": url}, &r); err != nil {
					return "", err
				}
				if r.ErrorText != "" {
					return "", fmt.Errorf("could not open %s: %s", url, r.ErrorText)
				}
				waitReady(ctx, d, t.ID, 20*time.Second)
			}
			return s.after(ctx, d, "Opened a new tab ("+t.ID+") and switched to it.")
		case "close":
			if id == "" {
				id = s.tab
			}
			if id == "" {
				return "", errors.New("no tab to close")
			}
			if err := d.CloseTab(ctx, id); err != nil {
				return "", err
			}
			s.clearTabRefs(id)
			if s.tab == id {
				s.tab = ""
			}
		case "select":
			if id == "" {
				return "", errors.New("give the id of the tab to switch to (from browser_tabs list)")
			}
			if err := d.SelectTab(ctx, id); err != nil {
				return "", err
			}
			s.tab = id
			return s.after(ctx, d, "Switched to tab "+id+".")
		case "", "list":
		default:
			return "", fmt.Errorf("action must be list, new, close or select")
		}
		tabs, err := d.Tabs(ctx)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString(s.header(d))
		if len(tabs) == 0 {
			b.WriteString("No tabs open (browser_navigate opens one).")
		}
		for _, t := range tabs {
			cur := "  "
			if t.ID == s.tab {
				cur = "* "
			}
			fmt.Fprintf(&b, "%s[%s] %s — %s\n", cur, t.ID, clipRunes(oneLine(t.Title), 80), t.URL)
		}
		if len(tabs) > 0 {
			b.WriteString("(* = the tab your actions go to)")
		}
		return b.String(), nil
	})
}

// Screenshot captures the current tab as JPEG.
func (s *Session) Screenshot(ctx context.Context, env Env) ([]byte, string, error) {
	var jpg []byte
	out, err := s.do(ctx, env, func(d Driver) (string, error) {
		if s.prefs().Screenshots == "off" {
			return "", errors.New("screenshots are turned off in Settings > Browser; use browser_snapshot instead")
		}
		tab, err := s.curTab(ctx, d)
		if err != nil {
			return "", err
		}
		pi := s.info(ctx, d, tab)
		if d.Remote() {
			_ = d.CDP(ctx, tab, "Page.bringToFront", nil, nil)
		}
		var r struct {
			Data string `json:"data"`
		}
		if err := d.CDP(ctx, tab, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 72}, &r); err != nil {
			return "", err
		}
		jpg, err = base64.StdEncoding.DecodeString(r.Data)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Screenshot of %s (%s, %d KB) from %s attached.", pi.URL, clipRunes(pi.Title, 80), len(jpg)/1024, d.Label()), nil
	})
	return jpg, out, err
}

// Label names the chat's current browser (for the tool result of browser_use).
func (s *Session) Label() string {
	t, _, err := s.m.Current(s.chat)
	if err != nil {
		return err.Error()
	}
	name, online := s.m.Describe(t)
	if t.Device == 0 {
		return "the server's headless Chromium"
	}
	state := "offline"
	if online {
		state = "online"
	}
	return fmt.Sprintf("your PC's Chrome %q (%s)", name, state)
}

// releaseTick is how often idle PC tabs are looked for.
var releaseTick = 20 * time.Second

// releaseIdle detaches sark from a PC's tabs (Chrome then hides its
// "started debugging this browser" bar) once every chat that used that PC
// has no task running and made no browser call for the Settings > Browser
// "release after" time. The next browser call attaches again by itself.
func (m *Manager) releaseIdle(now time.Time) {
	set, err := m.St.GetSettings()
	if err != nil {
		return
	}
	after := set.Browser.ReleaseAfter()
	if after <= 0 {
		return
	}
	m.mu.Lock()
	ss := make([]*Session, 0, len(m.sess))
	for _, s := range m.sess {
		ss = append(ss, s)
	}
	m.mu.Unlock()
	held := map[int64][]*Session{} // device -> idle sessions, locked
	blocked := map[int64]bool{}
	for _, s := range ss {
		dev := s.pcDev.Load()
		if dev == 0 {
			continue
		}
		if blocked[dev] || (m.Busy != nil && m.Busy(s.chat)) || !s.mu.TryLock() {
			blocked[dev] = true
			continue
		}
		if now.Sub(s.lastUse) < after || s.pcDev.Load() != dev {
			s.mu.Unlock()
			blocked[dev] = true
			continue
		}
		held[dev] = append(held[dev], s) // stays locked: no browser call starts during the release
	}
	for dev, list := range held {
		if !blocked[dev] {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := m.release(ctx, dev)
			cancel()
			if err == nil {
				log.Printf("browser: released the tabs on device #%d (idle %s after the task)", dev, after)
				for _, s := range list {
					s.pcDev.Store(0)
					s.prepared = map[string]bool{} // DevTools domains are enabled again after re-attaching
				}
			}
		}
		for _, s := range list {
			s.mu.Unlock()
		}
	}
}
