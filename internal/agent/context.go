package agent

// What goes into each model request, and the user's control over it:
// effective context settings (chat over Settings > Context over defaults),
// tool groups loaded on demand, relevant-memory selection, lean history with
// rolling key notes, and the per-request record shown by the inspector.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

// DefaultContextBudget caps what is sent per request when the user set no
// budget and the model's window is larger.
const DefaultContextBudget = 32000

// Prefs are the effective context settings of one chat.
type Prefs struct {
	Tools        string   `json:"tools"`       // auto | all | none | groups
	ToolGroups   []string `json:"tool_groups"` // with groups
	Sticky       bool     `json:"sticky"`
	Memories     string   `json:"memories"` // off | relevant | all
	TopN         int      `json:"memory_top_n"`
	History      string   `json:"history"` // lean | full
	LeanKeep     int      `json:"lean_keep"`
	SummarizeAt  int      `json:"summarize_at"` // tokens; -1 = never
	ClipKeep     int      `json:"clip_keep"`
	ClipChars    int      `json:"clip_chars"`
	KeepSnaps    int      `json:"keep_snapshots"`
	ToolOutMax   int      `json:"tool_output_max"`
	MemUser      int      `json:"mem_user_chars"`
	MemAgent     int      `json:"mem_agent_chars"`
	MemMaxOut    int      `json:"mem_max_out"`
	SumMaxOut    int      `json:"summary_max_out"`
	Budget       int      `json:"budget"` // -1 = model window
	CustomInstr  bool     `json:"custom_instr"`
	ProjectInstr bool     `json:"project_instr"`
	AgentsMD     bool     `json:"agents_md"`
	Core         string   `json:"core"` // full | compact
}

func pick(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func pickInt(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

// EffectivePrefs merges a chat's context settings over the global defaults
// (Settings > Context) over the built-in defaults.
func EffectivePrefs(set store.Settings, c store.ContextPrefs) Prefs {
	g := set.Context
	p := Prefs{
		Tools:        pick(c.Tools, g.Tools, "auto"),
		Sticky:       pick(c.StickyTools, g.StickyTools, "on") == "on",
		Memories:     pick(c.Memories, g.Memories, "relevant"),
		TopN:         pickInt(c.MemoryTopN, g.MemoryTopN, 5),
		History:      pick(c.History, g.History, "lean"),
		LeanKeep:     pickInt(c.LeanKeep, g.LeanKeep, 2),
		SummarizeAt:  pickInt(c.SummarizeAt, g.SummarizeAt, legacySummarize(pick(c.Summarize, g.Summarize, set.SummarizeLevel)), DefaultSummarizeAt),
		ClipKeep:     pickInt(c.ClipKeep, g.ClipKeep),
		ClipChars:    pickInt(c.ClipChars, g.ClipChars),
		KeepSnaps:    pickInt(c.KeepSnapshots, g.KeepSnapshots, 1),
		ToolOutMax:   pickInt(c.ToolOutputMax, g.ToolOutputMax, DefaultToolOutputMax),
		MemUser:      pickInt(g.MemUserChars, 4000),
		MemAgent:     pickInt(g.MemAgentChars, 300),
		MemMaxOut:    pickInt(g.MemMaxOut, 1500),
		SumMaxOut:    pickInt(g.SummaryMaxOut, 4096),
		Budget:       pickInt(c.Budget, g.Budget, set.ContextBudget, DefaultContextBudget),
		CustomInstr:  pick(c.CustomInstr, g.CustomInstr, "on") == "on",
		ProjectInstr: pick(c.ProjectInstr, g.ProjectInstr, "on") == "on",
		AgentsMD:     pick(c.AgentsMD, g.AgentsMD, "on") == "on",
		Core:         pick(c.Core, g.Core, "full"),
	}
	if p.Tools == "groups" {
		p.ToolGroups = c.ToolGroups
		if c.Tools == "" {
			p.ToolGroups = g.ToolGroups
		}
	}
	if !set.MemoryEnabled {
		p.Memories = "off"
	}
	if p.LeanKeep < 0 {
		p.LeanKeep = 0
	}
	if p.ClipKeep == 0 { // lean history clips old tool output harder
		p.ClipKeep = 8
		if p.History == "lean" {
			p.ClipKeep = 4
		}
	}
	if p.ClipChars == 0 {
		p.ClipChars = 2000
		if p.History == "lean" {
			p.ClipChars = 800
		}
	}
	p.ClipKeep, p.ClipChars, p.KeepSnaps = max(p.ClipKeep, 1), max(p.ClipChars, 200), max(p.KeepSnaps, 1)
	p.ToolOutMax = max(p.ToolOutMax, 1000)
	return p
}

// Built-in numeric defaults of the context settings.
const (
	DefaultSummarizeAt   = 24000 // tokens of one request that start a summary of older messages
	DefaultToolOutputMax = 30000 // characters of one tool result
)

// legacySummarize maps the old summary-strength words (v0.4.2 and before)
// to a token number; "" means not set.
func legacySummarize(level string) int {
	switch level {
	case "off":
		return -1
	case "light":
		return 27000
	case "medium":
		return 0 // the default
	case "aggressive":
		return 18000
	case "lean":
		return 12000
	}
	return 0
}

// SummarizeTrigger is the request size (tokens) that starts a summary, or
// 0 when summaries are off. It never exceeds 90% of the model's window.
func SummarizeTrigger(p Prefs, window int) int {
	if p.SummarizeAt < 0 {
		return 0
	}
	t := p.SummarizeAt
	if window > 0 && t > window*9/10 {
		t = window * 9 / 10
	}
	return t
}

// ---------- token estimate ----------

// EstTokens estimates tokens of a text: about 4 characters per token for
// Latin text and code, about 2.5 for Persian and other scripts.
func EstTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+3)/4 + (other*2+4)/5
}

