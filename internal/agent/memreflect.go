package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

const memSystem = `You keep a short list of long-term notes about one user of an assistant, so future chats know them without asking again.
Read the new conversation and the existing notes. Return only JSON:
{"add":[{"text":"...","quote":"..."}],"update":[{"id":1,"text":"...","quote":"..."}],"delete":[2]}
Rules:
- Only save facts the USER stated explicitly about themselves, their work, setup or lasting preferences (stack, servers, projects, conventions, how they like answers).
- "quote" must copy the user's own words (from a USER line, exactly) that the note comes from. A note without such a quote is not allowed.
- Never save: one-off requests or tasks ("translate this", "make it right-aligned"), formatting of a specific text, questions, things the AGENT did or said, guesses, secrets (passwords, tokens, keys), temporary errors.
- Never invent or infer details the user did not say.
- Each note is one short sentence in the user's language. Prefer updating a note over a near-duplicate; delete notes the user's words prove wrong.
If nothing qualifies return {"add":[],"update":[],"delete":[]}.`

const maxMemories = 80

// reflectMemory runs after a task ends and saves what is worth remembering
// from the new part of the chat. It never blocks the chat.
func (a *Agent) reflectMemory(chatID int64) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("memory reflect panic: %v", p)
		}
	}()
	e, err := a.env(chatID)
	if err != nil || !e.settings.MemoryEnabled || e.settings.MemoryAuto == "off" {
		return
	}
	mode := e.settings.MemoryAuto // "" = ask
	pc, price, model := e.pc, e.price, e.chat.Model
	if ref := e.settings.MemoryModel; ref.Model != "" {
		if p, perr := a.st.GetProvider(ref.ProviderID); perr == nil {
			if key, kerr := a.box.Decrypt(p.APIKeyEnc); kerr == nil {
				pc = llm.ProviderConfig{Kind: p.Kind, BaseURL: p.BaseURL, APIKey: key}
				model = ref.Model
				pctx, pcancel := context.WithTimeout(context.Background(), 15*time.Second)
				price, _, _ = a.PriceFor(pctx, p, e.settings.Pricing, model)
				pcancel()
			}
		}
	}
	key := "memscan:" + strconv.FormatInt(chatID, 10)
	last, _ := a.st.GetKV(key)
	after, _ := strconv.ParseInt(last, 10, 64)
	rows, err := a.st.Messages(chatID, after)
	if err != nil || len(rows) == 0 {
		return
	}
	var tr strings.Builder
	var users []string
	userChars := 0
	for _, m := range rows {
		switch m.Msg.Role {
		case "user":
			if m.Msg.Nudge {
				continue
			}
			userChars += len(m.Msg.Content)
			users = append(users, m.Msg.Content)
			tr.WriteString("USER: " + clipStr(m.Msg.Content, e.prefs.MemUser) + "\n")
		case "assistant":
			if strings.TrimSpace(m.Msg.Content) != "" {
				tr.WriteString("AGENT: " + clipStr(m.Msg.Content, e.prefs.MemAgent) + "\n")
			}
		}
	}
	newLast := strconv.FormatInt(rows[len(rows)-1].ID, 10)
	if userChars < 30 {
		_ = a.st.SetKV(key, newLast)
		return
	}
	mems, _ := a.st.ListMemories()
	var ex strings.Builder
	for _, m := range mems {
		if m.Status == "" {
			fmt.Fprintf(&ex, "#%d %s\n", m.ID, m.Text)
		}
	}
	if ex.Len() == 0 {
		ex.WriteString("(none)\n")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	userMsg := "Existing notes:\n" + ex.String() + "\nNew conversation:\n" + tr.String()
	req := llm.Request{Model: model, System: memSystem, MaxTokens: e.prefs.MemMaxOut,
		Messages: []llm.Message{{Role: "user", Content: userMsg}}}
	resp, err := llm.Stream(ctx, pc, req, nil)
	if err != nil {
		log.Printf("memory reflect: %v", err)
		return
	}
	cost := Cost(price, resp.Usage)
	if resp.CostUSD != nil {
		cost = *resp.CostUSD
	}
	_ = a.st.AddUsage(&store.Usage{ChatID: chatID, Turn: a.st.LastUserMessageID(chatID), Kind: store.UsageMemory, Model: model,
		Input: resp.Usage.InputTokens, Output: resp.Usage.OutputTokens, Cached: resp.Usage.CacheRead, Cost: cost}, e.chat.LastContextTokens)
	// Shown under Behind the scenes, so this background request is visible too.
	_, _ = a.st.AddTrace(chatID, "memory_review", map[string]any{"model": model, "sent_tokens_est": EstTokens(memSystem) + EstTokens(userMsg),
		"usage": map[string]int{"in": resp.Usage.InputTokens, "out": resp.Usage.OutputTokens, "cached": resp.Usage.CacheRead}, "cost": cost, "max_output_tokens": e.prefs.MemMaxOut,
		"caps": map[string]int{"user_chars": e.prefs.MemUser, "agent_chars": e.prefs.MemAgent}, "request": userMsg, "response": resp.Message.Content})
	n := applyMemoryJSON(a.st, chatID, resp.Message.Content, len(mems), users, mode != "auto")
	_ = a.st.SetKV(key, newLast)
	if n > 0 {
		log.Printf("memory: %d change(s) from chat %d", n, chatID)
	}
}

