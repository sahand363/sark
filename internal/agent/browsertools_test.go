package agent

import (
	"strings"
	"testing"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

func TestBrowserUsePickAndPrompt(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := New(st, nil)
	defer a.Browsers.CloseAll()

	if _, err := a.pickBrowser("pc", nil); err == nil || !strings.Contains(err.Error(), "no PC is paired") {
		t.Fatalf("no devices: %v", err)
	}
	d1 := store.Device{Name: "Home PC", Kind: devices.KindChrome, TokenHash: "a"}
	d2 := store.Device{Name: "Office", Kind: devices.KindChrome, TokenHash: "b"}
	_ = st.AddDevice(&d1)
	if tg, err := a.pickBrowser("my PC", []store.Device{d1}); err != nil || tg.Device != d1.ID {
		t.Fatalf("single device: %v %v", tg, err)
	}
	_ = st.AddDevice(&d2)
	both := []store.Device{d1, d2}
	if _, err := a.pickBrowser("pc", both); err == nil || !strings.Contains(err.Error(), "which PC") {
		t.Fatalf("ambiguous: %v", err)
	}
	if tg, err := a.pickBrowser("office", both); err != nil || tg.Device != d2.ID {
		t.Fatalf("by name: %v %v", tg, err)
	}
	if tg, err := a.pickBrowser("server", both); err != nil || tg.Device != 0 {
		t.Fatalf("server: %v %v", tg, err)
	}

	set, _ := st.GetSettings()
	e := &runEnv{chat: store.Chat{ID: 5, Title: "x"}, settings: set}
	p := a.browserPrompt(e)
	if !strings.Contains(p, `"Home PC" (offline)`) || !strings.Contains(p, "never continue on the server browser silently") {
		t.Fatalf("prompt:\n%s", p)
	}
	names := map[string]bool{}
	for _, d := range BrowserToolDefs() {
		names[d.Name] = true
	}
	for _, n := range []string{"browser_use", "browser_snapshot", "browser_click", "browser_type", "browser_select", "browser_press", "browser_hover", "browser_navigate", "browser_tabs", "browser_wait"} {
		if !names[n] || !sessionToolNames[n] {
			t.Errorf("missing tool %s", n)
		}
	}
	// typing into a field that is not a known password ref needs no approval
	if a.browserNeedsApproval(e, "browser_type", map[string]any{"ref": "e1"}) {
		t.Error("approval for an unknown ref")
	}
	if a.needsApproval(e, llm.ToolCall{Name: "browser_click"}, map[string]any{"ref": "e1"}) {
		t.Error("click needs approval")
	}
}
