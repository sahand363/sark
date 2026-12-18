package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

func sseTool(w http.ResponseWriter, id, name string, args map[string]any) {
	b, _ := json.Marshal(args)
	a, _ := json.Marshal(string(b))
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", id, name, a)
}

// toolNames lists the tool names a raw OpenAI request carries.
func toolNames(t *testing.T, body string) map[string]bool {
	t.Helper()
	var req struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("bad request body: %v", err)
	}
	out := map[string]bool{}
	for _, x := range req.Tools {
		out[x.Function.Name] = true
	}
	return out
}

// realisticSetup gives the test agent what a real install has: memories,
// a server (so server/admin tools exist) and custom instructions.
func realisticSetup(t *testing.T, a *Agent) {
	t.Helper()
	set, _ := a.st.GetSettings()
	set.MemoryEnabled, set.MemoryAuto = true, "off"
	set.CustomInstructions = "Answer in Persian."
	if err := a.st.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"کاربر با Go و SQLite کار می‌کند", "سرور اصلی کاربر Ubuntu 24.04 است", "پاسخ‌ها کوتاه باشند",
		"کاربر پروژه sark را توسعه می‌دهد", "متن‌ها راست‌چین شوند", "User deploys with systemd", "User's VPS is in London"} {
		if err := a.st.SaveMemory(&store.Memory{Text: m}); err != nil {
			t.Fatal(err)
		}
	}
	enc, _ := a.box.Encrypt("pw")
	if err := a.st.SaveServer(&store.Server{Name: "london", Host: "203.0.113.5", Port: 22, Username: "root", AuthType: "password", SecretEnc: enc}); err != nil {
		t.Fatal(err)
	}
}

func setChatPrefs(t *testing.T, a *Agent, chat int64, p store.ContextPrefs) {
	t.Helper()
	c, _ := a.st.GetChat(chat)
	c.Ctx.ContextPrefs = p
	if err := a.st.SetChatContext(chat, c.Ctx); err != nil {
		t.Fatal(err)
	}
}

// TestGreetingRequestSize measures the request a plain "سلام" builds in a new
// chat: with the defaults (on-demand tools, relevant memories, lean history)
// it must stay under 2k tokens; the old behaviour (every tool, every memory)
// is logged for comparison.
func TestGreetingRequestSize(t *testing.T) {
	mock := &mockModel{}
	a, chat := testAgent(t, mock)
	realisticSetup(t, a)
	if err := a.st.AddMessage(&store.StoredMessage{ChatID: chat, Msg: llmUser("سلام")}); err != nil {
		t.Fatal(err)
	}
	measure := func() (int, []CtxPart) {
		e, err := a.env(chat)
		if err != nil {
			t.Fatal(err)
		}
		req, parts, err := a.assemble(e, false, "")
		if err != nil {
			t.Fatal(err)
		}
		tb, _ := json.Marshal(req.Tools)
		mb, _ := json.Marshal(req.Messages)
		return EstTokens(req.System) + EstTokens(string(tb)) + EstTokens(string(mb)), parts
	}
	after, parts := measure()
	setChatPrefs(t, a, chat, store.ContextPrefs{Tools: "all", Memories: "all", History: "full", Core: "full"})
	before, _ := measure()
	t.Logf("greeting request: %d tokens with defaults, %d with every tool and memory (old behaviour)", after, before)
	for _, p := range parts {
		t.Logf("  %-14s %5d  %s", p.Key, p.Tokens, p.Label)
		if p.Key == "memories" {
			t.Errorf("a greeting must not pull in memories: %v", p.Items)
		}
	}
	if after > 2000 {
		t.Fatalf("greeting costs %d tokens, want <= 2000", after)
	}
	if before < 3*after {
		t.Fatalf("expected a big saving: before %d, after %d", before, after)
	}

	// the real request on the wire
	setChatPrefs(t, a, chat, store.ContextPrefs{})
	mock.replies = append(mock.replies, func(w http.ResponseWriter, _ string) { sseText(w, "سلام! <keynotes>user greeted</keynotes>") })
	if err := a.Start(chat, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, a, chat)
	reqs := mock.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests: %d", len(reqs))
	}
	if n := EstTokens(reqs[0]); n > 2000 {
		t.Fatalf("wire request is about %d tokens", n)
	}
	t.Logf("wire request: %d bytes, about %d tokens", len(reqs[0]), EstTokens(reqs[0]))
	names := toolNames(t, reqs[0])
	if !names[loadToolsName] || names["shell"] || names["read_file"] {
		t.Fatalf("greeting tools: %v", names)
	}
}

func llmUser(s string) llm.Message { return llm.Message{Role: "user", Content: s} }