// ---------- tool groups ----------

// ToolGroup is a set of tools loaded together.
type ToolGroup struct {
	Name  string        `json:"name"`
	Desc  string        `json:"desc"`
	Tools []string      `json:"tools"`
	defs  []llm.ToolDef `json:"-"`
}

var groupDesc = map[string]string{
	"files":   "read, write, edit, list and search files on the host; plans",
	"shell":   "run shell commands and background jobs on the host",
	"web":     "web search and reading web pages",
	"browser": "a persistent browser (server or the user's Chrome): navigate, click, type, screenshots",
	"servers": "the user's SSH servers: run commands, read/write and copy files, services",
	"admin":   "server admin: packages, docker, nginx/certificates, firewall, cron, backups, disk, users, site checks",
	"pc":      "the user's own PCs (sark desktop): shared folders, optional commands",
	"memory":  "save or delete long-term notes about the user (only when the user asks you to remember or forget)",
	"github":  "sync and publish this project's GitHub repository",
	"other":   "other tools",
}

// groupOrder is the order groups are listed in.
var groupOrder = []string{"files", "shell", "web", "browser", "servers", "admin", "pc", "memory", "github", "other"}

func groupOf(name string) string {
	switch name {
	case "read_file", "write_file", "edit_file", "list_dir", "grep", "glob", "archive", "update_plan":
		return "files"
	case "shell", "job_output", "job_stop":
		return "shell"
	case "web_search", "web_fetch", "browser_open", "browser_act":
		return "web"
	case "server_info", "service":
		return "servers"
	case "packages", "docker", "web_server", "firewall", "scheduled_jobs", "backup", "disk_cleanup", "users", "site_check":
		return "admin"
	}
	for _, p := range [][2]string{{"browser_", "browser"}, {"ssh_", "servers"}, {"pc_", "pc"}, {"memory_", "memory"}, {"github_", "github"}} {
		if strings.HasPrefix(name, p[0]) {
			return p[1]
		}
	}
	return "other"
}

