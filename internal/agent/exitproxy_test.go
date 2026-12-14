package agent

import (
	"strings"
	"testing"
)

func TestWebToolDefsVia(t *testing.T) {
	for _, d := range WebToolDefs(true, false) {
		if strings.Contains(string(d.Schema), `"via"`) {
			t.Fatalf("%s has via without a proxy", d.Name)
		}
	}
	defs := WebToolDefs(true, true)
	if len(defs) != 5 {
		t.Fatalf("want 5 web tools, got %d", len(defs))
	}
	for _, d := range defs {
		s := string(d.Schema)
		if !strings.Contains(s, `"via"`) || !strings.Contains(s, `"proxy"`) || !strings.Contains(s, `"direct"`) || (!strings.Contains(s, `"required"`) && d.Name != "browser_screenshot") {
			t.Fatalf("%s schema: %s", d.Name, s)
		}
	}
}
