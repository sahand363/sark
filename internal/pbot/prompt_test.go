package pbot

import (
	"strings"
	"testing"
)

func TestSystemPromptKeepsPrivateSamplesFromPublic(t *testing.T) {
	cfg := Defaults()
	cfg.OwnerName = "Sahand"
	cfg.Samples = "Sahand: my bank PIN is SECRET-SAMPLE"
	cfg.PublicSamples = "Sahand: سلام رفیق PUBLIC-SAMPLE"
	own := []string{"OWNER-LINE about a private plan"}

	pub := SystemPrompt(cfg, "stranger", false, own, nil)
	if strings.Contains(pub, "SECRET-SAMPLE") || strings.Contains(pub, "OWNER-LINE") {
		t.Fatal("private samples leaked into a public user's prompt")
	}
	if !strings.Contains(pub, "PUBLIC-SAMPLE") {
		t.Fatal("approved public samples missing from the public prompt")
	}

	mine := SystemPrompt(cfg, "", true, own, nil)
	if !strings.Contains(mine, "SECRET-SAMPLE") || !strings.Contains(mine, "OWNER-LINE") || !strings.Contains(mine, "PUBLIC-SAMPLE") {
		t.Fatal("the owner's own chat should use every sample")
	}

	cfg.SamplesPublic = true // explicit opt-in
	if p := SystemPrompt(cfg, "stranger", false, own, nil); !strings.Contains(p, "SECRET-SAMPLE") || !strings.Contains(p, "OWNER-LINE") {
		t.Fatal("opt-in should send private samples to everyone")
	}
}

func TestPromptCapsAndSections(t *testing.T) {
	cfg := Defaults()
	cfg.OwnerName = "Sahand"
	cfg.PublicSamples = strings.Repeat("Sahand: آره بابا حتماً 😄\n", 3000) // ~75k chars
	cfg.Samples = strings.Repeat("Ali: hi\nSahand: سلام داداش\n", 3000)
	own := []string{"line one", "line two"}
	secs := PromptSections(cfg, "x", true, own, nil)
	byKey := map[string]Section{}
	for _, s := range secs {
		byKey[s.Key] = s
	}
	if s := byKey["public"]; len([]rune(s.Text)) > DefaultPublicMax+200 || s.Full < 70000 {
		t.Fatalf("public cap: %d chars, full %d", len([]rune(s.Text)), s.Full)
	}
	if s := byKey["private"]; len([]rune(s.Text)) > DefaultPrivateMax+200 {
		t.Fatalf("private cap: %d", len([]rune(s.Text)))
	}
	cfg.PrivateMaxChars = -1
	for _, s := range PromptSections(cfg, "x", true, own, nil) {
		if s.Key == "private" {
			t.Fatal("-1 must send no private samples")
		}
	}
	// token numbers for the report: v0.4.2 caps vs the new defaults
	old := cfg
	old.PublicMaxChars, old.PrivateMaxChars, old.OwnMaxChars = 40000, 40000, 12000
	tot := func(c Config, owner bool) (n int) {
		for _, s := range PromptSections(c, "x", owner, own, nil) {
			n += s.Tokens
		}
		return n
	}
	t.Logf("persona system prompt tokens: stranger %d -> %d, owner %d -> %d", tot(old, false), tot(Defaults2(cfg), false), tot(old, true), tot(Defaults2(cfg), true))
}

// Defaults2 is cfg with the default caps.
func Defaults2(c Config) Config {
	c.PublicMaxChars, c.PrivateMaxChars, c.OwnMaxChars = 0, 0, 0
	return c
}

func TestFilterSuggestion(t *testing.T) {
	names := []string{"Sahand", "Ali", "reza_k"}
	for line, bad := range map[string]bool{
		"آره بابا حتماً 😄":        false,
		"ok bro, chill":           false,
		"call me at 0912":         true,
		"ساعت ۵ بیا":              true,
		"see https://x.com":       true,
		"ping @someone":           true,
		"tell Ali I said hi":      true,
		"علی گفت":                 false, // Persian name not in the list: the model is asked to avoid names; the list catches known ones
		"Sahand is here":          true,
		"t.me/xyz":                true,
		strings.Repeat("a", 200):  true,
		"Alignment matters to me": false, // "Ali" only as a whole word
	} {
		if got := FilterSuggestion(line, names) != ""; got != bad {
			t.Errorf("FilterSuggestion(%q) rejected=%v, want %v", line, got, bad)
		}
	}
}

func TestParseSuggestions(t *testing.T) {
	got := parseSuggestions("here:\n```json\n[{\"line\":\"آره بابا\",\"source\":\"آره بابا حتماً\"}]\n```")
	if len(got) != 1 || got[0].Line != "آره بابا" {
		t.Fatalf("%+v", got)
	}
}
