package store

import (
	"strings"
	"testing"

	"github.com/sahand363/sark/internal/llm"
)

func TestTracePaging(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a, b := &Chat{Title: "a"}, &Chat{Title: "b"}
	if err := st.CreateChat(a); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateChat(b); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i := 0; i < 123; i++ {
		tr, err := st.AddTrace(a.ID, "tool_call", map[string]int{"i": i})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, tr.ID)
		if i%10 == 0 {
			st.AddTrace(b.ID, "request", map[string]int{"other": i})
		}
	}
	chat := []int64{a.ID}
	p, err := st.TracePageN(chat, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 123 || p.Pages != 3 || p.Page != 3 || len(p.Items) != 23 || p.Items[0].ID != ids[100] {
		t.Fatalf("last page: %+v", p)
	}
	p, _ = st.TracePageN(chat, 2, 50)
	if p.Page != 2 || len(p.Items) != 50 || p.Items[0].ID != ids[50] || p.Items[49].ID != ids[99] {
		t.Fatalf("page 2: page=%d n=%d", p.Page, len(p.Items))
	}
	for _, it := range p.Items {
		if it.ChatID != a.ID {
			t.Fatal("other chat's trace on the page")
		}
	}
	p, _ = st.TracePageN(chat, 99, 50)
	if p.Page != 3 {
		t.Fatalf("past the end should be the last page, got %d", p.Page)
	}
	p, _ = st.TracePageAt(chat, ids[77], 25)
	if p.Page != 4 || p.Focus != ids[77] || p.Pages != 5 {
		t.Fatalf("page at: %+v", p)
	}
	both, _ := st.TracePageN([]int64{a.ID, b.ID}, 1, 500)
	if both.Total != 123+13 || len(both.Items) != 136 {
		t.Fatalf("project total %d", both.Total)
	}
	empty, _ := st.TracePageN([]int64{999}, 0, 50)
	if empty.Total != 0 || empty.Pages != 1 || empty.Page != 1 || len(empty.Items) != 0 {
		t.Fatalf("empty: %+v", empty)
	}
}

// Traces are kept whole unless Settings trace_max_kb caps them.
func TestTraceRetention(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	big := strings.Repeat("x", 3<<20) // 3 MB, larger than the old 512 KB cap
	tr, err := st.AddTrace(1, "request", map[string]string{"body": big})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.Traces([]int64{1}, tr.ID-1, 1)
	if len(got) != 1 || strings.Contains(string(got[0].Data), "truncated_raw") || len(got[0].Data) < 3<<20 {
		t.Fatalf("big trace not kept whole (%d bytes)", len(got[0].Data))
	}
	set, _ := st.GetSettings()
	set.TraceMaxKB = 64
	if err := st.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	tr, _ = st.AddTrace(1, "request", map[string]string{"body": big})
	got, _ = st.Traces([]int64{1}, tr.ID-1, 1)
	if !strings.Contains(string(got[0].Data), "truncated_raw") || len(got[0].Data) > 70<<10 {
		t.Fatalf("cap not applied (%d bytes)", len(got[0].Data))
	}
}

func TestMessagePaging(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &Chat{Title: "m"}
	st.CreateChat(c)
	// user, assistant(call), tool, tool, assistant — 5 per turn, 20 turns
	for i := 0; i < 20; i++ {
		for _, m := range []llm.Message{{Role: "user", Content: "q"}, {Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "x"}}},
			{Role: "tool", ToolCallID: "x"}, {Role: "tool", ToolCallID: "y"}, {Role: "assistant", Content: "a"}} {
			if err := st.AddMessage(&StoredMessage{ChatID: c.ID, Msg: m}); err != nil {
				t.Fatal(err)
			}
		}
	}
	all, _ := st.Messages(c.ID, 0)
	p, err := st.MessagePageN(c.ID, 0, 30)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 100 || p.Pages != 4 || p.Page != 4 {
		t.Fatalf("%+v", p)
	}
	// page 4 = messages 90..99; 90 is a user message so no backing up
	if len(p.Items) != 10 || p.Items[0].ID != all[90].ID {
		t.Fatalf("last page starts at %d, %d items", p.Items[0].ID, len(p.Items))
	}
	// page 3 = 60..89; 60 is a user message. page 2 = 30..59; 30 user. Use size 32:
	// page 2 = 32..63; 32 is a tool result -> starts at 31 (assistant with the call)
	p, _ = st.MessagePageN(c.ID, 2, 32)
	if p.Items[0].ID != all[31].ID || p.Items[len(p.Items)-1].ID != all[63].ID {
		t.Fatalf("page 2 window %d..%d", p.Items[0].ID, p.Items[len(p.Items)-1].ID)
	}
	if p.Items[0].Msg.Role == "tool" {
		t.Fatal("page starts with a tool result")
	}
}

func TestFirstTraceOfTurn(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &Chat{Title: "t"}
	st.CreateChat(c)
	var asst []int64
	var first []int64
	for turn := 0; turn < 3; turn++ {
		u := &StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: "user", Content: "q"}}
		st.AddMessage(u)
		st.db.Exec(`UPDATE messages SET created=? WHERE id=?`, 1000+turn*100, u.ID)
		for k := 0; k < 4; k++ {
			tr, _ := st.AddTrace(c.ID, "request", map[string]int{"k": k})
			st.db.Exec(`UPDATE traces SET created=? WHERE id=?`, 1000+turn*100+k+1, tr.ID)
			if k == 0 {
				first = append(first, tr.ID)
			}
		}
		a := &StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: "assistant", Content: "a"}}
		st.AddMessage(a)
		asst = append(asst, a.ID)
	}
	for i := range asst {
		got, err := st.FirstTraceOfTurn(c.ID, asst[i])
		if err != nil || got != first[i] {
			t.Fatalf("turn %d: got %d want %d (%v)", i, got, first[i], err)
		}
	}
}
