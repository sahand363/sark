package browser

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/webtool"
)

func TestPageFnsCopiesMatch(t *testing.T) {
	ext, err := os.ReadFile("../../extension/page-fns.js")
	if err != nil {
		t.Fatal(err)
	}
	if string(ext) != PageFnsSource() {
		t.Fatal("extension/page-fns.js and internal/browser/page-fns.js differ; copy one over the other")
	}
	for _, n := range []string{"readyState", "pageInfo", "hasText", "isPassword", "selectAll", "setValue", "selectOptions", "scrollBy"} {
		if _, err := pageFn(n); err != nil {
			t.Errorf("missing page function %s", n)
		}
	}
	for n, src := range pageFns {
		if strings.Contains(src, "cookie") || strings.Contains(src, "localStorage") {
			t.Errorf("page function %s touches cookies/storage", n)
		}
	}
}

func TestCheckURL(t *testing.T) {
	deny := []string{"mail.google.com", "bank.ir", "ایران"}
	cases := []struct {
		u      string
		remote bool
		ok     bool
	}{
		{"https://example.com", true, true},
		{"http://example.com/x", true, true},
		{"about:blank", true, true},
		{"chrome://settings", true, false},
		{"chrome-extension://abc/popup.html", true, false},
		{"file:///etc/passwd", true, false},
		{"file:///tmp/x.html", false, true},
		{"javascript:alert(1)", true, false},
		{"data:text/html,hi", true, false},
		{"https://mail.google.com/mail/u/0", true, false},
		{"https://MAIL.google.com", true, false},
		{"https://mail.google.com./", true, false},
		{"https://www.bank.ir/login", true, false},
		{"https://notbank.ir", true, true},
		{"https://mail.google.com", false, true}, // deny list is for the PC
		{"https://xn--mgba3a4f16a/", true, false},
	}
	for _, c := range cases {
		err := CheckURL(c.u, c.remote, deny)
		if (err == nil) != c.ok {
			t.Errorf("CheckURL(%q, remote=%v) = %v, want ok=%v", c.u, c.remote, err, c.ok)
		}
	}
}

func TestParseTargetAndKeys(t *testing.T) {
	for in, want := range map[string]string{"": "server", "server": "server", "device:3": "device:3", "ask": "ask"} {
		got, err := ParseTarget(in)
		if err != nil || got.String() != want {
			t.Errorf("ParseTarget(%q) = %v %v", in, got, err)
		}
	}
	if _, err := ParseTarget("device:x"); err == nil {
		t.Error("device:x accepted")
	}
	for _, k := range []string{"Enter", "a", "Shift+Tab", "Control+a", "F5", "PageDown", "Space", "ش"} {
		if _, _, err := parseKey(k); err != nil {
			t.Errorf("parseKey(%q): %v", k, err)
		}
	}
	if _, _, err := parseKey("Hyper+x"); err == nil {
		t.Error("bad modifier accepted")
	}
}

