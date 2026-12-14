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
