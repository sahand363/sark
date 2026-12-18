package browser

import (
	"strings"
	"testing"

	"github.com/sahand363/sark/internal/store"
)

func page(url string, body string) string {
	return "Page URL: " + url + "\nPage title: T\nPage snapshot (use the [ref=…] values):\n" + body
}

func TestChangeOnly(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString("- link \"item\" [ref=e" + string(rune('a'+i%26)) + "]\n")
	}
	base := b.String()
	prev := page("https://x", base)
	cur := page("https://x", strings.Replace(base, "- link \"item\" [ref=ea]\n", "- button \"Added\" [ref=ea]\n", 1))
	d, ok := ChangeOnly(prev, cur, 0, 20000)
	if !ok || !strings.Contains(d, "+ - button \"Added\" [ref=ea]") || !strings.Contains(d, "Page changes since the previous snapshot") || len(d) >= len(cur) {
		t.Fatalf("diff: ok=%v %q", ok, d)
	}
	if _, ok := ChangeOnly(prev, page("https://y", base), 0, 20000); ok {
		t.Fatal("URL change must send the whole page")
	}
	if _, ok := ChangeOnly(prev, page("https://x", strings.ToUpper(base)), 0, 20000); ok {
		t.Fatal("a large change must send the whole page")
	}
	if _, ok := ChangeOnly(prev, cur, -1, 20000); ok {
		t.Fatal("-1 turns change lists off")
	}
	if d, ok := ChangeOnly(prev, prev, 0, 20000); !ok || !strings.Contains(d, "none") {
		t.Fatal("no change")
	}
}

func TestSnapLimits(t *testing.T) {
	if a, f := SnapLimits(store.BrowserPrefs{}); a != 20000 || f != 40000 {
		t.Fatal(a, f)
	}
	if a, f := SnapLimits(store.BrowserPrefs{ActionSnapMax: 8000, FullSnapMax: 5000}); a != 8000 || f != 8000 {
		t.Fatal(a, f)
	}
}
