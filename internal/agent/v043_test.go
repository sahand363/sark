package agent

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sahand363/sark/internal/browser"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

func TestLooksUnfinished(t *testing.T) {
	for s, want := range map[string]bool{
		"":                               true,
		"Now I'll check the nginx logs.": true,
		"Next, let me run the tests":     true,
		"Here is what I found:":          true,
		"حالا فایل رو ویرایش می‌کنم.":            true,
		"الان لاگ‌ها رو بررسی می‌کنم":            true,
		"Done. The server is up again.":          false,
		"All set — let me know if you need more": false,
		"The disk has 12 GB free.":               false,
		"سرور الان درست کار می‌کنه.":             false,
		"I'm going to restart the service now.":  true,
	} {
		if got := LooksUnfinished(s); got != want {
			t.Errorf("LooksUnfinished(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestNudgeFor(t *testing.T) {
	n := store.NudgeSettings{Rules: []store.NudgeRule{{ProviderID: 7, Model: "gpt-5", Mode: "off"}, {Model: "deepseek", Mode: "always", Max: 4}}}
	if m, x := NudgeFor(n, 1, "mock"); m != "auto" || x != DefaultNudgeMax {
		t.Fatalf("default = %s %d", m, x)
	}
	if m, _ := NudgeFor(n, 7, "gpt-5-mini"); m != "off" {
		t.Fatalf("provider rule = %s", m)
	}
	if m, _ := NudgeFor(n, 8, "gpt-5-mini"); m != "auto" {
		t.Fatalf("other provider = %s", m)
	}
	if m, x := NudgeFor(n, 1, "deepseek-chat"); m != "always" || x != 4 {
		t.Fatalf("model rule = %s %d", m, x)
	}
}

func TestNudgeContinuesUpToMax(t *testing.T) {
	mock := &mockModel{}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { sseShell(w, "c1", "echo one") },
		func(w http.ResponseWriter, _ string) { sseText(w, "Now I'll check the logs:") },
		func(w http.ResponseWriter, _ string) {
			sseText(w, "حالا لاگ‌ها رو بررسی می‌کنم")
		},
		func(w http.ResponseWriter, _ string) { sseText(w, "Next, let me look again") }, // third: over the max
		func(w http.ResponseWriter, _ string) { sseText(w, "should not be asked") },
	}
	a, chat := testAgent(t, mock)
	if _, err := a.Send(chat, "fix it"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, a, chat)
	reqs := mock.requests()
	if len(reqs) != 4 {
		t.Fatalf("want 4 model calls (1 tool + 1 reply + 2 nudged), got %d", len(reqs))
	}
	if strings.Contains(reqs[1], "You stopped without calling a tool") || !strings.Contains(reqs[2], "You stopped without calling a tool") {
		t.Fatal("nudge must reach the model only after the unfinished reply")
	}
	msgs, _ := a.st.Messages(chat, 0)
	nudges := 0
	for _, m := range msgs {
		if m.Msg.Nudge {
			nudges++
		}
	}
	if nudges != 2 {
		t.Fatalf("stored nudges = %d, want 2", nudges)
	}
	// the inspector shows the nudge as its own part
	e, _ := a.env(chat)
	_, parts, _ := a.assemble(e, false, "")
	found := false
	for _, p := range parts {
		if p.Key == "nudge" && p.Tokens > 0 {
			found = true
		}
		if p.Key == "message" && strings.Contains(p.Text, "stopped without") {
			t.Fatal("a nudge must not count as the user's current message")
		}
	}
	if !found {
		t.Fatal("no nudge part in the request parts")
	}
}

func TestNudgeOffAndNoToolsNoNudge(t *testing.T) {
	mock := &mockModel{}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { sseText(w, "Now I'll think about it:") }, // no tools used: no nudge
	}
	a, chat := testAgent(t, mock)
	_, _ = a.Send(chat, "hi")
	waitIdle(t, a, chat)
	if n := len(mock.requests()); n != 1 {
		t.Fatalf("no tools used: want 1 call, got %d", n)
	}
	mock2 := &mockModel{}
	mock2.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { sseShell(w, "c1", "echo one") },
		func(w http.ResponseWriter, _ string) { sseText(w, "Now I'll check:") },
	}
	a2, chat2 := testAgent(t, mock2)
	set, _ := a2.st.GetSettings()
	set.Nudge = store.NudgeSettings{Rules: []store.NudgeRule{{Model: "mock", Mode: "off"}}}
	_ = a2.st.SaveSettings(set)
	_, _ = a2.Send(chat2, "go")
	waitIdle(t, a2, chat2)
	if n := len(mock2.requests()); n != 2 {
		t.Fatalf("nudge off for the model: want 2 calls, got %d", n)
	}
}

// fakePage renders a snapshot like the browser does.
func fakePage(url string, lines int, changed map[int]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Page URL: %s\nPage title: Shop\nPage snapshot (use the [ref=…] values with browser_click / browser_type / browser_select / browser_hover):\n", url)
	for i := 0; i < lines; i++ {
		if s, ok := changed[i]; ok {
			b.WriteString(s + "\n")
			continue
		}
		fmt.Fprintf(&b, "- link \"Product number %d with a fairly long descriptive title\" [ref=e%d]\n", i, i)
	}
	return b.String()
}

