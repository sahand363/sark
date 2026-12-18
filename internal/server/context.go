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
	return p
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