// TestOnDemandToolLoading: the model asks for the files group, uses a file
// tool in the same turn, and the group stays loaded for the next message.
func TestOnDemandToolLoading(t *testing.T) {
	mock := &mockModel{}
	a, chat := testAgent(t, mock)
	set, _ := a.st.GetSettings()
	if err := os.WriteFile(filepath.Join(set.AllowedDirs[0], "notes.txt"), []byte("hello from the file"), 0o644); err != nil {
		t.Fatal(err)
	}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) {
			sseTool(w, "c1", loadToolsName, map[string]any{"groups": []string{"files"}})
		},
		func(w http.ResponseWriter, _ string) {
			sseTool(w, "c2", "read_file", map[string]any{"path": "notes.txt"})
		},
		func(w http.ResponseWriter, _ string) { sseText(w, "It says hello.") },
		func(w http.ResponseWriter, _ string) { sseText(w, "ok") },
	}
	if err := a.Start(chat, "سلام، یه چیزی بگو"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, a, chat)
	reqs := mock.requests()
	if len(reqs) != 3 {
		t.Fatalf("want 3 requests, got %d", len(reqs))
	}
	first, second := toolNames(t, reqs[0]), toolNames(t, reqs[1])
	if first["read_file"] || !first[loadToolsName] {
		t.Fatalf("first request tools: %v", first)
	}
	if !second["read_file"] || !second["edit_file"] {
		t.Fatalf("second request must carry the files group: %v", second)
	}
	if !strings.Contains(reqs[2], "hello from the file") {
		t.Fatal("read_file result missing")
	}
	c, _ := a.st.GetChat(chat)
	if strings.Join(c.Ctx.Loaded, ",") != "files" {
		t.Fatalf("loaded groups not kept: %v", c.Ctx.Loaded)
	}
	// next message: still loaded without asking again
	if err := a.Start(chat, "thanks"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, a, chat)
	reqs = mock.requests()
	if n := toolNames(t, reqs[len(reqs)-1]); !n["read_file"] {
		t.Fatalf("sticky group lost: %v", n)
	}
}

