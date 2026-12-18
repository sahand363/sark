package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/store"
)

func sseUsage(w http.ResponseWriter, text string, in, out int) {
	t, _ := json.Marshal(text)
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d}}\n\ndata: [DONE]\n\n", t, in, out)
}

func sseShellUsage(w http.ResponseWriter, id, cmd string, in, out int) {
	args, _ := json.Marshal(map[string]any{"command": cmd})
	a, _ := json.Marshal(string(args))
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":\"shell\",\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d}}\n\ndata: [DONE]\n\n", id, a, in, out)
}

// TestUsageTotalsMatchHeader: the per-turn lines plus the background
// entries add up to the chat's header totals exactly.
func TestUsageTotalsMatchHeader(t *testing.T) {
	mock := &mockModel{}
	mock.replies = []func(http.ResponseWriter, string){
		func(w http.ResponseWriter, _ string) { sseShellUsage(w, "c1", "echo a", 1000, 50) },
		func(w http.ResponseWriter, _ string) { sseUsage(w, "Now I'll check more:", 1200, 20) },
		func(w http.ResponseWriter, _ string) { sseUsage(w, "All done.", 1300, 40) },
		func(w http.ResponseWriter, _ string) { sseShellUsage(w, "c2", "echo b", 900, 30) },
		func(w http.ResponseWriter, _ string) { sseUsage(w, "Done again.", 950, 25) },
	}
	a, chat := testAgent(t, mock)
	set, _ := a.st.GetSettings()
	set.MemoryEnabled, set.MemoryAuto = true, "ask" // the memory review is a background call
	set.Pricing = map[string]store.Price{"mock-model": {Input: 1, Output: 2, Context: 128000}}
	_ = a.st.SaveSettings(set)
	for _, msg := range []string{"first task please, a longer message", "second task please, another message"} {
		if _, err := a.Send(chat, msg); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, a, chat)
		time.Sleep(300 * time.Millisecond) // memory review runs after the turn
	}
	c, _ := a.st.GetChat(chat)
	us, _ := a.st.ChatUsage(chat)
	anchors, _ := store.TurnTotals(us)
	var in, out int64
	var cost float64
	reqs := 0
	for _, tu := range anchors {
		in, out, cost, reqs = in+int64(tu.Input), out+int64(tu.Output), cost+tu.Cost, reqs+tu.Requests
	}
	bg := 0
	for _, u := range us {
		if u.MsgID == 0 {
			bg++
			in, out, cost = in+int64(u.Input), out+int64(u.Output), cost+u.Cost
		}
	}
	if len(anchors) != 2 || reqs != 5 {
		t.Fatalf("want 2 turns of 5 requests, got %d turns, %d requests", len(anchors), reqs)
	}
	if in != c.TokensIn || out != c.TokensOut || fmt.Sprintf("%.9f", cost) != fmt.Sprintf("%.9f", c.Cost) {
		t.Fatalf("lines+background = in %d out %d $%.6f; header = in %d out %d $%.6f", in, out, cost, c.TokensIn, c.TokensOut, c.Cost)
	}
	// the page the panel loads carries the turn sums on the last message
	p, _ := a.st.MessagePageN(chat, 0, 100)
	lines := 0
	for _, m := range p.Items {
		if m.Turn != nil {
			lines++
			if m.Turn.Requests < 2 {
				t.Fatalf("turn line should sum several requests: %+v", m.Turn)
			}
		}
	}
	if lines != 2 {
		t.Fatalf("want 2 turn lines, got %d", lines)
	}
	t.Logf("header in %d out %d; %d background entries", c.TokensIn, c.TokensOut, bg)
}
