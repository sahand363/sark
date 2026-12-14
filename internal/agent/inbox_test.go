package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/store"
)

// mockModel is an OpenAI-compatible streaming endpoint driven by a script:
// each agent request (one that carries tools) gets the next reply.
type mockModel struct {
	mu      sync.Mutex
	reqs    []string // raw bodies of agent requests
	replies []func(w http.ResponseWriter, body string)
}

func (m *mockModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	w.Header().Set("Content-Type", "text/event-stream")
	if !strings.Contains(body, `"tools"`) { // memory review etc.
		sseText(w, "ok")
		return
	}
	m.mu.Lock()
	n := len(m.reqs)
	m.reqs = append(m.reqs, body)
	var f func(http.ResponseWriter, string)
	if n < len(m.replies) {
		f = m.replies[n]
	}
	m.mu.Unlock()
	if f == nil {
		sseText(w, "done")
		return
	}
	f(w, body)
}

func (m *mockModel) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.reqs...)
}

func sseText(w http.ResponseWriter, text string) {
	t, _ := json.Marshal(text)
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", t)
}

func sseShell(w http.ResponseWriter, id, command string) {
	args, _ := json.Marshal(map[string]any{"command": command})
	a, _ := json.Marshal(string(args))
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":\"shell\",\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", id, a)
}

func testAgent(t *testing.T, mock *mockModel) (*Agent, int64) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SARK_DATA_DIR", filepath.Join(dir, "data"))
	t.Setenv("SARK_ALLOW_UNSANDBOXED", "1") // the test host may lack bubblewrap
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	keyPath := filepath.Join(dir, "secret.key")
	if err := secret.GenerateKeyFile(keyPath); err != nil {
		t.Fatal(err)
	}
	box, err := secret.Load(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := box.Encrypt("test-key")
	p := &store.Provider{Name: "mock", Kind: "openai", BaseURL: srv.URL, APIKeyEnc: enc, DefaultModel: "mock-model"}
	if err := st.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	set, _ := st.GetSettings()
	ws := filepath.Join(dir, "ws")
	set.ApprovalMode, set.AllowedDirs, set.MemoryEnabled, set.MemoryAuto = "autonomous", []string{ws}, false, "off"
	set.MaxSteps, set.ShellTimeoutSec, set.DefaultProviderID = 20, 60, p.ID
	if err := st.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	c := store.Chat{Title: "t", ProviderID: p.ID, Model: "mock-model"}
	if err := st.CreateChat(&c); err != nil {
		t.Fatal(err)
	}
	return New(st, box), c.ID
}

