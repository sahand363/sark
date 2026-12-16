package browser

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// heavyPage is a shop-like page: cards with a link, image, title, price,
// rating and a button, in Persian and English. ~10 DOM nodes per card.
func heavyPage(cards int) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="fa" dir="rtl"><head><meta charset="utf-8"><title>فروشگاه سنگین</title></head><body>`)
	b.WriteString(`<header><nav><a href="/">خانه</a> <input type="search" aria-label="جستجو"> <button aria-expanded="false">دسته‌بندی</button></nav>`)
	b.WriteString(`<form><input name="u" aria-label="user"><input type="password" aria-label="رمز"></form></header><main><h1>گوشی موبایل</h1><div class="grid">`)
	for i := 0; i < cards; i++ {
		fmt.Fprintf(&b, `<div class="card"><a href="/product/dkp-%d/"><img alt="گوشی مدل %d" src="data:,"><h3>گوشی موبایل سامسونگ مدل Galaxy A%d ظرفیت ۱۲۸ گیگابایت</h3></a>`+
			`<div class="price"><span>%d</span><span>تومان</span></div><div class="rate"><span>★ ۴.%d</span><span>(%d)</span></div>`+
			`<button>افزودن به سبد</button><label><input type="checkbox"> مقایسه</label></div>`, i, i, i%90, 1000000+i*1370, i%10, i*7)
	}
	b.WriteString(`</div></main><footer><p>` + strings.Repeat("متن پاورقی بسیار طولانی ", 400) + `</p></footer></body></html>`)
	return b.String()
}

func TestSkipRolesMatchExtension(t *testing.T) {
	src, err := os.ReadFile("../../extension/snapshot.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	i := strings.Index(s, "const SKIP_ROLES = [")
	j := strings.Index(s[i:], "];")
	if i < 0 || j < 0 {
		t.Fatal("SKIP_ROLES not found")
	}
	js := map[string]bool{}
	for _, p := range strings.Split(s[i+len("const SKIP_ROLES = ["):i+j], ",") {
		js[strings.Trim(strings.TrimSpace(p), `"`)] = true
	}
	for r, on := range skipRoles {
		if on != js[r] {
			t.Errorf("skip role %s: Go %v, JS %v", r, on, js[r])
		}
	}
	if len(js) != len(skipRoles) {
		t.Errorf("SKIP_ROLES has %d roles, Go %d", len(js), len(skipRoles))
	}
	for k, want := range map[string]int{"VERSION = ": compactVersion, "NAME_RUNES = ": compactNameRunes, "VALUE_RUNES = ": compactValueRune,
		"MAX_NODES = ": compactMaxNodes, "MAX_BYTES = ": compactMaxBytes, "MAX_PW = ": compactMaxPw} {
		if !strings.Contains(s, k+fmt.Sprint(want)+";") {
			t.Errorf("snapshot.js %s does not match Go (%d)", k, want)
		}
	}
}

// renderBoth renders the raw and the compact tree with the same ref counter.
func renderBoth(nodes []axNode, ct *compactTree, max int) (raw, compact string, rawCut, compCut bool) {
	r := func(ns []axNode, pw map[int64]bool) (string, bool) {
		n := 0
		refs := map[int64]string{}
		return renderAX(ns, snapshotOpts{MaxChars: max, Passwords: pw, tab: "T",
			refFor: func(b int64) string {
				if r, ok := refs[b]; ok {
					return r
				}
				n++
				refs[b] = fmt.Sprintf("e%d", n)
				return refs[b]
			}, onRef: func(string, refInfo) {}})
	}
	raw, rawCut = r(nodes, ct.passwordSet())
	compact, compCut = r(ct.toAX(), ct.passwordSet())
	return
}