func TestRenderAX(t *testing.T) {
	raw := `[
 {"nodeId":"1","role":{"value":"RootWebArea"},"name":{"value":"Test"},"childIds":["2","3","6","9"]},
 {"nodeId":"2","parentId":"1","role":{"value":"heading"},"name":{"value":"Welcome"},"properties":[{"name":"level","value":{"value":1}}],"childIds":["20"],"backendDOMNodeId":11},
 {"nodeId":"20","parentId":"2","role":{"value":"StaticText"},"name":{"value":"Welcome"}},
 {"nodeId":"3","parentId":"1","role":{"value":"generic"},"childIds":["4","5"]},
 {"nodeId":"4","parentId":"3","role":{"value":"textbox"},"name":{"value":"Email"},"value":{"value":"a@b.c"},"backendDOMNodeId":14},
 {"nodeId":"5","parentId":"3","role":{"value":"textbox"},"name":{"value":"Password"},"value":{"value":"secret"},"backendDOMNodeId":15},
 {"nodeId":"6","parentId":"1","role":{"value":"button"},"name":{"value":"Sign in"},"childIds":["7"],"backendDOMNodeId":16},
 {"nodeId":"7","parentId":"6","role":{"value":"StaticText"},"name":{"value":"Sign in"}},
 {"nodeId":"9","parentId":"1","ignored":true,"childIds":["10"]},
 {"nodeId":"10","parentId":"9","role":{"value":"checkbox"},"name":{"value":"Remember"},"properties":[{"name":"checked","value":{"value":"true"}}],"backendDOMNodeId":18}
]`
	var nodes []axNode
	if err := json.Unmarshal([]byte(raw), &nodes); err != nil {
		t.Fatal(err)
	}
	refs := map[string]refInfo{}
	n := 0
	text, cut := renderAX(nodes, snapshotOpts{Passwords: map[int64]bool{15: true}, tab: "T",
		refFor: func(int64) string { n++; return "e" + string(rune('0'+n)) },
		onRef:  func(r string, i refInfo) { refs[r] = i }})
	want := `- heading "Welcome" [level=1]
- textbox "Email" [ref=e1]: a@b.c
- textbox "Password" [password] [ref=e2]
- button "Sign in" [ref=e3]
- checkbox "Remember" [checked] [ref=e4]`
	if text != want || cut {
		t.Fatalf("got:\n%s\nwant:\n%s", text, want)
	}
	if strings.Contains(text, "secret") {
		t.Fatal("password value leaked")
	}
	if !refs["e2"].Password || refs["e3"].Backend != 16 {
		t.Fatalf("refs: %+v", refs)
	}
}

const testPage = `<!doctype html><html><head><title>Form test</title></head><body>
<h1>Shop</h1>
<label>Name <input id="name"></label>
<label>Secret <input id="pw" type="password"></label>
<label>Size <select id="size"><option value="s">Small</option><option value="l">Large</option></select></label>
<button id="go" onclick="document.getElementById('out').textContent='Hello '+document.getElementById('name').value+' size '+document.getElementById('size').value">Order</button>
<p id="out">nothing yet</p>
<a href="/two">Second page</a>
<script>setTimeout(function(){var p=document.createElement('p');p.textContent='late text';document.body.appendChild(p)},700)</script>
</body></html>`

func testServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/two" {
			_, _ = w.Write([]byte(`<title>Two</title><h2>Second</h2><a href="/">Back home</a>`))
			return
		}
		_, _ = w.Write([]byte(testPage))
	}))
}

func newManager(t *testing.T) (*Manager, *store.Store) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := devices.NewHub(st)
	m := NewManager(st, hub)
	t.Cleanup(m.CloseAll)
	return m, st
}

// refOf finds the ref of the first snapshot line containing s.
func refOf(t *testing.T, snap, s string) string {
	t.Helper()
	for _, l := range strings.Split(snap, "\n") {
		if strings.Contains(l, s) {
			if i := strings.Index(l, "[ref="); i >= 0 {
				return l[i+5 : i+5+strings.Index(l[i+5:], "]")]
			}
		}
	}
	t.Fatalf("no ref for %q in:\n%s", s, snap)
	return ""
}

func needChromium(t *testing.T) {
	if webtool.Find() == "" {
		t.Skip("no Chromium on this machine")
	}
}

