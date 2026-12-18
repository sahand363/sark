package pbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/sahand363/sark/internal/agent"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

const (
	kSuggest     = "pb_suggestions"  // JSON []Suggestion waiting for Keep / Discard
	kSuggestRun  = "pb_suggest_run"  // JSON SuggestRun of the last run
	kSuggestSeen = "pb_suggest_seen" // owner messages since the last automatic run
)

// Suggestion is one proposed public example line.
type Suggestion struct {
	ID     int64  `json:"id"`
	Line   string `json:"line"`
	Source string `json:"source"` // the owner's line it came from
}

// SuggestRun records what the last suggestion request sent and cost.
type SuggestRun struct {
	At        int64   `json:"at"`
	Model     string  `json:"model"`
	SentChars int     `json:"sent_chars"`
	EstTokens int     `json:"est_tokens"`
	TokensIn  int     `json:"tokens_in"`
	TokensOut int     `json:"tokens_out"`
	Cost      float64 `json:"cost"`
	Proposed  int     `json:"proposed"`
	Rejected  int     `json:"rejected"`
	Request   string  `json:"request"`
}

const suggestSystem = `You pick example lines for a chat bot that imitates how one person writes.
From the person's messages below, choose up to 15 short lines (or parts of lines, 2-15 words) that show their writing style: slang, word forms, spelling habits, punctuation, emoji, tone.
Never pick a line that contains a private fact, a name of a person or place, a number, a date, an address, a link, a username, a phone or an email.
Copy each line exactly as written. Answer only JSON: [{"line":"…","source":"the whole message it came from, copied exactly"}]`

var (
	reDigit = regexp.MustCompile(`[0-9\x{06F0}-\x{06F9}\x{0660}-\x{0669}]`)
	reLink  = regexp.MustCompile(`(?i)(https?://|www\.|t\.me/|\.(com|ir|org|net|io|me)\b|@)`)
)

// FilterSuggestion says why a proposed line must be rejected ("" = keep):
// digits, @ or links, a known name, or too long/short.
func FilterSuggestion(line string, names []string) string {
	l := strings.TrimSpace(line)
	n := len([]rune(l))
	switch {
	case n < 2:
		return "empty"
	case n > 160:
		return "too long"
	case reDigit.MatchString(l):
		return "has a number"
	case reLink.MatchString(l):
		return "has a link or @"
	}
	low := strings.ToLower(l)
	for _, nm := range names {
		nm = strings.ToLower(strings.TrimSpace(nm))
		if len([]rune(nm)) < 2 {
			continue
		}
		if containsWord(low, nm) {
			return "has a name: " + nm
		}
	}
	return ""
}

// containsWord finds w in s as a whole word (letters on neither side).
func containsWord(s, w string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], w)
		if j < 0 {
			return false
		}
		j += i
		before, after := ' ', ' '
		if j > 0 {
			before = lastRune(s[:j])
		}
		if e := j + len(w); e < len(s) {
			after = []rune(s[e:])[0]
		}
		if !unicode.IsLetter(before) && !unicode.IsLetter(after) {
			return true
		}
		i = j + len(w)
	}
}

func lastRune(s string) rune {
	r := []rune(s)
	return r[len(r)-1]
}

// knownNames are names that must not appear in public lines: the owner's,
// everyone who talked to the bot, and the speakers of the pasted samples.
func (b *Bot) knownNames(cfg Config) []string {
	names := []string{cfg.OwnerName}
	if us, err := b.st.PBUsers(); err == nil {
		for _, u := range us {
			names = append(names, strings.Fields(u.Name)...)
			names = append(names, u.Username)
		}
	}
	for _, l := range strings.Split(cfg.Samples, "\n") {
		if i := strings.Index(l, ":"); i > 0 && i < 30 {
			names = append(names, strings.Fields(l[:i])...)
		}
	}
	return names
}

// suggestSource is the owner's text a suggestion request reads.
func (b *Bot) suggestSource(cfg Config) string {
	cfg = cfg.norm()
	own, _ := b.st.PBOwnerLines(cfg.SuggestMaxChars)
	var src strings.Builder
	for _, l := range own {
		if strings.HasPrefix(l, "(after bot said") || strings.HasPrefix(l, "[") {
			continue
		}
		src.WriteString(strings.ReplaceAll(l, "\n", " / ") + "\n")
	}
	if cfg.SuggestFromSamples && strings.TrimSpace(cfg.OwnerName) != "" {
		pre := strings.TrimSpace(cfg.OwnerName) + ":"
		var lines []string
		for _, l := range strings.Split(cfg.Samples, "\n") {
			if t := strings.TrimSpace(l); strings.HasPrefix(t, pre) {
				lines = append(lines, strings.TrimSpace(strings.TrimPrefix(t, pre)))
			}
		}
		src.WriteString(lastChars(strings.Join(lines, "\n"), cfg.SuggestMaxChars))
	}
	return lastChars(src.String(), cfg.SuggestMaxChars)
}