func TestCompactRendersTheSame(t *testing.T) {
	raw := `[
 {"nodeId":"1","role":{"value":"RootWebArea"},"name":{"value":"Test","sources":[{"type":"title"}]},"childIds":["2","3","6","9"],"properties":[{"name":"focusable","value":{"type":"booleanOrUndefined","value":true}}],"backendDOMNodeId":1},
 {"nodeId":"2","parentId":"1","role":{"value":"heading"},"name":{"value":"Welcome"},"properties":[{"name":"level","value":{"value":1}}],"childIds":["20"],"backendDOMNodeId":11},
 {"nodeId":"20","parentId":"2","role":{"value":"StaticText"},"name":{"value":"Welcome"},"childIds":["21"]},
 {"nodeId":"21","parentId":"20","role":{"value":"InlineTextBox"},"name":{"value":"Welcome"}},
 {"nodeId":"3","parentId":"1","role":{"value":"generic"},"childIds":["4","5"]},
 {"nodeId":"4","parentId":"3","role":{"value":"textbox"},"name":{"value":"Email"},"value":{"value":"a@b.c"},"backendDOMNodeId":14,"properties":[{"name":"focused","value":{"value":true}},{"name":"focused","value":{"value":false}}]},
 {"nodeId":"5","parentId":"3","role":{"value":"textbox"},"name":{"value":"Password"},"value":{"value":"secret"},"backendDOMNodeId":15},
 {"nodeId":"6","parentId":"1","role":{"value":"link"},"name":{"value":"Sign in"},"childIds":["7"],"backendDOMNodeId":16,"properties":[{"name":"url","value":{"value":"https://x.test/in"}}]},
 {"nodeId":"7","parentId":"6","role":{"value":"StaticText"},"name":{"value":"Sign in"}},
 {"nodeId":"9","parentId":"1","ignored":true,"role":{"value":"none"},"name":{"value":"hidden name"},"childIds":["10","11"],"ignoredReasons":[{"name":"x"}]},
 {"nodeId":"10","parentId":"9","role":{"value":"checkbox"},"name":{"value":"Remember"},"properties":[{"name":"checked","value":{"value":"true"}},{"name":"invalid","value":{"value":"false"}}],"backendDOMNodeId":18},
 {"nodeId":"11","parentId":"9","ignored":true,"role":{"value":"StaticText"},"name":{"value":"ghost"}},
 {"nodeId":"99","parentId":"nope","role":{"value":"button"},"name":{"value":"orphan"}}
]`
	var nodes []axNode
	if err := json.Unmarshal([]byte(raw), &nodes); err != nil {
		t.Fatal(err)
	}
	ct := compactAX(nodes, []int64{15}, 1)
	a, b, _, _ := renderBoth(nodes, ct, 0)
	if a != b {
		t.Fatalf("raw:\n%s\ncompact:\n%s", a, b)
	}
	js, _ := json.Marshal(ct)
	if strings.Contains(string(js), "secret") || strings.Contains(string(js), "sources") || strings.Contains(string(js), "orphan") || strings.Contains(string(js), "hidden name") {
		t.Fatalf("compact keeps too much: %s", js)
	}
	if !strings.Contains(a, "focused") || !strings.Contains(a, "→ https://x.test/in") {
		t.Fatalf("render lost attributes:\n%s", a)
	}
}

type pageTree struct {
	name string
	raw  []byte // {"nodes": [...]}
	pw   []int64
	doc  int64
}