func TestKeywordGroups(t *testing.T) {
	cases := map[string]string{
		"سلام":                 "",
		"hi there":             "",
		"فایل main.go رو بخون": "files",
		"nginx روی سرور رو ریستارت کن":    "servers,admin",
		"قیمت گوشی رو از دیجیکالا دربیار": "web,browser",
		"please read the files":           "files",
		"the npc moved":                   "",
		"یادت باشه من Go کار می‌کنم":      "memory",
		"push it to github":               "github",
	}
	for in, want := range cases {
		if got := strings.Join(KeywordGroups(in), ","); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestSelectMemories(t *testing.T) {
	mems := []store.Memory{
		{ID: 1, Text: "متن‌ها راست‌چین شوند"},
		{ID: 2, Text: "User deploys with systemd on the london server"},
		{ID: 3, Text: "کاربر با Go و SQLite کار می‌کند"},
		{ID: 4, Text: "User likes deploying via docker compose", Status: "pending"},
	}
	if got := SelectMemories(mems, "relevant", 5, "سلام"); len(got) != 0 {
		t.Fatalf("greeting selected %v", got)
	}
	got := SelectMemories(mems, "relevant", 5, "how do I deploy the new build to my server?")
	if len(got) != 1 || got[0].ID != 2 {
		t.Fatalf("deploy: %v", got)
	}
	if got := SelectMemories(mems, "relevant", 5, "یه برنامه Go با SQLite بنویس"); len(got) != 1 || got[0].ID != 3 {
		t.Fatalf("go: %v", got)
	}
	if got := SelectMemories(mems, "all", 1, ""); len(got) != 3 {
		t.Fatalf("all must skip pending: %v", got)
	}
	if got := SelectMemories(mems, "off", 5, "deploy server"); got != nil {
		t.Fatal("off")
	}
	if got := SelectMemories(mems, "relevant", 1, "deploy go sqlite server systemd"); len(got) != 1 {
		t.Fatalf("topN: %v", got)
	}
}

func TestKeyNotes(t *testing.T) {
	clean, notes := ExtractKeyNotes("Done, the port is 8080.\n<keynotes>\n- app listens on 8080\n- user wants Docker\n</keynotes>")
	if clean != "Done, the port is 8080." || len(notes) != 2 || notes[0] != "app listens on 8080" {
		t.Fatalf("%q %q", clean, notes)
	}
	if c, n := ExtractKeyNotes("no notes here"); c != "no notes here" || n != nil {
		t.Fatal("plain")
	}
	if c, n := ExtractKeyNotes("cut off <keynotes>half a line"); c != "cut off" || len(n) != 1 {
		t.Fatalf("unterminated: %q %v", c, n)
	}
	m := MergeKeyNotes("a\nb", []string{"B", "c"})
	if m != "a\nb\nc" {
		t.Fatalf("merge: %q", m)
	}
	var many []string
	for i := 0; i < 30; i++ {
		many = append(many, fmt.Sprint("note ", i))
	}
	if l := strings.Split(MergeKeyNotes("", many), "\n"); len(l) != MaxKeyNotes || l[len(l)-1] != "note 29" {
		t.Fatalf("cap: %v", l)
	}
}

// TestLeanHistoryAndInspector: replies' key notes are stripped and kept,
// lean history drops old exchanges, and each reply has an inspector record.
func TestLeanHistoryAndInspector(t *testing.T) {
	mock := &mockModel{}
	a, chat := testAgent(t, mock)
	for i := 0; i < 4; i++ {
		i := i
		mock.replies = append(mock.replies, func(w http.ResponseWriter, _ string) {
			sseText(w, fmt.Sprintf("answer %d<keynotes>fact %d</keynotes>", i, i))
		})
	}
	for i := 0; i < 4; i++ {
		if err := a.Start(chat, fmt.Sprintf("question-%d", i)); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, a, chat)
	}
	reqs := mock.requests()
	if len(reqs) != 4 {
		t.Fatalf("requests %d", len(reqs))
	}
	last := reqs[3]
	if strings.Contains(last, "question-0") || !strings.Contains(last, "question-1") || !strings.Contains(last, "question-3") {
		t.Fatalf("lean history (keep 2) wrong: %s", last)
	}
	if !strings.Contains(last, "fact 0") || !strings.Contains(last, "keynotes") {
		t.Fatal("key notes / instruction not sent")
	}
	if strings.Contains(last, "answer 1\\u003ckeynotes") || strings.Contains(last, "answer 1<keynotes") {
		t.Fatal("key notes left in history")
	}
	c, _ := a.st.GetChat(chat)
	if c.KeyNotes != "fact 0\nfact 1\nfact 2\nfact 3" {
		t.Fatalf("keynotes %q", c.KeyNotes)
	}
	msgs, _ := a.st.Messages(chat, 0)
	var lastAsst store.StoredMessage
	for _, m := range msgs {
		if m.Msg.Role == "assistant" {
			lastAsst = m
			if strings.Contains(m.Msg.Content, "keynotes") {
				t.Fatalf("visible reply has key notes: %q", m.Msg.Content)
			}
		}
	}
	rec, err := a.st.CtxRecordForMessage(chat, lastAsst.ID)
	if err != nil {
		t.Fatal(err)
	}
	var r ctxRecord
	if err := json.Unmarshal(rec.Data, &r); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, p := range r.Parts {
		keys[p.Key] = p.Tokens > 0
	}
	for _, k := range []string{"core", "keynotes", "tools", "history", "message"} {
		if !keys[k] {
			t.Errorf("part %s missing or empty: %+v", k, r.Parts)
		}
	}
	if r.Raw == "" || r.EstTotal <= 0 || r.Model != "mock-model" {
		t.Fatalf("record: %+v", r)
	}
	if a.st.CtxRecordCount(chat) != 4 {
		t.Fatalf("records %d", a.st.CtxRecordCount(chat))
	}
}

func TestRedactJSON(t *testing.T) {
	in := `{"api_key":"abc","x":"sk-abcdefghijklmnop","y":"ok","token": "zzz"}`
	out := RedactJSON(in)
	if strings.Contains(out, "abc\"") || strings.Contains(out, "sk-abcdefgh") || strings.Contains(out, "zzz") || !strings.Contains(out, `"y":"ok"`) {
		t.Fatal(out)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("invalid json: %s", out)
	}
}

func TestCtxRecordRetention(t *testing.T) {
	mock := &mockModel{}
	a, chat := testAgent(t, mock)
	for i := 0; i < store.CtxRecordsPerChat+15; i++ {
		if _, err := a.st.AddCtxRecord(chat, int64(i+1), []byte(`{"n":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	if n := a.st.CtxRecordCount(chat); n != store.CtxRecordsPerChat {
		t.Fatalf("kept %d", n)
	}
	if _, err := a.st.CtxRecordForMessage(chat, 1); err == nil {
		t.Fatal("oldest record not dropped")
	}
}

func TestEffectivePrefs(t *testing.T) {
	set := store.DefaultSettings()
	p := EffectivePrefs(set, store.ContextPrefs{})
	if p.Tools != "auto" || p.Memories != "relevant" || p.History != "lean" || p.LeanKeep != 2 || p.TopN != 5 || p.Budget != DefaultContextBudget || !p.AgentsMD || p.Core != "full" {
		t.Fatalf("defaults: %+v", p)
	}
	set.Context = store.ContextPrefs{Tools: "all", History: "full", Budget: 64000}
	p = EffectivePrefs(set, store.ContextPrefs{History: "lean", AgentsMD: "off"})
	if p.Tools != "all" || p.History != "lean" || p.Budget != 64000 || p.AgentsMD {
		t.Fatalf("merge: %+v", p)
	}
	set.MemoryEnabled = false
	if EffectivePrefs(set, store.ContextPrefs{Memories: "all"}).Memories != "off" {
		t.Fatal("memory off must win")
	}
}

// TestCostLineJS runs the panel's cost-line tests with node when it is installed.
func TestCostLineJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("node not installed")
	}
	_, file, _, _ := runtime.Caller(0)
	out, err := exec.Command(node, filepath.Join(filepath.Dir(file), "..", "..", "web", "costline_test.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