// ToolGroups returns the tool groups available in this chat.
func (a *Agent) toolGroups(e *runEnv) []ToolGroup {
	by := map[string]*ToolGroup{}
	for _, d := range a.tools(e) {
		g := groupOf(d.Name)
		if by[g] == nil {
			by[g] = &ToolGroup{Name: g, Desc: groupDesc[g]}
		}
		by[g].defs = append(by[g].defs, d)
		by[g].Tools = append(by[g].Tools, d.Name)
	}
	var out []ToolGroup
	for _, n := range groupOrder {
		if g := by[n]; g != nil {
			out = append(out, *g)
		}
	}
	return out
}

// groupKeywords preload tool groups when the user's message mentions them
// (English and Persian). Single words match a word of the message by prefix
// (4+ letters) or exactly; phrases match anywhere.
var groupKeywords = map[string][]string{
	"files": {"file", "files", "فایل", "folder", "پوشه", "directory", "دایرکتوری", "code", "کد", "کدها", "edit", "ویرایش", "refactor",
		"readme", "agents.md", "repo", "repository", "مخزن", "bug", "باگ", "function", "تابع", "پروژه", "project", "script", "اسکریپت"},
	"shell": {"run", "اجرا", "command", "دستور", "terminal", "ترمینال", "shell", "build", "بیلد", "compile", "test", "tests", "تست",
		"install", "نصب", "npm", "pip", "git", "make", "python", "node", "پایتون"},
	"web": {"http", "https", "www", "search", "جستجو", "جست‌وجو", "سرچ", "web", "وب", "site", "website", "سایت", "google", "گوگل",
		"docs", "documentation", "مستندات", "price", "قیمت", "news", "خبر", "اخبار", "url", "link", "لینک", "دیجیکالا", "digikala", "online", "آنلاین"},
	"browser": {"browser", "مرورگر", "chrome", "کروم", "دیجیکالا", "digikala", "login", "لاگین", "click", "کلیک", "screenshot", "اسکرین",
		"اسکرین‌شات", "سفارش", "خرید", "buy", "order"},
	"servers": {"server", "servers", "سرور", "سرورها", "ssh", "vps", "deploy", "دیپلوی", "systemd", "service", "سرویس", "uptime"},
	"admin": {"nginx", "apache", "caddy", "docker", "داکر", "firewall", "فایروال", "ufw", "cron", "کرون", "backup", "بکاپ", "پشتیبان",
		"ssl", "certificate", "certbot", "گواهی", "disk", "دیسک", "apt", "package", "packages", "پکیج", "certs"},
	"pc":     {"my pc", "my computer", "کامپیوترم", "کامپیوتر", "لپ‌تاپ", "لپتاپ", "windows", "ویندوز", "desktop", "دسکتاپ"},
	"memory": {"remember", "یادت", "به خاطر بسپار", "بخاطر بسپار", "forget", "فراموش", "حافظه", "memory", "memories"},
	"github": {"github", "گیت‌هاب", "گیتهاب", "pull request", "commit", "کامیت", "push", "پوش", "publish"},
}

// words splits text into lowercase words (letters, digits, '.', '_').
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || unicode.Is(unicode.Mn, r))
	})
}

// KeywordGroups returns the tool groups a user message mentions.
func KeywordGroups(text string) []string {
	low := strings.ToLower(text)
	ws := words(text)
	var out []string
	for _, g := range groupOrder {
		for _, k := range groupKeywords[g] {
			if keywordIn(k, low, ws) {
				out = append(out, g)
				break
			}
		}
	}
	return out
}

func keywordIn(k, low string, ws []string) bool {
	if strings.ContainsAny(k, " \u200c") {
		return strings.Contains(low, k)
	}
	n := utf8.RuneCountInString(k)
	for _, w := range ws {
		w = strings.TrimSuffix(w, ".")
		if w == k || (n >= 4 && strings.HasPrefix(w, k)) {
			return true
		}
	}
	return false
}

const loadToolsName = "load_tools"