// Suggestions returns the lines waiting for Keep / Discard and the last run.
func (b *Bot) Suggestions() ([]Suggestion, SuggestRun) {
	var list []Suggestion
	var run SuggestRun
	if v, _ := b.st.GetKV(kSuggest); v != "" {
		_ = json.Unmarshal([]byte(v), &list)
	}
	if v, _ := b.st.GetKV(kSuggestRun); v != "" {
		_ = json.Unmarshal([]byte(v), &run)
	}
	return list, run
}

func (b *Bot) saveSuggestions(list []Suggestion) {
	raw, _ := json.Marshal(list)
	_ = b.st.SetKV(kSuggest, string(raw))
}

// DecideSuggestion keeps (adds to the public example lines) or discards one.
func (b *Bot) DecideSuggestion(id int64, keep bool) error {
	list, _ := b.Suggestions()
	var rest []Suggestion
	var hit *Suggestion
	for i := range list {
		if list[i].ID == id {
			hit = &list[i]
			continue
		}
		rest = append(rest, list[i])
	}
	if hit == nil {
		return errors.New("suggestion not found")
	}
	if keep {
		cfg := b.Config()
		pre := ""
		if o := strings.TrimSpace(cfg.OwnerName); o != "" {
			pre = o + ": "
		}
		cfg.PublicSamples = strings.TrimRight(cfg.PublicSamples, "\n")
		if cfg.PublicSamples != "" {
			cfg.PublicSamples += "\n"
		}
		cfg.PublicSamples += pre + hit.Line
		raw, _ := json.Marshal(cfg)
		if err := b.st.SetKV(kConfig, string(raw)); err != nil {
			return err
		}
	}
	b.saveSuggestions(rest)
	return nil
}

// Suggest asks a model for new style lines and stores the ones that pass
// the filter.
func (b *Bot) Suggest(ctx context.Context) (SuggestRun, error) {
	cfg := b.Config().norm()
	run := SuggestRun{At: time.Now().Unix()}
	src := b.suggestSource(cfg)
	if strings.TrimSpace(src) == "" {
		return run, errors.New("nothing to learn from yet: chat with the bot yourself (tick “This is me”), or allow the private conversations")
	}
	settings, err := b.st.GetSettings()
	if err != nil {
		return run, err
	}
	pid, model := cfg.SuggestProviderID, cfg.SuggestModel
	if pid == 0 {
		pid = cfg.ProviderID
		if model == "" {
			model = cfg.Model
		}
	}
	if pid == 0 {
		pid = settings.DefaultProviderID
	}
	prov, err := b.st.GetProvider(pid)
	if err != nil {
		return run, errors.New("no provider chosen for suggestions")
	}
	if model == "" {
		model = prov.DefaultModel
	}
	if model == "" {
		model = settings.DefaultModel
	}
	key, err := b.box.Decrypt(prov.APIKeyEnc)
	if err != nil {
		return run, err
	}
	user := "Their messages:\n" + src
	run.Model, run.SentChars, run.EstTokens, run.Request = model, len([]rune(user)), agent.EstTokens(suggestSystem)+agent.EstTokens(user), user
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	resp, err := llm.Stream(cctx, llm.ProviderConfig{Kind: prov.Kind, BaseURL: prov.BaseURL, APIKey: key},
		llm.Request{Model: model, System: suggestSystem, Messages: []llm.Message{{Role: "user", Content: user}}, MaxTokens: 1200}, nil)
	if err != nil {
		return run, err
	}
	price, _ := agent.LookupPrice(settings.Pricing, model)
	run.TokensIn, run.TokensOut, run.Cost = resp.Usage.InputTokens, resp.Usage.OutputTokens, agent.Cost(price, resp.Usage)
	props := parseSuggestions(resp.Message.Content)
	list, _ := b.Suggestions()
	have := map[string]bool{}
	for _, l := range strings.Split(cfg.PublicSamples, "\n") {
		have[normLine(l, cfg.OwnerName)] = true
	}
	for _, s := range list {
		have[normLine(s.Line, "")] = true
	}
	names := b.knownNames(cfg)
	next := time.Now().UnixNano()
	for _, p := range props {
		run.Proposed++
		k := normLine(p.Line, "")
		if FilterSuggestion(p.Line, names) != "" || have[k] {
			run.Rejected++
			continue
		}
		if p.Source == "" || !strings.Contains(src, p.Source) {
			// keep only lines that really appear in what was sent
			if !strings.Contains(src, strings.TrimSpace(p.Line)) {
				run.Rejected++
				continue
			}
			p.Source = sourceLine(src, strings.TrimSpace(p.Line))
		}
		have[k] = true
		next++
		list = append(list, Suggestion{ID: next, Line: strings.TrimSpace(p.Line), Source: p.Source})
	}
	b.saveSuggestions(list)
	raw, _ := json.Marshal(run)
	_ = b.st.SetKV(kSuggestRun, string(raw))
	return run, nil
}