// waitEvent waits for an event of the given type on the chat's current run.
func waitEvent(t *testing.T, a *Agent, chatID int64, typ string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if r := a.Get(chatID); r != nil {
			replay, ch := r.Subscribe()
			for _, e := range replay {
				if e.Type == typ {
					if ch != nil {
						r.Unsubscribe(ch)
					}
					return
				}
			}
			if ch != nil {
				timeout := time.After(time.Until(deadline))
			loop:
				for {
					select {
					case e, ok := <-ch:
						if !ok {
							break loop
						}
						if e.Type == typ {
							r.Unsubscribe(ch)
							return
						}
					case <-timeout:
						r.Unsubscribe(ch)
						break loop
					}
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("event %q not seen", typ)
}

func waitIdle(t *testing.T, a *Agent, chatID int64) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if r := a.Get(chatID); r != nil && r.Finished() {
			if c, _ := a.st.GetChat(chatID); c.State != "running" {
				time.Sleep(50 * time.Millisecond)
				if r2 := a.Get(chatID); r2 == r { // no follow-up run started
					return
				}
				continue
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("run did not finish")
}

func TestInboxDeliveredBeforeNextModelCall(t *testing.T) {
	mock := &mockModel{}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { sseShell(w, "c1", "sleep 1; echo step-one") },
		func(w http.ResponseWriter, _ string) { sseText(w, "all done") },
	}
	a, chat := testAgent(t, mock)
	if q, err := a.Send(chat, "do the thing"); err != nil || q {
		t.Fatalf("first send: queued=%v err=%v", q, err)
	}
	waitEvent(t, a, chat, "tool_start")
	q, err := a.Send(chat, "also use tabs please")
	if err != nil || !q {
		t.Fatalf("mid-run send should queue: queued=%v err=%v", q, err)
	}
	if _, err := a.Send(chat, ""); err != ErrBusy {
		t.Fatalf("resume while running should be ErrBusy, got %v", err)
	}
	waitIdle(t, a, chat)

	reqs := mock.requests()
	if len(reqs) != 2 {
		t.Fatalf("want 2 model calls, got %d", len(reqs))
	}
	if strings.Contains(reqs[0], "also use tabs") {
		t.Fatal("queued message reached the model too early")
	}
	second := reqs[1]
	ti, mi := strings.Index(second, "step-one"), strings.Index(second, "also use tabs please")
	if ti < 0 || mi < 0 || mi < ti {
		t.Fatalf("second request must have the tool result, then the new message: %s", second)
	}
	if !strings.Contains(second, "[New message from user while you were working]") {
		t.Fatal("mid-run prefix missing")
	}
	if !strings.Contains(second, "Messages arriving") && !strings.Contains(second, "while you work") {
		t.Fatal("system prompt rule about mid-run messages missing")
	}
	msgs, _ := a.st.Messages(chat, 0)
	var roles []string
	for _, m := range msgs {
		r := m.Msg.Role
		if m.Msg.MidRun {
			r += "(mid-run)"
		}
		roles = append(roles, r)
	}
	if got := strings.Join(roles, ","); got != "user,assistant,tool,user(mid-run),assistant" {
		t.Fatalf("stored order = %s", got)
	}
	if v, _ := a.st.GetKV(inboxKey(chat)); v != "" {
		t.Fatalf("inbox not cleared: %s", v)
	}
}

func TestInterruptCancelsOnlyTheTool(t *testing.T) {
	mock := &mockModel{}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { sseShell(w, "c1", "sleep 30") },
		func(w http.ResponseWriter, _ string) { sseText(w, "ok, switching") },
	}
	a, chat := testAgent(t, mock)
	if _, err := a.Send(chat, "long job"); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, a, chat, "tool_start")
	start := time.Now()
	if q, _ := a.Send(chat, "stop, do something else"); !q {
		t.Fatal("message should queue")
	}
	if !a.Interrupt(chat) {
		t.Fatal("interrupt should find the running tool")
	}
	waitIdle(t, a, chat)
	if time.Since(start) > 10*time.Second {
		t.Fatal("interrupt did not cut the command short")
	}
	reqs := mock.requests()
	if len(reqs) != 2 {
		t.Fatalf("want 2 model calls (run continued), got %d", len(reqs))
	}
	if !strings.Contains(reqs[1], "Interrupted by the user") || !strings.Contains(reqs[1], "stop, do something else") {
		t.Fatalf("second request lacks the interrupt result or the new message: %s", reqs[1])
	}
	if c, _ := a.st.GetChat(chat); c.State != "idle" {
		t.Fatalf("state = %s, want idle (interrupt must not stop the run)", c.State)
	}
	if a.Interrupt(chat) {
		t.Fatal("nothing should be interruptible after the run")
	}
}

func TestLateMessageStartsNewRun(t *testing.T) {
	release := make(chan struct{})
	mock := &mockModel{}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { <-release; sseText(w, "first answer") },
		func(w http.ResponseWriter, _ string) { sseText(w, "second answer") },
	}
	a, chat := testAgent(t, mock)
	if _, err := a.Send(chat, "question one"); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, a, chat, "step")
	if q, _ := a.Send(chat, "question two"); !q {
		t.Fatal("should queue while the model streams")
	}
	close(release) // the model answers without tools: the run ends with an unread message
	deadline := time.Now().Add(10 * time.Second)
	for len(mock.requests()) < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	waitIdle(t, a, chat)
	reqs := mock.requests()
	if len(reqs) != 2 || !strings.Contains(reqs[1], "question two") {
		t.Fatalf("late message did not start a new run: %d requests", len(reqs))
	}
}

func TestStoppedRunKeepsQueuedMessage(t *testing.T) {
	mock := &mockModel{}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { sseShell(w, "c1", "sleep 30") },
	}
	a, chat := testAgent(t, mock)
	if _, err := a.Send(chat, "long job"); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, a, chat, "tool_start")
	a.Send(chat, "keep me")
	a.Stop(chat)
	waitIdle(t, a, chat)
	msgs, _ := a.st.Messages(chat, 0)
	found := false
	for _, m := range msgs {
		if m.Msg.Role == "user" && m.Msg.MidRun && m.Msg.Content == "keep me" {
			found = true
		}
	}
	if !found {
		t.Fatal("queued message lost after Stop")
	}
	if len(mock.requests()) != 1 {
		t.Fatal("Stop must not start another run")
	}
}