func loadToolsDef(groups []ToolGroup, servers []string) llm.ToolDef {
	var b strings.Builder
	b.WriteString("Load more tools for this chat, then use them in your next step. Groups:")
	names := []string{}
	for _, g := range groups {
		fmt.Fprintf(&b, "\n- %s: %s", g.Name, g.Desc)
		names = append(names, `"`+g.Name+`"`)
	}
	if len(servers) > 0 {
		b.WriteString("\nThe user's servers: " + strings.Join(servers, ", ") + ".")
	}
	return llm.ToolDef{Name: loadToolsName, Description: b.String(),
		Schema: schema(`{"type":"object","properties":{"groups":{"type":"array","items":{"type":"string","enum":[` + strings.Join(names, ",") + `]}}},"required":["groups"]}`)}
}

// selectTools decides which tool definitions this request carries.
func (a *Agent) selectTools(e *runEnv, userText string) (defs []llm.ToolDef, loaded []string) {
	groups := a.toolGroups(e)
	have := map[string]bool{}
	switch e.prefs.Tools {
	case "none":
		return nil, nil
	case "all":
		for _, g := range groups {
			defs = append(defs, g.defs...)
			loaded = append(loaded, g.Name)
		}
		return defs, loaded
	case "groups":
		for _, n := range e.prefs.ToolGroups {
			have[n] = true
		}
	default: // auto
		for _, n := range e.chat.Ctx.Loaded {
			have[n] = true
		}
		if e.run != nil {
			for n := range e.run.loadedGroups() {
				have[n] = true
			}
		}
		for _, n := range KeywordGroups(userText) {
			have[n] = true
		}
		if e.project != nil && (e.project.Workdir != "" || e.project.GitHubRepo != "") {
			have["files"], have["shell"] = true, true
		}
		if e.repo != nil {
			have["github"] = true
		}
	}
	var rest []ToolGroup
	for _, g := range groups {
		if have[g.Name] {
			defs = append(defs, g.defs...)
			loaded = append(loaded, g.Name)
		} else {
			rest = append(rest, g)
		}
	}
	if e.prefs.Tools == "auto" && len(rest) > 0 {
		var names []string
		if !have["servers"] {
			for _, s := range e.servers {
				names = append(names, s.Name)
			}
		}
		defs = append(defs, loadToolsDef(rest, names))
	}
	return defs, loaded
}

// loadTools runs the load_tools meta tool.
func (a *Agent) loadTools(e *runEnv, args map[string]any) (string, error) {
	var want []string
	switch v := args["groups"].(type) {
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				want = append(want, strings.ToLower(strings.TrimSpace(s)))
			}
		}
	case string:
		for _, s := range strings.Split(v, ",") {
			want = append(want, strings.ToLower(strings.TrimSpace(s)))
		}
	}
	avail := map[string]ToolGroup{}
	var names []string
	for _, g := range a.toolGroups(e) {
		avail[g.Name] = g
		names = append(names, g.Name)
	}
	var b strings.Builder
	var got []string
	for _, w := range want {
		g, ok := avail[w]
		if !ok {
			continue
		}
		got = append(got, w)
		fmt.Fprintf(&b, "- %s: %s\n", w, strings.Join(g.Tools, ", "))
	}
	if len(got) == 0 {
		return "", fmt.Errorf("unknown tool group; available: %s", strings.Join(names, ", "))
	}
	if e.run != nil {
		e.run.addLoaded(got...)
	}
	if e.prefs.Sticky {
		if c, err := a.st.GetChat(e.chat.ID); err == nil {
			c.Ctx.Loaded = mergeNames(c.Ctx.Loaded, got)
			_ = a.st.SetChatContext(c.ID, c.Ctx)
		}
	}
	return "Loaded. These tools are available from your next step:\n" + b.String(), nil
}

