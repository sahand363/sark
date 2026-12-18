package agent

import (
	"regexp"
	"strings"

	"github.com/sahand363/sark/internal/store"
)

// NudgeText is the hidden message sark adds when a model stops mid-task
// without calling a tool (auto-continue).
const NudgeText = "You stopped without calling a tool. If the task isn't finished, call the next tool now; if it is finished, reply with the final answer."

// DefaultNudgeMax is how many nudges one turn may get by default.
const DefaultNudgeMax = 2

// NudgeFor returns the nudge mode (off | auto | always) and the maximum
// nudges per turn for a provider and model: the first matching rule wins,
// then the general setting.
func NudgeFor(n store.NudgeSettings, pid int64, model string) (string, int) {
	mode, mx := n.Mode, n.Max
	for _, r := range n.Rules {
		if (r.ProviderID == 0 || r.ProviderID == pid) && strings.HasPrefix(strings.ToLower(model), strings.ToLower(strings.TrimSpace(r.Model))) {
			if r.Mode != "" {
				mode = r.Mode
			}
			if r.Max != 0 {
				mx = r.Max
			}
			break
		}
	}
	if mode == "" {
		mode = "auto"
	}
	if mx == 0 {
		mx = DefaultNudgeMax
	}
	if mode == "off" || mx < 0 {
		return "off", 0
	}
	return mode, mx
}

// ShouldNudge reports whether a reply without tool calls, in a turn that
// already used tools, should get a nudge.
func ShouldNudge(mode, reply string) bool {
	switch mode {
	case "always":
		return true
	case "auto":
		return LooksUnfinished(reply)
	}
	return false
}

var (
	enNext = regexp.MustCompile(`(?i)\b(now i'?ll|now i will|now let me|now let's|next,? i'?ll|next,? i will|next,? let me|let me (now )?(check|run|look|open|try|fix|update|create|write|edit|test|build|search|read|see|start|install|verify|add)|i'?ll now|i will now|i'?m going to|i am going to|next step|then i'?ll|let'?s (now )?(check|run|look|open|try|fix|update|create|write|edit|test|build|start))\b`)
	faNext = regexp.MustCompile(`(حالا|الان|اکنون|سپس|بعد(ش)?|در ادامه|قدم بعد|مرحله(ٔ| ی)? بعد|بذار(ید)?|اجازه بده)`)
	faVerb = regexp.MustCompile(`(می[\x{200c} ]?\S+(م|یم)|خواهم|بزنم|بکنم|بسازم|ببینم|بخونم|بررسی کنم)([\s.:!…،]|$)`)
	// lines that sound finished even when they mention a next step
	enDone = regexp.MustCompile(`(?i)\b(done|finished|completed|all set|let me know|if you (want|need|like))\b`)
)

// LooksUnfinished guesses, without asking a model, whether a reply announces
// a next step instead of finishing: empty text, a trailing colon, or a
// future-tense "now I'll …" (English or Persian) in its last sentence.
func LooksUnfinished(reply string) bool {
	t := strings.TrimSpace(reply)
	if t == "" || t == "_[no output]_" {
		return true
	}
	if strings.HasSuffix(t, ":") || strings.HasSuffix(t, "：") || strings.HasSuffix(t, "...") || strings.HasSuffix(t, "…") {
		return true
	}
	last := lastSentence(t)
	if enDone.MatchString(last) {
		return false
	}
	if enNext.MatchString(last) {
		return true
	}
	return faNext.MatchString(last) && faVerb.MatchString(last)
}

// lastSentence is the last non-empty line of s, at most 240 characters.
func lastSentence(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			if r := []rune(l); len(r) > 240 {
				l = string(r[len(r)-240:])
			}
			return l
		}
	}
	return ""
}

func tail(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}
