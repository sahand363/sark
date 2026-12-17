package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/provprice"
	"github.com/sahand363/sark/internal/store"
)

func TestIsSafeCommand(t *testing.T) {
	safe := []string{"ls -la", "git status", "cat a.go | grep foo", "find . -name '*.go'", "git log --oneline && git diff", "ls 2>/dev/null", "go vet ./..."}
	unsafe := []string{"rm -rf /", "echo hi > f", "find . -delete", "git push", "ls; rm x", "cat $(whoami)", "sudo ls", "FOO=1 ls", "ls & rm x", "git branch -D main", "sed -i s/a/b/ f", "awk 'BEGIN{system(\"id\")}'", "curl http://x"}
	for _, c := range safe {
		if !IsSafeCommand(c) {
			t.Errorf("expected safe: %q", c)
		}
	}
	for _, c := range unsafe {
		if IsSafeCommand(c) {
			t.Errorf("expected unsafe: %q", c)
		}
	}
}

func TestConfine(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "ws")
	outside := filepath.Join(root, "secret")
	os.MkdirAll(allowed, 0o755)
	os.MkdirAll(outside, 0o755)
	os.Symlink(outside, filepath.Join(allowed, "link"))
	c := newConfine([]string{allowed}, "")
	if _, err := c.resolve("a/b.txt"); err != nil {
		t.Errorf("relative inside: %v", err)
	}
	for _, p := range []string{"../secret/x", outside, "link/x", "/etc/passwd", allowed + "2/x"} {
		if _, err := c.resolve(p); err == nil {
			t.Errorf("expected escape to be blocked: %q", p)
		}
	}
	if _, err := newConfine(nil, "").resolve("/tmp"); err == nil {
		t.Error("no allowed dirs must deny")
	}
}

func TestSanitize(t *testing.T) {
	in := []llm.Message{
		{Role: "tool", ToolCallID: "orphan"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "shell"}, {ID: "b", Name: "shell"}}},
		{Role: "tool", ToolCallID: "a", Content: "ok"},
		{Role: "user", Content: "next"},
	}
	out := sanitize(in)
	if len(out) != 5 || out[0].Role != "user" || out[3].ToolCallID != "b" || !out[3].IsError || out[4].Content != "next" {
		t.Fatalf("unexpected: %+v", out)
	}
}

func TestLookupPrice(t *testing.T) {
	p := store.DefaultPricing()
	if v, ok := LookupPrice(p, "anthropic/claude-sonnet-4-5"); !ok || v.Input != 3 {
		t.Errorf("sonnet: %v %v", v, ok)
	}
	if v, ok := LookupPrice(p, "gpt-4o-mini-2024"); !ok || v.Input != 0.15 {
		t.Errorf("4o-mini longest prefix: %v", v)
	}
	if _, ok := LookupPrice(p, "llama3:8b"); ok {
		t.Error("unexpected price for llama")
	}
}

func TestResolvePriceProviderList(t *testing.T) {
	l, err := provprice.Parse([]byte(`{"fx_toman_per_usd":294000,"data":[
{"id":"gpt-4o","context_window":0,"usd_per_1m":{"input":1,"output":4}},
{"id":"glm-5.3-flash","context_window":1048576,"usd_per_1m":{"input":0.075543,"output":0.279788,"cached_input":0.016788},"busy_max_usd_per_1m":{"input":0.13,"output":0.5}},
{"id":"my-model","context_window":32000,"usd_per_1m":{"input":9,"output":9}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	pricing := store.DefaultPricing()
	pricing["my-model"] = store.Price{Input: 0.5, Output: 1, Context: 64000}
	// list beats the pricing table, even an untouched built-in exact entry; context from the list or the table
	pr, from, ok := ResolvePrice(pricing, l, "gpt-4o")
	if !ok || from != PriceURL || pr.Input != 1 || pr.Output != 4 || pr.Context != 128000 {
		t.Fatalf("gpt-4o: %+v %s", pr, from)
	}
	// normal (not peak) price and the real window
	pr, from, _ = ResolvePrice(pricing, l, "glm-5.3-flash")
	if from != PriceURL || pr.Input != 0.075543 || pr.Context != 1048576 || pr.Cached != 0.016788 {
		t.Fatalf("glm: %+v %s", pr, from)
	}
	// the user's own exact entry wins over everything
	pr, from, _ = ResolvePrice(pricing, l, "my-model")
	if from != PriceManual || pr.Input != 0.5 {
		t.Fatalf("manual: %+v %s", pr, from)
	}
	// a changed built-in entry counts as the user's
	pricing["gpt-4o"] = store.Price{Input: 3, Output: 12, Context: 128000}
	if pr, from, _ = ResolvePrice(pricing, l, "gpt-4o"); from != PriceManual || pr.Input != 3 {
		t.Fatalf("edited default: %+v %s", pr, from)
	}
	// not in the list: pricing table prefix
	if pr, from, _ = ResolvePrice(pricing, l, "claude-sonnet-4-5"); from != PriceTable || pr.Input != 3 {
		t.Fatalf("table: %+v %s", pr, from)
	}
	// no list at all
	if _, from, _ = ResolvePrice(pricing, nil, "glm-5.3-flash"); from != "" {
		t.Fatalf("nil list: %s", from)
	}
	// cost uses the list price
	if c := Cost(pr, llm.Usage{InputTokens: 1e6, OutputTokens: 1e6}); c != 18 {
		t.Fatalf("cost %v", c)
	}
}
