package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

// fakeLMStudio is an OpenAI-compatible server like LM Studio's.
type fakeLMStudio struct {
	*httptest.Server
	cancelled atomic.Int32 // streams whose client went away
	auth      atomic.Value // last Authorization header seen
}

func newFakeLMStudio(t *testing.T, bigModels int) *fakeLMStudio {
	f := &fakeLMStudio{}
	f.auth.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		f.auth.Store(r.Header.Get("Authorization"))
		var ms []string
		ms = append(ms, `{"id":"qwen/qwen3-8b","object":"model"}`, `{"id":"qwen2.5-coder-7b-instruct","object":"model"}`)
		for i := 0; i < bigModels; i++ { // a large answer (several MB) to check chunking
			ms = append(ms, fmt.Sprintf(`{"id":"filler-%05d","object":"model","description":"%s"}`, i, strings.Repeat("z", 1000)))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"object":"list","data":[%s]}`, strings.Join(ms, ","))
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		last := ""
		if len(req.Messages) > 0 {
			last = req.Messages[len(req.Messages)-1].Content
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		words := []string{"Hello", " from", " the", " PC"}
		delay := 30 * time.Millisecond
		if last == "slow" {
			words = make([]string, 200)
			for i := range words {
				words[i] = " w"
			}
			delay = 50 * time.Millisecond
		}
		for i, wd := range words {
			select {
			case <-r.Context().Done():
				f.cancelled.Add(1)
				return
			case <-time.After(delay):
			}
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", wd)
			if i == len(words)-1 {
				fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":4}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			}
			fl.Flush()
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

type rig struct {
	hub    *devices.Hub
	st     *store.Store
	relay  *httptest.Server
	client *Client
	cancel context.CancelFunc
	devID  int64
	dir    string
	token  atomic.Value
}

// newRig runs the panel's device relay and a node that pairs with a code,
// all in process over a real WebSocket.
func newRig(t *testing.T, lm *fakeLMStudio, run string) *rig {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{st: st, hub: devices.NewHub(st), dir: t.TempDir()}
	r.token.Store("")
	r.relay = httptest.NewServer(r.hub.Handler())
	t.Cleanup(r.relay.Close)
	llm.NodeTransport = func(ref string) (http.RoundTripper, error) {
		id, err := ParseRef(ref)
		if err != nil {
			return nil, err
		}
		return &Transport{Hub: r.hub, Device: id}, nil
	}
	code, _ := r.hub.Pair.NewCode()
	cfg := Config{Enabled: true, ServerURL: r.relay.URL, Name: "Test PC", Models: true, ModelURL: lm.URL + "/v1",
		Folders: []Folder{{Path: r.dir, Write: true}}, Run: run}
	r.client = NewClient(cfg, "")
	r.client.Version = "test"
	r.client.SaveToken = func(tok string) error { r.token.Store(tok); return nil }
	r.client.Pair(cfg, code[:4]+"-"+code[4:])
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	t.Cleanup(cancel)
	go r.client.Run(ctx)
	r.waitOnline(t)
	return r
}

func (r *rig) waitOnline(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s := r.client.Status(); s.State == "online" && r.hub.Online(s.DeviceID) {
			r.devID = s.DeviceID
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("node did not come online: %+v", r.client.Status())
}

func (r *rig) pc() llm.ProviderConfig {
	return llm.ProviderConfig{Kind: llm.KindPCNode, BaseURL: Ref(r.devID), APIKey: "must-not-reach-the-pc"}
}

func TestNodeEndToEnd(t *testing.T) {
	lm := newFakeLMStudio(t, 4000) // ~4 MB model list
	r := newRig(t, lm, RunOff)
	if tok, _ := r.token.Load().(string); len(tok) != 64 {
		t.Fatalf("token not saved after pairing: %q", tok)
	}
	d, err := r.st.GetDevice(r.devID)
	if err != nil || d.Kind != devices.KindNode || d.Name != "Test PC" {
		t.Fatalf("device %+v %v", d, err)
	}
	if d.TokenHash == "" || d.TokenHash == r.token.Load().(string) {
		t.Fatal("token must be stored hashed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("models (large answer)", func(t *testing.T) {
		ids, err := llm.ListModels(ctx, r.pc())
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 4002 || !contains(ids, "qwen/qwen3-8b") {
			t.Fatalf("got %d models", len(ids))
		}
		if a := lm.auth.Load().(string); a != "" {
			t.Fatalf("Authorization reached the PC's model server: %q", a)
		}
	})

	t.Run("streaming chat", func(t *testing.T) {
		var deltas []string
		var firstAt time.Time
		start := time.Now()
		resp, err := llm.Stream(ctx, r.pc(), llm.Request{Model: "qwen/qwen3-8b", Messages: []llm.Message{{Role: "user", Content: "hi"}}},
			func(s string) {
				if firstAt.IsZero() {
					firstAt = time.Now()
				}
				deltas = append(deltas, s)
			})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Message.Content != "Hello from the PC" || len(deltas) < 4 {
			t.Fatalf("content %q deltas %q", resp.Message.Content, deltas)
		}
		if resp.Usage.OutputTokens != 4 {
			t.Fatalf("usage %+v", resp.Usage)
		}
		if total := time.Since(start); firstAt.Sub(start) > total*3/4 {
			t.Fatalf("not streamed: first delta after %v of %v", firstAt.Sub(start), total)
		}
	})

	t.Run("cancel reaches the PC", func(t *testing.T) {
		cctx, ccancel := context.WithCancel(ctx)
		got := make(chan struct{}, 1)
		go func() {
			time.Sleep(400 * time.Millisecond)
			ccancel()
			got <- struct{}{}
		}()
		_, err := llm.Stream(cctx, r.pc(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Content: "slow"}}}, nil)
		<-got
		if err == nil {
			t.Fatal("cancelled stream returned no error")
		}
		deadline := time.Now().Add(5 * time.Second)
		for lm.cancelled.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if lm.cancelled.Load() == 0 {
			t.Fatal("LM Studio request was not cancelled on the PC")
		}
	})

	t.Run("only model calls are forwarded", func(t *testing.T) {
		tr := &Transport{Hub: r.hub, Device: r.devID}
		req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, llm.NodeBase+"/models", nil)
		_, err := tr.RoundTrip(req)
		if !devices.IsCode(err, devices.ErrCodeDenied) {
			t.Fatalf("want denied, got %v", err)
		}
	})

	t.Run("folders", func(t *testing.T) {
		var w WriteResult
		if err := Call(ctx, r.hub, r.devID, "Test PC", "files.write", WriteParams{Path: "notes/a.txt", Content: "سلام sark"}, &w); err != nil {
			t.Fatal(err)
		}
		var rd ReadResult
		if err := Call(ctx, r.hub, r.devID, "Test PC", "files.read", ReadParams{Path: filepath.Join(r.dir, "notes", "a.txt")}, &rd); err != nil || rd.Content != "سلام sark" {
			t.Fatalf("read %+v %v", rd, err)
		}
		var l ListResult
		if err := Call(ctx, r.hub, r.devID, "Test PC", "files.list", ListParams{}, &l); err != nil || len(l.Entries) != 1 {
			t.Fatalf("list %+v %v", l, err)
		}
		err := Call(ctx, r.hub, r.devID, "Test PC", "files.read", ReadParams{Path: filepath.Join(r.dir, "..", "x")}, &rd)
		if err == nil || !strings.Contains(err.Error(), "refused by the PC") {
			t.Fatalf("escape: %v", err)
		}
		// Large request (server -> PC) in one message.
		big := strings.Repeat("ب", 1_500_000) // 3 MB of UTF-8
		if err := Call(ctx, r.hub, r.devID, "Test PC", "files.write", WriteParams{Path: "big-in.txt", Content: big}, &w); err != nil || w.Bytes != len(big) {
			t.Fatalf("big write %+v %v", w, err)
		}
		// Large file: read is capped on the PC.
		_ = os.WriteFile(filepath.Join(r.dir, "big.txt"), []byte(strings.Repeat("a", MaxReadBytes+10)), 0o644)
		if err := Call(ctx, r.hub, r.devID, "Test PC", "files.read", ReadParams{Path: filepath.Join(r.dir, "big.txt")}, &rd); err != nil || !rd.Truncated || len(rd.Content) != MaxReadBytes {
			t.Fatalf("big read: %v truncated=%v len=%d", err, rd.Truncated, len(rd.Content))
		}
	})

	t.Run("run is off by default", func(t *testing.T) {
		var rr RunResult
		err := Call(ctx, r.hub, r.devID, "Test PC", "shell.run", RunParams{Command: "echo hi", Approved: true}, &rr)
		if !devices.IsCode(err, devices.ErrCodeDisabled) {
			t.Fatalf("want disabled, got %v", err)
		}
	})

	t.Run("node offline", func(t *testing.T) {
		r.cancel()
		deadline := time.Now().Add(5 * time.Second)
		for r.hub.Online(r.devID) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		_, err := llm.ListModels(ctx, r.pc())
		if err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("want offline error, got %v", err)
		}
		_, err = llm.Stream(ctx, r.pc(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Content: "hi"}}}, nil)
		if err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("want offline error, got %v", err)
		}
		err = Call(ctx, r.hub, r.devID, "Test PC", "files.list", ListParams{}, nil)
		if err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("want offline error, got %v", err)
		}
	})
}

func TestNodeRunModes(t *testing.T) {
	lm := newFakeLMStudio(t, 0)
	r := newRig(t, lm, RunAsk)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var rr RunResult
	if err := Call(ctx, r.hub, r.devID, "", "shell.run", RunParams{Command: "echo hi"}, &rr); !devices.IsCode(err, devices.ErrCodeDeclined) {
		t.Fatalf("ask without approval: %v", err)
	}
	if err := Call(ctx, r.hub, r.devID, "", "shell.run", RunParams{Command: "echo hi", Approved: true}, &rr); err != nil || !strings.Contains(rr.Output, "hi") || rr.ExitCode != 0 {
		t.Fatalf("approved run: %+v %v", rr, err)
	}
	if err := Call(ctx, r.hub, r.devID, "", "shell.run", RunParams{Command: "echo hi", Path: "/", Approved: true}, &rr); err == nil {
		t.Fatal("run outside the shared folder worked")
	}
	// The user switches the PC to "off": the next call is refused at once.
	cfg := r.client.cfg
	cfg.Run = RunOff
	r.client.Update(cfg, r.token.Load().(string))
	time.Sleep(200 * time.Millisecond)
	if err := Call(ctx, r.hub, r.devID, "", "shell.run", RunParams{Command: "echo hi", Approved: true}, &rr); !devices.IsCode(err, devices.ErrCodeDisabled) {
		t.Fatalf("after switching off: %v", err)
	}
	// Models switched off on the PC.
	cfg.Models = false
	r.client.Update(cfg, r.token.Load().(string))
	time.Sleep(200 * time.Millisecond)
	if _, err := llm.ListModels(ctx, r.pc()); err == nil || !strings.Contains(err.Error(), "switched off") {
		t.Fatalf("models off: %v", err)
	}
	// Revoked on the server: the node forgets its token.
	if err := r.st.DeleteDevice(r.devID); err != nil {
		t.Fatal(err)
	}
	r.hub.Disconnect(r.devID, "revoked")
	deadline := time.Now().Add(5 * time.Second)
	for r.client.Status().State != "revoked" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if s := r.client.Status(); s.State != "revoked" || r.token.Load().(string) != "" {
		t.Fatalf("after revoke: %+v token %q", s, r.token.Load())
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