func mergeNames(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range append(append([]string{}, a...), b...) {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// ---------- memories ----------

var stopWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the and for you your with that this are was have has not but can will what how why who
	use uses using like want need please just about from into they them their there here when then than also only very
	is it to of in on at be do me my we our an or as by if so no yes hi hello thanks
	از به با در که این آن را برای تا یک های ها هم من تو ما شما او است هست بود شد کن کنم کنید کند می نمی رو چی چه
	سلام ممنون مرسی لطفا لطفاً خوبی باشه اما ولی یا هر همه`) {
		stopWords[w] = true
	}
}

func contentWords(s string) []string {
	var out []string
	for _, w := range words(s) {
		w = strings.Trim(w, "._")
		if utf8.RuneCountInString(w) < 3 || stopWords[w] {
			continue
		}
		out = append(out, w)
	}
	return out
}

func stem(w string) string {
	r := []rune(w)
	if len(r) > 5 {
		return string(r[:5])
	}
	return w
}

// SelectMemories returns the active memories to send: none, all, or the
// topN that share the most words with the query (the current message).
func SelectMemories(mems []store.Memory, mode string, topN int, query string) []store.Memory {
	var active []store.Memory
	for _, m := range mems {
		if m.Status == "" {
			active = append(active, m)
		}
	}
	switch mode {
	case "off":
		return nil
	case "all":
		return active
	}
	q := map[string]bool{}
	for _, w := range contentWords(query) {
		q[stem(w)] = true
	}
	if len(q) == 0 {
		return nil
	}
	type scored struct {
		m store.Memory
		s int
	}
	var ss []scored
	for _, m := range active {
		seen := map[string]bool{}
		n := 0
		for _, w := range contentWords(m.Text) {
			st := stem(w)
			if q[st] && !seen[st] {
				seen[st] = true
				n++
			}
		}
		if n > 0 {
			ss = append(ss, scored{m, n})
		}
	}
	sort.SliceStable(ss, func(i, j int) bool { return ss[i].s > ss[j].s })
	if topN <= 0 {
		topN = 5
	}
	var out []store.Memory
	for i := 0; i < len(ss) && i < topN; i++ {
		out = append(out, ss[i].m)
	}
	return out
}

// ---------- key notes (lean history) ----------

var keynotesRe = regexp.MustCompile(`(?is)\s*<keynotes>(.*?)(?:</keynotes>|$)`)

// ExtractKeyNotes removes <keynotes> blocks from a reply and returns the
// visible text and the note lines.
func ExtractKeyNotes(s string) (string, []string) {
	var notes []string
	clean := keynotesRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := keynotesRe.FindStringSubmatch(m)
		for _, l := range strings.Split(sub[1], "\n") {
			l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-*• "))
			if l != "" {
				notes = append(notes, clipStr(l, 300))
			}
		}
		return ""
	})
	return strings.TrimSpace(clean), notes
}

// MaxKeyNotes is how many key-note lines a chat keeps.
const MaxKeyNotes = 20

// MergeKeyNotes appends new lines to the chat's notes, skipping duplicates
// and keeping the newest MaxKeyNotes.
func MergeKeyNotes(old string, add []string) string {
	var lines []string
	seen := map[string]bool{}
	for _, l := range append(strings.Split(old, "\n"), add...) {
		l = strings.TrimSpace(l)
		k := strings.ToLower(l)
		if l == "" || seen[k] {
			continue
		}
		seen[k] = true
		lines = append(lines, l)
	}
	if len(lines) > MaxKeyNotes {
		lines = lines[len(lines)-MaxKeyNotes:]
	}
	return strings.Join(lines, "\n")
}

// leanCut keeps the current turn and the keep exchanges before it. It
// returns the kept messages and whether anything was cut.
func leanCut(msgs []llm.Message, keep int) ([]llm.Message, bool) {
	seen := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" && !msgs[i].Nudge {
			seen++
			if seen == keep+1 {
				return msgs[i:], i > 0
			}
		}
	}
	return msgs, false
}

// ---------- assembling a request ----------

// CtxPart is one piece of a request, as the inspector shows it.
type CtxPart struct {
	Key    string   `json:"key"`
	Label  string   `json:"label"`
	Tokens int      `json:"tokens"`
	Text   string   `json:"text,omitempty"`
	Items  []string `json:"items,omitempty"`
}

func part(key, label, text string, items ...string) CtxPart {
	return CtxPart{Key: key, Label: label, Tokens: EstTokens(text), Text: text, Items: items}
}

// lastUserText is the newest user message of a history.
func lastUserText(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" && !msgs[i].Nudge {
			return msgs[i].Content
		}
	}
	return ""
}

// assemble builds the request for the next model call and its parts.
func (a *Agent) assemble(e *runEnv, noImages bool, draft string) (llm.Request, []CtxPart, error) {
	var history []llm.Message
	var err error
	var trim TrimStats
	cut := false
	if e.prefs.History == "lean" {
		if history, trim, err = a.history(e.chat, e.prefs); err != nil {
			return llm.Request{}, nil, err
		}
		start := 0
		if e.chat.Summary != "" && len(history) > 0 {
			start = 1 // the summary message
		}
		var kept []llm.Message
		kept, cut = leanCut(history[start:], e.prefs.LeanKeep)
		if cut {
			history = sanitize(kept)
		}
	} else if history, trim, err = a.history(e.chat, e.prefs); err != nil {
		return llm.Request{}, nil, err
	}
	if noImages {
		stripImages(history)
	}
	userText := lastUserText(history)
	if draft != "" {
		userText = draft
	}
	tools, loaded := a.selectTools(e, userText)
	parts := a.promptParts(e, loaded, userText)
	var sys strings.Builder
	for _, p := range parts {
		sys.WriteString(p.Text)
	}
	req := llm.Request{Model: e.chat.Model, System: sys.String(), Messages: history, Tools: tools, MaxTokens: e.settings.MaxOutputTokens}

	// tools part, one item per group
	if len(tools) > 0 {
		b, _ := json.Marshal(tools)
		var items []string
		groups := map[string][]string{}
		for _, t := range tools {
			g := groupOf(t.Name)
			if t.Name == loadToolsName {
				g = "load_tools"
			}
			groups[g] = append(groups[g], t.Name)
		}
		for _, g := range append(append([]string{}, groupOrder...), "load_tools") {
			if len(groups[g]) > 0 {
				items = append(items, g+": "+strings.Join(groups[g], ", "))
			}
		}
		parts = append(parts, CtxPart{Key: "tools", Label: fmt.Sprintf("Tool definitions (%d)", len(tools)), Tokens: EstTokens(string(b)), Text: string(b), Items: items})
	}
	// history parts
	var sum, hist, cur, results, nudges strings.Builder
	nHist, nRes, nImg, nNudge := 0, 0, 0, 0
	lastUser := -1
	for i, m := range history {
		if m.Role == "user" && !m.Nudge {
			lastUser = i
		}
	}
	for i, m := range history {
		nImg += len(m.Images)
		switch {
		case i == 0 && m.Role == "user" && strings.HasPrefix(m.Content, "[Summary of the earlier part"):
			sum.WriteString(m.Content)
		case m.Nudge:
			nNudge++
			nudges.WriteString(m.Content + "\n")
		case m.Role == "tool":
			nRes++
			results.WriteString(render(m) + "\n")
		case i == lastUser:
			cur.WriteString(m.Content)
		default:
			nHist++
			hist.WriteString(render(m) + "\n")
		}
	}
	if sum.Len() > 0 {
		parts = append(parts, part("summary", "Chat summary", sum.String()))
	}
	if hist.Len() > 0 {
		label := fmt.Sprintf("Earlier messages (%d)", nHist)
		if cut {
			label += fmt.Sprintf(" — lean: last %d exchanges", e.prefs.LeanKeep)
		}
		parts = append(parts, part("history", label, hist.String()))
	}
	if results.Len() > 0 {
		parts = append(parts, part("tool_results", fmt.Sprintf("Tool calls and results (%d)", nRes), results.String()))
	}
	if nudges.Len() > 0 {
		parts = append(parts, part("nudge", fmt.Sprintf("Auto-continue nudges (%d, hidden)", nNudge), nudges.String()))
	}
	if cur.Len() > 0 {
		parts = append(parts, part("message", "Current message", cur.String()))
	}
	if trim.Snapshots > 0 || trim.ClippedChars > 0 {
		var items []string
		if trim.Snapshots > 0 {
			items = append(items, fmt.Sprintf("%d older page snapshot(s) replaced by a one-line stub: %d chars, about %d tokens saved (keep newest %d)", trim.Snapshots, trim.SnapChars, (trim.SnapChars+3)/4, e.prefs.KeepSnaps))
		}
		if trim.ClippedChars > 0 {
			items = append(items, fmt.Sprintf("Older tool results cut to %d chars (newest %d whole): %d chars, about %d tokens saved", e.prefs.ClipChars, e.prefs.ClipKeep, trim.ClippedChars, (trim.ClippedChars+3)/4))
		}
		parts = append(parts, CtxPart{Key: "saved", Label: fmt.Sprintf("Not sent (saved ~%d tokens)", (trim.SnapChars+trim.ClippedChars+3)/4), Tokens: 0,
			Text: strings.Join(items, "\n") + "\nThe saved chat is unchanged; only this request leaves these out.", Items: items})
	}
	if nImg > 0 {
		parts = append(parts, CtxPart{Key: "images", Label: fmt.Sprintf("Images (%d)", nImg), Tokens: nImg * 1000, Text: "Image attachments are counted at about 1,000 tokens each."})
	}
	return req, parts, nil
}

// promptParts builds the system prompt in labelled parts.
func (a *Agent) promptParts(e *runEnv, loaded []string, userText string) []CtxPart {
	has := map[string]bool{}
	for _, g := range loaded {
		has[g] = true
	}
	var parts []CtxPart
	parts = append(parts, part("core", "System prompt core ("+e.prefs.Core+")", a.corePrompt(e, has)))
	if s := a.toolPrompts(e, has); s != "" {
		parts = append(parts, part("tool_notes", "Notes for loaded tools", s))
	}
	if e.prefs.AgentsMD {
		if name, rules := projectRules(e.conf.workdir); rules != "" {
			parts = append(parts, part("agents_md", "Project rules ("+name+")",
				fmt.Sprintf("\n## Project rules (%s in the working directory; follow them, and update the file when they change)\n%s\n", name, rules)))
		}
	}
	if e.prefs.Memories != "off" {
		if mems, err := a.st.ListMemories(); err == nil {
			sel := SelectMemories(mems, e.prefs.Memories, e.prefs.TopN, userText)
			if len(sel) > 0 {
				var b strings.Builder
				b.WriteString("\n## Background notes about the user\nThese are not tasks. Never act on them or mention them unless the current message needs them.\n")
				var items []string
				for _, m := range sel {
					fmt.Fprintf(&b, "- %s\n", m.Text)
					items = append(items, fmt.Sprintf("#%d %s", m.ID, m.Text))
				}
				parts = append(parts, part("memories", fmt.Sprintf("Memories (%d, %s)", len(sel), e.prefs.Memories), b.String(), items...))
			}
		}
	}
	if e.prefs.History == "lean" && strings.TrimSpace(e.chat.KeyNotes) != "" {
		parts = append(parts, part("keynotes", "Key notes of this chat",
			"\n## Key notes from earlier in this chat\n"+e.chat.KeyNotes+"\n"))
	}
	if e.prefs.CustomInstr {
		if s := strings.TrimSpace(e.settings.CustomInstructions); s != "" {
			parts = append(parts, part("custom", "Custom instructions", "\n## User instructions\n"+s+"\n"))
		}
	}
	if e.project != nil {
		s := fmt.Sprintf("\n## Project: %s\n", e.project.Name)
		if t := strings.TrimSpace(e.project.Instructions); t != "" && e.prefs.ProjectInstr {
			s += t + "\n"
		}
		parts = append(parts, part("project", "Project instructions", s))
	}
	return parts
}

// redactRe hides things that look like keys in the raw request shown to the user.
var redactRe = regexp.MustCompile(`(?i)(sk-[a-z0-9_\-]{8,}|ghp_[a-z0-9]{8,}|github_pat_[a-z0-9_]{8,}|AIza[0-9a-z_\-]{20,}|xox[bp]-[a-z0-9\-]{8,}|("(?:api_?key|authorization|password|token|secret)"\s*:\s*)"[^"]*")`)

// RedactJSON hides secrets in a raw request body.
func RedactJSON(s string) string {
	return redactRe.ReplaceAllStringFunc(s, func(m string) string {
		if i := strings.Index(m, ":"); i > 0 && strings.HasPrefix(m, `"`) {
			return m[:i+1] + ` "[redacted]"`
		}
		return "[redacted]"
	})
}

// ctxRecord is what the inspector stores for one request.
type ctxRecord struct {
	Model        string    `json:"model"`
	Parts        []CtxPart `json:"parts"`
	EstTotal     int       `json:"est_total"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	CacheRead    int       `json:"cache_read,omitempty"`
	Cost         float64   `json:"cost"`
	Priced       bool      `json:"priced"`
	Prefs        Prefs     `json:"prefs"`
	Raw          string    `json:"raw_request"`
	RawTruncated bool      `json:"raw_truncated,omitempty"`
}

func estTotal(parts []CtxPart) int {
	n := 0
	for _, p := range parts {
		n += p.Tokens
	}
	return n
}

// recordRequest stores the inspector record of one model call.
func (a *Agent) recordRequest(chatID, msgID int64, e *runEnv, parts []CtxPart, resp *llm.Response, cost float64) {
	rec := ctxRecord{Model: e.chat.Model, EstTotal: estTotal(parts), Cost: cost, Priced: e.priced, Prefs: e.prefs}
	if resp != nil {
		rec.InputTokens, rec.OutputTokens, rec.CacheRead = resp.Usage.InputTokens, resp.Usage.OutputTokens, resp.Usage.CacheRead
		rec.Raw = RedactJSON(string(resp.RawRequest))
	}
	const partCap, rawCap = 40 << 10, 150 << 10
	for _, p := range parts {
		if len(p.Text) > partCap {
			p.Text = p.Text[:partCap] + "\n…[cut in the inspector; sent in full]"
		}
		rec.Parts = append(rec.Parts, p)
	}
	if len(rec.Raw) > rawCap {
		rec.Raw, rec.RawTruncated = rec.Raw[:rawCap], true
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_, _ = a.st.AddCtxRecord(chatID, msgID, b)
}

// Preview is the estimate of the next request of a chat.
type Preview struct {
	Prefs  Prefs       `json:"prefs"`
	Parts  []CtxPart   `json:"parts"`
	Total  int         `json:"total"`
	Groups []ToolGroup `json:"groups"`
	Budget int         `json:"budget"` // the context budget in effect (tokens)
}

// PreviewContext estimates what the next request of a chat would send for
// the message text ("" = the chat as it is).
func (a *Agent) PreviewContext(chatID int64, text string) (Preview, error) {
	e, err := a.env(chatID)
	if err != nil {
		return Preview{}, err
	}
	_, parts, err := a.assemble(e, false, text)
	if err != nil {
		return Preview{}, err
	}
	if text != "" {
		parts = append(parts, part("draft", "Your draft message", text))
	}
	return Preview{Prefs: e.prefs, Parts: parts, Total: estTotal(parts), Groups: a.toolGroups(e), Budget: e.price.Context}, nil
}

// PreviewDefault estimates what the first message of a new chat sends under
// the given settings (Settings > Context table, updated as the user edits).
func (a *Agent) PreviewDefault(set store.Settings, text string) (Preview, error) {
	e, err := a.envWith(store.Chat{}, set)
	if err != nil {
		return Preview{}, err
	}
	if text == "" {
		text = "Hello, can you check the disk space on my server?"
	}
	_, parts, err := a.assemble(e, false, text)
	if err != nil {
		return Preview{}, err
	}
	parts = append(parts, part("draft", "Your message (example)", text))
	return Preview{Prefs: e.prefs, Parts: parts, Total: estTotal(parts), Groups: a.toolGroups(e), Budget: e.price.Context}, nil
}