// grabTrees loads pages in the server Chromium and returns their raw trees.
func grabTrees(t *testing.T, pages map[string]string) []pageTree {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(pages[strings.TrimPrefix(r.URL.Path, "/")]))
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	l, err := launchLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	tab, err := l.NewTab(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var out []pageTree
	for _, name := range sortedKeys(pages) {
		if err := l.CDP(ctx, tab.ID, "Page.navigate", map[string]any{"url": srv.URL + "/" + name}, nil); err != nil {
			t.Fatal(err)
		}
		waitReady(ctx, l, tab.ID, 30*time.Second)
		var raw json.RawMessage
		if err := l.CDP(ctx, tab.ID, "Accessibility.getFullAXTree", nil, &raw); err != nil {
			t.Fatal(err)
		}
		ct, err := cdpSnapshot(ctx, l, tab.ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pageTree{name: name, raw: raw, pw: ct.Pw, doc: ct.Doc})
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	for i := range k {
		for j := i + 1; j < len(k); j++ {
			if k[j] < k[i] {
				k[i], k[j] = k[j], k[i]
			}
		}
	}
	return k
}

// TestCompactMatchesExtension runs Go's compactAX and the extension's
// snapshot.js (in node) on the same real trees and wants the same result,
// and checks the outline from the compact tree equals the one from the raw.
func TestCompactMatchesExtension(t *testing.T) {
	needChromium(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	trees := grabTrees(t, map[string]string{"form": testPage, "heavy": heavyPage(2000), "huge": heavyPage(5000)})
	dir := t.TempDir()
	script := filepath.Join(dir, "run.js")
	abs, _ := filepath.Abs("../../extension/snapshot.js")
	_ = os.WriteFile(script, []byte(`globalThis.self = globalThis; require(`+fmt.Sprintf("%q", abs)+`);
const fs = require("fs"); const a = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const t0 = Date.now(); const ct = self.SARK_SNAPSHOT.compact(a.tree.nodes, a.pw, a.doc);
process.stderr.write("js compact ms " + (Date.now() - t0) + "\n");
fs.writeFileSync(process.argv[3], JSON.stringify(ct));`), 0o644)
	for _, pt := range trees {
		var tree struct {
			Nodes []axNode `json:"nodes"`
		}
		if err := json.Unmarshal(pt.raw, &tree); err != nil {
			t.Fatal(err)
		}
		goCT := compactAX(tree.Nodes, pt.pw, pt.doc)
		in, _ := json.Marshal(map[string]any{"tree": json.RawMessage(pt.raw), "pw": pt.pw, "doc": pt.doc})
		inF, outF := filepath.Join(dir, pt.name+".in.json"), filepath.Join(dir, pt.name+".out.json")
		_ = os.WriteFile(inF, in, 0o644)
		cmd := exec.Command(node, script, inF, outF)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: node: %v %s", pt.name, err, stderr.String())
		}
		jsOut, _ := os.ReadFile(outF)
		var jsCT compactTree
		if err := json.Unmarshal(jsOut, &jsCT); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*goCT, jsCT) {
			gb, _ := json.Marshal(goCT)
			for i := 0; i < len(goCT.Nodes) && i < len(jsCT.Nodes); i++ {
				if !reflect.DeepEqual(goCT.Nodes[i], jsCT.Nodes[i]) {
					t.Fatalf("%s: node %d differs:\ngo %+v\njs %+v", pt.name, i, goCT.Nodes[i], jsCT.Nodes[i])
				}
			}
			t.Fatalf("%s: Go and JS compact trees differ (go %d nodes cut=%v, js %d nodes cut=%v, go json %d bytes)", pt.name, len(goCT.Nodes), goCT.Cut, len(jsCT.Nodes), jsCT.Cut, len(gb))
		}
		for _, max := range []int{actionSnapMax, fullSnapMax, 1 << 30} {
			a, b, ac, bc := renderBoth(tree.Nodes, goCT, max)
			if goCT.Cut && max == 1<<30 {
				continue // beyond the cap the outlines may differ by design
			}
			if a != b || ac != bc {
				t.Fatalf("%s max=%d: outline from compact differs from raw (%d vs %d chars)", pt.name, max, len(a), len(b))
			}
		}
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write(jsOut)
		_ = zw.Close()
		t.Logf("%s: raw %d nodes %d bytes -> compact %d nodes %d bytes (gzip %d, base64 ~%d) cut=%v; %s", pt.name, goCT.Total, len(pt.raw),
			len(goCT.Nodes), len(jsOut), gz.Len(), (gz.Len()+2)/3*4, goCT.Cut, strings.TrimSpace(stderr.String()))
		if pt.name == "huge" && !goCT.Cut {
			t.Log("huge page did not reach the cap")
		}
	}
}