func normLine(l, owner string) string {
	l = strings.TrimSpace(l)
	if owner != "" {
		l = strings.TrimSpace(strings.TrimPrefix(l, strings.TrimSpace(owner)+":"))
	}
	return strings.ToLower(l)
}

func sourceLine(src, part string) string {
	for _, l := range strings.Split(src, "\n") {
		if strings.Contains(l, part) {
			return l
		}
	}
	return part
}

func parseSuggestions(s string) []Suggestion {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "["); i >= 0 {
		if j := strings.LastIndex(s, "]"); j > i {
			s = s[i : j+1]
		}
	}
	var out []Suggestion
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// maybeSuggest runs Suggest in the background after every SuggestEvery
// owner messages.
func (b *Bot) maybeSuggest(cfg Config) {
	if cfg.SuggestEvery <= 0 {
		return
	}
	v, _ := b.st.GetKV(kSuggestSeen)
	var n int
	fmt.Sscan(v, &n)
	n++
	if n < cfg.SuggestEvery {
		_ = b.st.SetKV(kSuggestSeen, fmt.Sprint(n))
		return
	}
	_ = b.st.SetKV(kSuggestSeen, "0")
	go func() {
		if _, err := b.Suggest(context.Background()); err != nil {
			b.setErr("suggest lines: " + err.Error())
		}
	}()
}

// PreviewSide is the request one kind of person would get.
type PreviewSide struct {
	Who      string    `json:"who"`
	Sections []Section `json:"sections"`
	History  Section   `json:"history"`
	Total    int       `json:"total"`
	MaxOut   int       `json:"max_out"`
	Tools    int       `json:"tools_tokens"`
}

// Preview shows exactly what the next message of a stranger and of the
// owner would send, section by section, with the caps of cfg.
func (b *Bot) Preview(cfg Config) []PreviewSide {
	cfg = cfg.norm()
	stk := b.ownStickers()
	if !cfg.Stickers {
		stk = nil
	}
	own, _ := b.st.PBOwnerLines(cfg.OwnMaxChars)
	var ownerID, otherID int64
	var otherName string
	if us, err := b.st.PBUsers(); err == nil {
		for _, u := range us {
			if u.IsOwner && ownerID == 0 {
				ownerID = u.TgID
			} else if !u.IsOwner && otherID == 0 {
				otherID, otherName = u.TgID, u.Name
			}
		}
	}
	toolTok := 0
	if cfg.WebSearch {
		raw, _ := json.Marshal(tools)
		toolTok = agent.EstTokens(string(raw))
	}
	side := func(who string, uid int64, name string, isOwner bool) PreviewSide {
		p := PreviewSide{Who: who, Sections: PromptSections(cfg, name, isOwner, own, stk), MaxOut: cfg.MaxOutTokens, Tools: toolTok}
		var hist []store.PBMessage
		if uid != 0 {
			hist, _ = b.st.PBHistory(uid, cfg.HistoryMsgs)
		}
		var hb strings.Builder
		for _, m := range historyMessages(hist) {
			hb.WriteString(m.Role + ": " + m.Content + "\n")
		}
		label := fmt.Sprintf("History (last %d messages of this person)", cfg.HistoryMsgs)
		if uid == 0 {
			label += " — nobody yet; shown empty"
		}
		p.History = Section{Key: "history", Label: label, Text: hb.String(), Tokens: agent.EstTokens(hb.String())}
		p.Total = p.History.Tokens + toolTok
		for _, s := range p.Sections {
			p.Total += s.Tokens
		}
		return p
	}
	if otherName == "" {
		otherName = "stranger"
	}
	return []PreviewSide{side("A stranger ("+otherName+")", otherID, otherName, false), side("You (the owner)", ownerID, "", true)}
}
