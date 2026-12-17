package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/secret"
	"github.com/sahand363/sark/internal/store"
)

// fakeModel is an OpenAI-compatible model server that wants a key.
type fakeModel struct {
	*httptest.Server
	cancelled atomic.Int32
	auth      atomic.Value
}

func newFakeModel(t *testing.T) *fakeModel {
	f := &fakeModel{}
	f.auth.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"m1"},{"id":"m2"}]}`)
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		f.auth.Store(r.Header.Get("Authorization"))
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		last := req.Messages[len(req.Messages)-1].Content
		words := []string{"Hi", " from", " online"}
		if last == "slow" {
			words = make([]string, 300)
			for i := range words {
				words[i] = " w"
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i, wd := range words {
			select {
			case <-r.Context().Done():
				f.cancelled.Add(1)
				return
			case <-time.After(20 * time.Millisecond):
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", wd)
			if i == len(words)-1 {
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000000,\"completion_tokens\":1000000}}\n\ndata: [DONE]\n\n")
			}
			w.(http.Flusher).Flush()
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

type side struct {
	st  *store.Store
	box *secret.Box
}

func newSide(t *testing.T) side {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	kp := filepath.Join(dir, "secret.key")
	if err := secret.GenerateKeyFile(kp); err != nil {
		t.Fatal(err)
	}
	box, err := secret.Load(kp)
	if err != nil {
		t.Fatal(err)
	}
	return side{st, box}
}

type rig struct {
	srv, pc side
	hub     *devices.Hub
	ss      *Server
	node    *node.Client
	eng     *Engine
	running atomic.Int64 // server chat id that "runs"
	cfg     node.Config
}

func newRig(t *testing.T) *rig {
	r := &rig{srv: newSide(t), pc: newSide(t)}
	r.hub = devices.NewHub(r.srv.st)
	r.ss = &Server{St: r.srv.st, Box: r.srv.box,
		Running: func(id int64) bool { return r.running.Load() == id },
		PriceFor: func(ctx context.Context, p store.Provider, model string) (store.Price, bool) {
			set, _ := r.srv.st.GetSettings()
			pr, ok := set.Pricing[model]
			return pr, ok
		},
		ListModels: func(ctx context.Context, id int64) ([]llm.ModelInfo, error) {
			p, err := r.srv.st.GetProvider(id)
			if err != nil {
				return nil, err
			}
			k, _ := r.srv.box.Decrypt(p.APIKeyEnc)
			return llm.ListModelsDetailed(ctx, llm.ProviderConfig{Kind: p.Kind, BaseURL: p.BaseURL, APIKey: k})
		},
	}
	r.hub.Handle, r.hub.ServerMethods = r.ss.Handle, Methods()
	r.hub.OnEvent = func(id int64, ev string, _ json.RawMessage) {
		if ev == "disconnected" {
			r.ss.DeviceGone(id)
		}
	}
	relay := httptest.NewServer(r.hub.Handler())
	t.Cleanup(relay.Close)
	code, _ := r.hub.Pair.NewCode()
	r.cfg = node.Config{Enabled: true, ServerURL: relay.URL, Name: "PC", Models: true}
	r.node = node.NewClient(r.cfg, "")
	r.node.Pair(r.cfg, code)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go r.node.Run(ctx)
	r.eng = NewEngine(r.pc.st, r.pc.box, r.node)
	r.eng.ServerURL = func() string { return relay.URL }
	llm.Online = r.eng.Hooks()
	r.waitOnline(t)
	return r
}

func (r *rig) waitOnline(t *testing.T) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if r.node.Online() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("node not online: %+v", r.node.Status())
}

func (r *rig) sync(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.eng.Round(ctx); err != nil {
		t.Fatal(err)
	}
}

func chatByTitle(t *testing.T, st *store.Store, title string) (store.Chat, bool) {
	t.Helper()
	cs, err := st.ListChats()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.Title == title {
			return c, true
		}
	}
	return store.Chat{}, false
}

func addChat(t *testing.T, st *store.Store, title string, provider int64, msgs ...string) store.Chat {
	t.Helper()
	c := store.Chat{Title: title, ProviderID: provider, Model: "m1", CostCap: 2}
	if err := st.CreateChat(&c); err != nil {
		t.Fatal(err)
	}
	for i, m := range msgs {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		if err := st.AddMessage(&store.StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: role, Content: m}}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func contents(t *testing.T, st *store.Store, chatID int64) string {
	ms, err := st.Messages(chatID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range ms {
		out = append(out, m.Msg.Content)
	}
	return strings.Join(out, "|")
}

func providerByName(t *testing.T, st *store.Store, name string) (store.Provider, bool) {
	ps, _ := st.ListProviders()
	for _, p := range ps {
		if p.Name == name {
			return p, true
		}
	}
	return store.Provider{}, false
}

func TestSyncBothWays(t *testing.T) {
	r := newRig(t)
	fm := newFakeModel(t)
	sp, pc := r.srv.st, r.pc.st

	// Server: a provider with a key, an active model, a project, a chat, settings.
	key, _ := r.srv.box.Encrypt("sk-server-secret")
	prov := store.Provider{Name: "Online AI", Kind: llm.KindOpenAICompat, BaseURL: fm.URL + "/v1", APIKeyEnc: key, DefaultModel: "m1"}
	if err := sp.SaveProvider(&prov); err != nil {
		t.Fatal(err)
	}
	_ = sp.SetModelEnabled(prov.ID, "m1", true)
	proj := store.Project{Name: "Proj", Workdir: "/srv/secret/dir", Instructions: "be brief"}
	_ = sp.SaveProject(&proj)
	sc := addChat(t, sp, "server chat", prov.ID, "q1", "a1")
	sc.ProjectID = proj.ID
	_ = sp.UpdateChatMeta(sc)
	set, _ := sp.GetSettings()
	set.CustomInstructions, set.ApprovalMode = "answer in Persian", "autonomous"
	set.Pricing["m1"] = store.Price{Input: 1, Output: 2}
	set.DefaultProviderID, set.DefaultModel = prov.ID, "m1"
	_ = sp.SaveSettings(set)
	_ = sp.SetKV("telegram_token", "tg-secret") // never synced

	// PC: its own LM Studio provider, a provider with its own key, a chat.
	lm := store.Provider{Name: "LM Studio", Kind: llm.KindOpenAICompat, BaseURL: "http://localhost:1234/v1"}
	_ = pc.SaveProvider(&lm)
	pkey, _ := r.pc.box.Encrypt("sk-pc-secret")
	own := store.Provider{Name: "PC OpenAI", Kind: llm.KindOpenAI, APIKeyEnc: pkey}
	_ = pc.SaveProvider(&own)
	pcChat := addChat(t, pc, "pc chat", lm.ID, "hello", "hi")

	r.sync(t)

	t.Run("initial sync", func(t *testing.T) {
		c, ok := chatByTitle(t, pc, "server chat")
		if !ok {
			t.Fatal("server chat missing on the PC")
		}
		if got := contents(t, pc, c.ID); got != "q1|a1" {
			t.Fatalf("messages %q", got)
		}
		p, err := pc.GetProvider(c.ProviderID)
		if err != nil || p.Kind != llm.KindOnline || p.HasKey || p.Name != "Online AI" || !strings.HasPrefix(p.BaseURL, "server:") {
			t.Fatalf("server provider on PC: %+v %v", p, err)
		}
		pj, err := pc.GetProject(c.ProjectID)
		if err != nil || pj.Name != "Proj" || pj.Workdir != "" || pj.Instructions != "be brief" {
			t.Fatalf("project %+v %v (workdir must stay local)", pj, err)
		}
		st, _ := pc.GetSettings()
		if st.CustomInstructions != "answer in Persian" || st.ApprovalMode == "autonomous" || st.DefaultProviderID != p.ID || st.Pricing["m1"].Output != 2 {
			t.Fatalf("settings on PC: instr %q approval %q default %d/%d", st.CustomInstructions, st.ApprovalMode, st.DefaultProviderID, p.ID)
		}
		ms, _ := pc.ModelStates(p.ID)
		if !ms["m1"].Enabled {
			t.Fatalf("model state not synced: %+v", ms)
		}
		if v, _ := pc.GetKV("telegram_token"); v != "" {
			t.Fatal("telegram token synced")
		}
		// Server side: the PC chat arrived, the PC's providers did not (no keys by default).
		c2, ok := chatByTitle(t, sp, "pc chat")
		if !ok || contents(t, sp, c2.ID) != "hello|hi" {
			t.Fatalf("pc chat on server: %v", ok)
		}
		if _, ok := providerByName(t, sp, "PC OpenAI"); ok {
			t.Fatal("keyed PC provider reached the server without the keys option")
		}
		if _, ok := providerByName(t, sp, "LM Studio"); ok {
			t.Fatal("LM Studio duplicated on the server")
		}
		ps, _ := pc.ListProviders()
		if len(ps) != 3 {
			t.Fatalf("PC providers: %d", len(ps))
		}
		if st := r.eng.Status(); st.LastSync == 0 || !st.FirstDone || len(st.Pending) != 0 {
			t.Fatalf("status %+v", st)
		}
		if ds := r.ss.DeviceSync(r.node.Status().DeviceID); ds.At == 0 || ds.Pulled == 0 || ds.Pushed == 0 {
			t.Fatalf("server's record of the PC: %+v", ds)
		}
		_ = pcChat
	})

	t.Run("edits on both sides", func(t *testing.T) {
		c, _ := chatByTitle(t, pc, "server chat")
		_ = pc.AddMessage(&store.StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: "user", Content: "from pc"}})
		s2, _ := chatByTitle(t, sp, "pc chat")
		s2.Title = "pc chat renamed online"
		_ = sp.UpdateChatMeta(s2)
		r.sync(t)
		sc2, _ := chatByTitle(t, sp, "server chat")
		if got := contents(t, sp, sc2.ID); got != "q1|a1|from pc" {
			t.Fatalf("server messages %q", got)
		}
		if _, ok := chatByTitle(t, pc, "pc chat renamed online"); !ok {
			t.Fatal("rename not synced to PC")
		}
		r.sync(t) // nothing ping-pongs
		if st := r.eng.Status(); st.Pulled != 0 || st.Pushed != 0 {
			t.Fatalf("second round moved items: %+v", st)
		}
	})

	t.Run("conflict last writer wins", func(t *testing.T) {
		pcC, _ := chatByTitle(t, pc, "server chat")
		svC, _ := chatByTitle(t, sp, "server chat")
		pcC.Title = "pc title"
		_ = pc.UpdateChatMeta(pcC)
		time.Sleep(5 * time.Millisecond)
		svC.Title = "server title (later)"
		_ = sp.UpdateChatMeta(svC)
		r.sync(t)
		for name, st := range map[string]*store.Store{"pc": pc, "server": sp} {
			if _, ok := chatByTitle(t, st, "server title (later)"); !ok {
				t.Fatalf("%s did not take the later title", name)
			}
		}
		// And the other way round.
		pcC.Title = "pc title (later)"
		svC.Title = "server title"
		_ = sp.UpdateChatMeta(svC)
		time.Sleep(5 * time.Millisecond)
		_ = pc.UpdateChatMeta(pcC)
		r.sync(t)
		for name, st := range map[string]*store.Store{"pc": pc, "server": sp} {
			if _, ok := chatByTitle(t, st, "pc title (later)"); !ok {
				t.Fatalf("%s did not take the later PC title", name)
			}
		}
	})

	t.Run("tombstones", func(t *testing.T) {
		gone := addChat(t, sp, "to delete", 0, "x")
		r.sync(t)
		c, ok := chatByTitle(t, pc, "to delete")
		if !ok {
			t.Fatal("not synced")
		}
		_ = sp.DeleteChat(gone.ID)
		r.sync(t)
		if _, ok := chatByTitle(t, pc, "to delete"); ok {
			t.Fatal("deleted online, still on PC")
		}
		if ms, _ := pc.Messages(c.ID, 0); len(ms) != 0 {
			t.Fatal("messages of a deleted chat left")
		}
		// Deleted on the PC: gone online too, and never comes back.
		pc2, _ := chatByTitle(t, pc, "pc chat renamed online")
		_ = pc.DeleteChat(pc2.ID)
		r.sync(t)
		r.sync(t)
		if _, ok := chatByTitle(t, sp, "pc chat renamed online"); ok {
			t.Fatal("deleted on PC, still online")
		}
		if _, ok := chatByTitle(t, pc, "pc chat renamed online"); ok {
			t.Fatal("deleted chat came back")
		}
	})

	t.Run("reconnect resumes", func(t *testing.T) {
		c := addChat(t, sp, "big", 0)
		for i := 0; i < 450; i++ {
			_ = sp.AddMessage(&store.StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: "user", Content: fmt.Sprint(i)}})
		}
		r.sync(t)
		pcBig, _ := chatByTitle(t, pc, "big")
		if ms, _ := pc.Messages(pcBig.ID, 0); len(ms) != 450 {
			t.Fatalf("got %d of 450 messages in batches", len(ms))
		}
		off := r.cfg
		off.Enabled = false
		r.node.Update(off, r.token())
		for i := 0; i < 200 && r.node.Online(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
		_ = sp.AddMessage(&store.StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: "user", Content: "while offline"}})
		_ = pc.AddMessage(&store.StoredMessage{ChatID: pcBig.ID, Msg: llm.Message{Role: "user", Content: "pc offline"}})
		if err := r.eng.Round(context.Background()); err == nil {
			t.Fatal("round while offline must fail")
		}
		if st := r.eng.Status(); st.Pending[store.SyncMsg] != 1 {
			t.Fatalf("pending while offline: %+v", st.Pending)
		}
		r.node.Update(r.cfg, r.token())
		r.waitOnline(t)
		r.sync(t)
		if st := r.eng.Status(); st.Pulled != 1 || st.Pushed != 1 {
			t.Fatalf("resume moved %d/%d items, want only the 2 new ones", st.Pulled, st.Pushed)
		}
		if ms, _ := sp.Messages(c.ID, 0); len(ms) != 452 {
			t.Fatalf("server has %d messages", len(ms))
		}
	})

	t.Run("keys only with opt-in", func(t *testing.T) {
		if err := r.eng.SetPrefs(Prefs{Enabled: true, Chats: true, Settings: true, Providers: true, Keys: true}); err != nil {
			t.Fatal(err)
		}
		r.sync(t)
		sOwn, ok := providerByName(t, sp, "PC OpenAI")
		if !ok {
			t.Fatal("PC provider not sent with keys on")
		}
		if k, _ := r.srv.box.Decrypt(sOwn.APIKeyEnc); k != "sk-pc-secret" {
			t.Fatalf("key on server %q", k)
		}
		p, _ := providerByName(t, pc, "Online AI")
		if k, _ := r.pc.box.Decrypt(p.APIKeyEnc); k != "sk-server-secret" || p.Kind != llm.KindOpenAICompat {
			t.Fatalf("server key on PC: kind %s key %q", p.Kind, k)
		}
		if _, ok := providerByName(t, sp, "LM Studio"); ok {
			t.Fatal("LM Studio duplicated on the server")
		}
		_ = r.eng.SetPrefs(DefaultPrefs())
	})
}

func (r *rig) token() string {
	// The node keeps its token in memory; Update with "" would unpair, so
	// read it back from a fresh pairing-free status: the client stores it.
	return r.node.Token()
}

func TestOnlineModelsAndLocks(t *testing.T) {
	r := newRig(t)
	fm := newFakeModel(t)
	sp, pc := r.srv.st, r.pc.st
	key, _ := r.srv.box.Encrypt("sk-server-secret")
	prov := store.Provider{Name: "Online AI", Kind: llm.KindOpenAICompat, BaseURL: fm.URL + "/v1", APIKeyEnc: key}
	_ = sp.SaveProvider(&prov)
	set, _ := sp.GetSettings()
	set.Pricing["m1"] = store.Price{Input: 1, Output: 2}
	_ = sp.SaveSettings(set)
	// The server's provider for this PC's LM Studio, and the PC's LM Studio.
	devID := r.node.Status().DeviceID
	pcn := store.Provider{Name: "My PC", Kind: llm.KindPCNode, BaseURL: node.Ref(devID)}
	_ = sp.SaveProvider(&pcn)
	_ = sp.SetModelEnabled(pcn.ID, "qwen", true)
	lm := store.Provider{Name: "LM Studio", Kind: llm.KindOpenAICompat, BaseURL: "http://127.0.0.1:1234/v1"}
	_ = pc.SaveProvider(&lm)
	sChat := addChat(t, sp, "uses pc model", pcn.ID, "hi")
	r.sync(t)

	t.Run("pc_node maps to the local provider", func(t *testing.T) {
		ps, _ := pc.ListProviders()
		if len(ps) != 2 {
			t.Fatalf("PC providers %d (pc_node must not be duplicated)", len(ps))
		}
		c, _ := chatByTitle(t, pc, "uses pc model")
		if c.ProviderID != lm.ID {
			t.Fatalf("chat provider %d, want LM Studio %d", c.ProviderID, lm.ID)
		}
		if ms, _ := pc.ModelStates(lm.ID); !ms["qwen"].Enabled {
			t.Fatal("pc_node model state not mapped to LM Studio")
		}
		// A change on the PC goes back to the server's pc_node provider.
		c.Model = "qwen-2"
		_ = pc.UpdateChatMeta(c)
		r.sync(t)
		sc, _ := sp.GetChat(sChat.ID)
		if sc.ProviderID != pcn.ID || sc.Model != "qwen-2" {
			t.Fatalf("server chat %+v", sc)
		}
	})

	op, _ := providerByName(t, pc, "Online AI")
	opc := llm.ProviderConfig{Kind: op.Kind, BaseURL: op.BaseURL}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("model list through the server", func(t *testing.T) {
		ids, err := llm.ListModels(ctx, opc)
		if err != nil || strings.Join(ids, ",") != "m1,m2" {
			t.Fatalf("%v %v", ids, err)
		}
	})

	t.Run("streaming with server key and cost", func(t *testing.T) {
		var deltas []string
		resp, err := llm.Stream(ctx, opc, llm.Request{Model: "m1", Messages: []llm.Message{{Role: "user", Content: "hi"}}, IdleTimeout: 5 * time.Second},
			func(s string) { deltas = append(deltas, s) })
		if err != nil {
			t.Fatal(err)
		}
		if resp.Message.Content != "Hi from online" || len(deltas) != 3 {
			t.Fatalf("%q %q", resp.Message.Content, deltas)
		}
		if a := fm.auth.Load().(string); a != "Bearer sk-server-secret" {
			t.Fatalf("server key not used: %q", a)
		}
		if resp.CostUSD == nil || *resp.CostUSD != 3 {
			t.Fatalf("cost %v", resp.CostUSD)
		}
		if ds := r.ss.DeviceSync(r.node.Status().DeviceID); ds.Calls != 1 || ds.CostUSD != 3 {
			t.Fatalf("server accounting %+v", ds)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		cctx, ccancel := context.WithCancel(ctx)
		got := 0
		_, err := llm.Stream(cctx, opc, llm.Request{Model: "m1", Messages: []llm.Message{{Role: "user", Content: "slow"}}}, func(string) {
			got++
			if got == 3 {
				ccancel()
			}
		})
		if err == nil {
			t.Fatal("cancelled stream returned no error")
		}
		for i := 0; i < 200 && fm.cancelled.Load() == 0; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if fm.cancelled.Load() == 0 {
			t.Fatal("the model call on the server was not cancelled")
		}
	})

	t.Run("offline error", func(t *testing.T) {
		off := r.cfg
		off.Enabled = false
		tok := r.token()
		r.node.Update(off, tok)
		for i := 0; i < 200 && r.node.Online(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
		_, err := llm.Stream(ctx, opc, llm.Request{Model: "m1", Messages: []llm.Message{{Role: "user", Content: "hi"}}}, nil)
		if err == nil || !strings.Contains(err.Error(), "not connected") {
			t.Fatalf("offline error: %v", err)
		}
		r.node.Update(r.cfg, tok)
		r.waitOnline(t)
	})

	t.Run("a chat runs on one side only", func(t *testing.T) {
		pcC, _ := chatByTitle(t, pc, "uses pc model")
		r.running.Store(sChat.ID)
		if err := r.eng.BeforeRun(pcC.ID); err == nil || !strings.Contains(err.Error(), "running on the online server") {
			t.Fatalf("PC run not blocked: %v", err)
		}
		r.running.Store(0)
		if err := r.eng.BeforeRun(pcC.ID); err != nil {
			t.Fatal(err)
		}
		if err := r.ss.CheckRun(sChat.ID); err == nil || !strings.Contains(err.Error(), "sark desktop") {
			t.Fatalf("server run not blocked: %v", err)
		}
		r.eng.AfterRun(pcC.ID)
		for i := 0; i < 200 && r.ss.CheckRun(sChat.ID) != nil; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if err := r.ss.CheckRun(sChat.ID); err != nil {
			t.Fatalf("lock not released: %v", err)
		}
		// A dropped PC releases its locks.
		_ = r.eng.BeforeRun(pcC.ID)
		r.hub.Disconnect(r.node.Status().DeviceID, "replaced-test")
		for i := 0; i < 200 && r.ss.CheckRun(sChat.ID) != nil; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if err := r.ss.CheckRun(sChat.ID); err != nil {
			t.Fatalf("lock of a disconnected PC kept: %v", err)
		}
	})

	t.Run("methods are capability-scoped", func(t *testing.T) {
		dev, _ := sp.GetDevice(r.node.Status().DeviceID)
		if !hasCap(dev.Capabilities, CapSync) || !hasCap(dev.Capabilities, CapModels) {
			t.Fatalf("caps %v", dev.Capabilities)
		}
		r.waitOnline(t)
		_, err := r.node.Request(ctx, "files.list", map[string]string{}, nil)
		if !devices.IsCode(err, devices.ErrCodeUnsupported) {
			t.Fatalf("method off the allow-list: %v", err)
		}
	})
}

func hasCap(cs []string, c string) bool {
	for _, x := range cs {
		if x == c {
			return true
		}
	}
	return false
}