// TestBrowserTaskTokens compares a six-step browser task before (v0.4.2:
// every action result is the whole page, every old one stays until clipped)
// and after (changed lines only after actions, older snapshots stubbed).
func TestBrowserTaskTokens(t *testing.T) {
	const url = "https://shop.example/list"
	pages := []string{
		fakePage(url, 200, nil),
		fakePage(url, 200, map[int]string{3: "- button \"Added to cart\" [ref=e900]"}),
		fakePage(url, 200, map[int]string{3: "- button \"Added to cart\" [ref=e900]", 10: "- textbox \"Search\" value=\"shoes\" [ref=e10]"}),
		fakePage(url, 200, map[int]string{3: "- button \"Added to cart\" [ref=e900]", 10: "- textbox \"Search\" value=\"shoes\" [ref=e10]", 20: "- status \"2 items\""}),
		fakePage(url, 200, map[int]string{3: "- button \"Added to cart\" [ref=e900]", 10: "- textbox \"Search\" value=\"shoes\" [ref=e10]", 20: "- status \"2 items\""}),
		fakePage(url, 200, map[int]string{3: "- button \"Added to cart\" [ref=e900]", 10: "- textbox \"Search\" value=\"shoes\" [ref=e10]", 20: "- status \"3 items\""}),
	}
	tools := []string{"browser_navigate", "browser_click", "browser_type", "browser_click", "browser_snapshot", "browser_click"}
	clip := func(s string, n int) string {
		if len(s) > n {
			return s[:n]
		}
		return s
	}
	run := func(newWay bool) (total int) {
		var stored []llm.Message
		prev := ""
		for i, pg := range pages {
			out := "Browser: server\nDid " + tools[i] + "\n\n" + clip(pg, 20000)
			if newWay && i > 0 && tools[i] != "browser_snapshot" {
				if d, ok := browser.ChangeOnly(prev, pg, 0, 20000); ok {
					out = "Browser: server\nDid " + tools[i] + "\n\n" + d
				}
			}
			prev = pg
			stored = append(stored,
				llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: fmt.Sprint(i), Name: tools[i]}}},
				llm.Message{Role: "tool", ToolCallID: fmt.Sprint(i), ToolName: tools[i], Content: out})
			msgs := append([]llm.Message{{Role: "user", Content: "buy shoes"}}, stored...)
			msgs = append([]llm.Message(nil), msgs...)
			var skip map[int]bool
			if newWay {
				skip, _ = TrimSnapshots(msgs, 1)
			}
			clipOldToolResults(msgs, 4, 800, skip)
			for _, m := range msgs {
				total += EstTokens(m.Content)
			}
		}
		return total
	}
	before, after := run(false), run(true)
	t.Logf("six-step browser task, tool-result tokens over all requests: before %d, after %d (%.0f%% less)", before, after, 100*float64(before-after)/float64(before))
	if after*2 > before {
		t.Fatalf("expected at least half the tokens: before %d after %d", before, after)
	}
}

func TestTrimSnapshotsKeepsNewestAndLaterDiffs(t *testing.T) {
	full := func(u string) llm.Message {
		return llm.Message{Role: "tool", ToolName: "browser_snapshot", Content: "Browser: s\n" + fakePage(u, 50, nil)}
	}
	diff := llm.Message{Role: "tool", ToolName: "browser_click", Content: "Browser: s\nClicked e3\n\nPage URL: https://b\nPage changes since the previous snapshot of this tab (1 of 50 lines; …):\n+ x\n"}
	msgs := []llm.Message{full("https://a"), diff, full("https://b"), diff, {Role: "tool", ToolName: "shell", Content: "ok"}}
	kept, st := TrimSnapshots(msgs, 1)
	if st.Snapshots != 2 || !kept[2] || !kept[3] || kept[0] {
		t.Fatalf("kept %v stats %+v", kept, st)
	}
	if !strings.Contains(msgs[0].Content, "[older snapshot of https://a removed,") || !strings.Contains(msgs[1].Content, "[older page changes of https://b removed") {
		t.Fatalf("stubs: %q / %q", msgs[0].Content, msgs[1].Content)
	}
	if msgs[4].Content != "ok" {
		t.Fatal("other tool results untouched")
	}
}

func TestSummarizeAtNumbers(t *testing.T) {
	set := store.DefaultSettings()
	p := EffectivePrefs(set, store.ContextPrefs{})
	if p.SummarizeAt != DefaultSummarizeAt || p.ClipKeep != 4 || p.ClipChars != 800 || p.KeepSnaps != 1 || p.ToolOutMax != DefaultToolOutputMax {
		t.Fatalf("defaults: %+v", p)
	}
	if SummarizeTrigger(p, 16000) != 14400 {
		t.Fatal("trigger must stay under 90% of the window")
	}
	set.SummarizeLevel = "off"
	if q := EffectivePrefs(set, store.ContextPrefs{}); SummarizeTrigger(q, 128000) != 0 {
		t.Fatal("old 'off' must still mean off")
	}
	if q := EffectivePrefs(set, store.ContextPrefs{SummarizeAt: 9000}); q.SummarizeAt != 9000 {
		t.Fatal("chat number wins")
	}
}

func TestClipToolOutputSetting(t *testing.T) {
	s := strings.Repeat("ab", 10000)
	if c := clipTo(s, 3000); len(c) > 3200 || !strings.Contains(c, "limit 3000") {
		t.Fatalf("clipTo: %d", len(c))
	}
}
