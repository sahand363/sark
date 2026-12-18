package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/sahand363/sark/internal/agent"
	"github.com/sahand363/sark/internal/store"
)

// cleanPrefs drops unknown values (they then inherit).
func cleanPrefs(p store.ContextPrefs) store.ContextPrefs {
	oneOf := func(v string, ok ...string) string {
		for _, o := range ok {
			if v == o {
				return v
			}
		}
		return ""
	}
	p.Tools = oneOf(p.Tools, "auto", "all", "none", "groups")
	var gs []string
	for _, g := range p.ToolGroups {
		if g = strings.TrimSpace(g); g != "" && len(gs) < 20 {
			gs = append(gs, g)
		}
	}
	p.ToolGroups = gs
	p.StickyTools = oneOf(p.StickyTools, "on", "off")
	p.Memories = oneOf(p.Memories, "off", "relevant", "all")
	p.MemoryTopN = min(max(p.MemoryTopN, 0), 50)
	p.History = oneOf(p.History, "lean", "full")
	p.LeanKeep = min(max(p.LeanKeep, 0), 50)
	p.Summarize = oneOf(p.Summarize, "off", "light", "medium", "aggressive", "lean")
	if p.Budget != -1 {
		p.Budget = min(max(p.Budget, 0), 2_000_000)
	}
	p.CustomInstr = oneOf(p.CustomInstr, "on", "off")
	p.ProjectInstr = oneOf(p.ProjectInstr, "on", "off")
	p.AgentsMD = oneOf(p.AgentsMD, "on", "off")
	p.Core = oneOf(p.Core, "full", "compact")
	clamp := func(v *int, lo, hi int) {
		if *v != 0 {
			*v = min(max(*v, lo), hi)
		}
	}
	if p.SummarizeAt != -1 {
		clamp(&p.SummarizeAt, 2000, 2_000_000)
	}
	if p.SummarizeAt != 0 {
		p.Summarize = "" // the number replaces the old strength word
	}
	clamp(&p.ClipKeep, 1, 200)
	clamp(&p.ClipChars, 200, 200_000)
	clamp(&p.KeepSnapshots, 1, 50)
	clamp(&p.ToolOutputMax, 1000, 200_000)
	clamp(&p.MemUserChars, 100, 50_000)
	clamp(&p.MemAgentChars, 0, 50_000)
	clamp(&p.MemMaxOut, 100, 32_000)
	clamp(&p.SummaryMaxOut, 256, 32_000)
	return p
}

// POST /api/context/preview {context}: what the first message of a new chat
// would send with these Settings > Context values (not saved).
func (s *Server) previewDefaultContext(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Context store.ContextPrefs `json:"context"`
		Text    string             `json:"text"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	set.Context = cleanPrefs(in.Context)
	pv, err := s.ag.PreviewDefault(set, in.Text)
	if err != nil {
		httpError(w, 400, err.Error())
		return
	}
	writeJSON(w, pv)
}

func (s *Server) chatContextReply(w http.ResponseWriter, r *http.Request, c store.Chat) {
	pv, err := s.ag.PreviewContext(c.ID, r.URL.Query().Get("draft"))
	out := map[string]any{"ctx": c.Ctx, "keynotes": c.KeyNotes, "max_keynotes": agent.MaxKeyNotes}
	if err != nil {
		out["preview_error"] = err.Error()
	} else {
		out["preview"] = pv
	}
	writeJSON(w, out)
}

// GET /api/chats/{id}/context: the chat's context settings, key notes and
// an estimate of the next request.
func (s *Server) getChatContext(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetChat(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	s.chatContextReply(w, r, c)
}

// PUT /api/chats/{id}/context {ctx?, keynotes?, reset_loaded?}
func (s *Server) putChatContext(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetChat(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	var in struct {
		Ctx         *store.ContextPrefs `json:"ctx"`
		KeyNotes    *string             `json:"keynotes"`
		ResetLoaded bool                `json:"reset_loaded"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Ctx != nil || in.ResetLoaded {
		cc := c.Ctx
		if in.Ctx != nil {
			cc.ContextPrefs = cleanPrefs(*in.Ctx)
		}
		if in.ResetLoaded {
			cc.Loaded = nil
		}
		if err := s.st.SetChatContext(c.ID, cc); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	}
	if in.KeyNotes != nil {
		if err := s.st.SetChatKeyNotes(c.ID, agent.MergeKeyNotes("", strings.Split(*in.KeyNotes, "\n"))); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	}
	if c, err = s.st.GetChat(c.ID); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	s.chatContextReply(w, r, c)
}

// GET /api/chats/{id}/inspect/{mid}: what the request behind a reply sent.
func (s *Server) inspectMessage(w http.ResponseWriter, r *http.Request) {
	mid, _ := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	rec, err := s.st.CtxRecordForMessage(pathID(r), mid)
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	writeJSON(w, rec)
}

// POST /api/memories/{id}/approve
func (s *Server) approveMemory(w http.ResponseWriter, r *http.Request) {
	if err := s.st.ApproveMemory(pathID(r)); err != nil {
		notFoundOr500(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// GET /api/chats/{id}/usage: the header totals split by kind of request,
// and every background request (summary, memory review) on its own.
func (s *Server) chatUsage(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetChat(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	us, err := s.st.ChatUsage(c.ID)
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, usageBreakdown(c, us))
}

type usageCat struct {
	Key      string  `json:"key"`
	Label    string  `json:"label"`
	Requests int     `json:"requests"`
	Input    int64   `json:"input"`
	Output   int64   `json:"output"`
	Cached   int64   `json:"cached"`
	Cost     float64 `json:"cost"`
}

func usageBreakdown(c store.Chat, us []store.Usage) map[string]any {
	order := []usageCat{{Key: store.UsageReply, Label: "Replies"}, {Key: store.UsageToolStep, Label: "Tool steps"}, {Key: store.UsageNudge, Label: "After nudges"},
		{Key: store.UsageSummary, Label: "Summary"}, {Key: store.UsageMemory, Label: "Memory review"}, {Key: store.UsageTitle, Label: "Title"}, {Key: "other", Label: "Other (before v0.4.3)"}}
	idx := map[string]int{}
	for i, o := range order {
		idx[o.Key] = i
	}
	var bg []store.Usage
	var in, out int64
	var cost float64
	for _, u := range us {
		i, ok := idx[u.Kind]
		if !ok {
			i = idx["other"]
		}
		o := &order[i]
		o.Requests++
		o.Input += int64(u.Input)
		o.Output += int64(u.Output)
		o.Cached += int64(u.Cached)
		o.Cost += u.Cost
		in, out, cost = in+int64(u.Input), out+int64(u.Output), cost+u.Cost
		if u.MsgID == 0 {
			bg = append(bg, u)
		}
	}
	o := &order[idx["other"]] // totals counted before usage rows existed
	o.Input += max(c.TokensIn-in, 0)
	o.Output += max(c.TokensOut-out, 0)
	o.Cost += max(c.Cost-cost, 0)
	if bg == nil {
		bg = []store.Usage{}
	}
	return map[string]any{"categories": order, "background": bg,
		"total": map[string]any{"input": c.TokensIn, "output": c.TokensOut, "cost": c.Cost}}
}