type memNote struct {
	ID    int64  `json:"id"`
	Text  string `json:"text"`
	Quote string `json:"quote"`
}

type memOps struct {
	Add    []memNote `json:"add"`
	Update []memNote `json:"update"`
	Delete []int64   `json:"delete"`
}

// UnmarshalJSON accepts plain strings in "add" (older format) too; such
// notes have no quote and are dropped by applyMemoryJSON.
func (n *memNote) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		n.Text = s
		return nil
	}
	type plain memNote
	return json.Unmarshal(b, (*plain)(n))
}

func parseMemOps(s string) (memOps, bool) {
	var ops memOps
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return ops, false
	}
	return ops, json.Unmarshal([]byte(s[i:j+1]), &ops) == nil
}

type memStore interface {
	SaveMemory(*store.Memory) error
	DeleteMemory(int64) error
	ListMemories() ([]store.Memory, error)
}

func normSpace(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// quoteFrom reports whether q is (a whitespace-normalized part of) one of
// the user's messages.
func quoteFrom(q string, users []string) bool {
	q = normSpace(strings.Trim(strings.TrimSpace(q), `"'«»“”`))
	if len([]rune(q)) < 4 {
		return false
	}
	for _, u := range users {
		if strings.Contains(normSpace(u), q) {
			return true
		}
	}
	return false
}

// applyMemoryJSON applies the reviewer's answer. Every added or rewritten
// note must quote the user's own words; pending=true saves new notes for
// approval in Settings > Memory and ignores rewrites and deletions.
func applyMemoryJSON(st memStore, chatID int64, out string, have int, users []string, pending bool) int {
	ops, ok := parseMemOps(out)
	if !ok {
		return 0
	}
	cur, _ := st.ListMemories()
	known := map[int64]bool{}
	for _, m := range cur {
		known[m.ID] = true
	}
	status := ""
	if pending {
		status = "pending"
	}
	n := 0
	if !pending {
		for _, id := range ops.Delete {
			if known[id] && st.DeleteMemory(id) == nil {
				n++
				have--
			}
		}
		for _, u := range ops.Update {
			t := strings.TrimSpace(u.Text)
			if known[u.ID] && t != "" && !looksSecret(t) && quoteFrom(u.Quote, users) {
				if st.SaveMemory(&store.Memory{ID: u.ID, Text: clipStr(t, 300), ChatID: chatID, Source: clipStr(u.Quote, 300)}) == nil {
					n++
				}
			}
		}
	}
	for _, a := range ops.Add {
		t := strings.TrimSpace(a.Text)
		if t == "" || looksSecret(t) || have >= maxMemories || !quoteFrom(a.Quote, users) {
			continue
		}
		if st.SaveMemory(&store.Memory{Text: clipStr(t, 300), ChatID: chatID, Source: clipStr(strings.TrimSpace(a.Quote), 300), Status: status}) == nil {
			n++
			have++
		}
	}
	return n
}

// lastUserWords is the newest user message of a chat (the source of a note
// the agent saves with memory_save).
func (a *Agent) lastUserWords(chatID int64) string {
	id := a.st.LastUserMessageID(chatID)
	rows, err := a.st.Messages(chatID, id-1)
	if err != nil || len(rows) == 0 {
		return ""
	}
	return rows[0].Msg.Content
}

func looksSecret(t string) bool {
	l := strings.ToLower(t)
	for _, k := range []string{"password", "passwd", "token", "api key", "apikey", "secret", "-----begin", "sk-", "ghp_", "github_pat_", "رمز"} {
		if strings.Contains(l, k) {
			return true
		}
	}
	return false
}

func clipStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