// exercise runs the same flow on any backend.
func exercise(t *testing.T, s *Session, base string) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	env := Env{ChatID: s.chat, ChatTitle: "test"}
	out, err := s.Navigate(ctx, env, base+"/")
	if err != nil {
		if t.Name() == "TestLocalSession" && strings.Contains(err.Error(), ErrChromiumStart.Error()) {
			// The machine has a Chromium binary that cannot start here
			// (a CI image quirk); the flow is still covered by the PC tests.
			t.Skipf("local Chromium could not start on this machine: %v", err)
		}
		t.Fatal(err)
	}
	if !strings.Contains(out, `heading "Shop"`) || !strings.Contains(out, "Form test") {
		t.Fatalf("navigate result:\n%s", out)
	}
	snap, err := s.Snapshot(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, "[password]") {
		t.Errorf("password field not marked:\n%s", snap)
	}
	if !s.m.IsPasswordRef(s.chat, refOf(t, snap, "[password]")) {
		t.Error("IsPasswordRef false for the password field")
	}
	if _, err := s.Type(ctx, env, refOf(t, snap, `textbox "Name"`), "Sahand", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Type(ctx, env, refOf(t, snap, "[password]"), "hunter2", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Select(ctx, env, refOf(t, snap, "combobox"), []string{"Large"}); err != nil {
		t.Fatal(err)
	}
	out, err = s.Click(ctx, env, refOf(t, snap, `button "Order"`), ClickOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Hello Sahand size l") {
		t.Fatalf("click result:\n%s", out)
	}
	if strings.Contains(out, "hunter2") {
		t.Fatal("password text leaked into the snapshot")
	}
	if _, err := s.Wait(ctx, env, 5, "late text", ""); err != nil {
		t.Fatal(err)
	}
	snap, _ = s.Snapshot(ctx, env)
	out, err = s.Click(ctx, env, refOf(t, snap, `link "Second page"`), ClickOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `heading "Second"`) {
		t.Fatalf("link click did not navigate:\n%s", out)
	}
	if _, err := s.Click(ctx, env, refOf(t, snap, `button "Order"`), ClickOpts{}); err == nil {
		t.Error("stale ref worked after navigation")
	}
	out, err = s.Navigate(ctx, env, "back")
	if err != nil || !strings.Contains(out, "Shop") {
		t.Fatalf("back: %v\n%s", err, out)
	}
	if _, err := s.Press(ctx, env, "Tab"); err != nil {
		t.Fatal(err)
	}
	out, err = s.Tabs(ctx, env, "new", "", base+"/two")
	if err != nil || !strings.Contains(out, "Second") {
		t.Fatalf("new tab: %v\n%s", err, out)
	}
	out, err = s.Tabs(ctx, env, "list", "", "")
	if err != nil || strings.Count(out, "] ") < 2 || !strings.Contains(out, "* [") {
		t.Fatalf("tabs list: %v\n%s", err, out)
	}
	if _, err := s.Tabs(ctx, env, "close", "", ""); err != nil {
		t.Fatal(err)
	}
	jpg, _, err := s.Screenshot(ctx, env)
	if err != nil || len(jpg) < 1000 {
		t.Fatalf("screenshot: %v (%d bytes)", err, len(jpg))
	}
}

func TestLocalSession(t *testing.T) {
	needChromium(t)
	srv := testServer()
	defer srv.Close()
	m, _ := newManager(t)
	exercise(t, m.Session(1), srv.URL)
}

func TestAllowedMethodsMatchExtension(t *testing.T) {
	src, err := os.ReadFile("../../extension/policy.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	start := strings.Index(s, "const ALLOWED_METHODS = [")
	end := strings.Index(s[start:], "];")
	if start < 0 || end < 0 {
		t.Fatal("ALLOWED_METHODS not found in policy.js")
	}
	js := map[string]bool{}
	for _, part := range strings.Split(s[start+len("const ALLOWED_METHODS = ["):start+end], ",") {
		if m := strings.Trim(strings.TrimSpace(part), `"`); m != "" {
			js[m] = true
		}
	}
	for m := range AllowedMethods {
		if !js[m] {
			t.Errorf("%s allowed in Go but not in policy.js", m)
		}
	}
	for m := range js {
		if !AllowedMethods[m] {
			t.Errorf("%s allowed in policy.js but not in Go", m)
		}
	}
	for _, bad := range []string{"Network.getCookies", "Network.getAllCookies", "Storage.getCookies", "Runtime.evaluate", "Runtime.callFunctionOn", "Target.createTarget"} {
		if AllowedMethods[bad] {
			t.Errorf("%s must not be allowed", bad)
		}
	}
}
