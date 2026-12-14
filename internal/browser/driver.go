// Package browser is the agent's interactive browser: a persistent session
// per chat, driven through the Chrome DevTools Protocol, with Playwright-MCP
// style snapshots (an accessibility tree whose elements carry refs like e12)
// and actions by ref. The same code drives two backends: a headless Chromium
// on the server and the user's own Chrome through the sark extension and the
// device relay. Only the transport differs (Driver).
package browser

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
)

// Tab is one browser tab the agent may use.
type Tab struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Active bool   `json:"active,omitempty"`
}

// Driver is the transport to one browser.
type Driver interface {
	// Label names the browser for the model and the user.
	Label() string
	// Remote reports whether this is the user's PC (stricter rules apply).
	Remote() bool
	Tabs(ctx context.Context) ([]Tab, error)
	NewTab(ctx context.Context, url string) (Tab, error)
	CloseTab(ctx context.Context, id string) error
	SelectTab(ctx context.Context, id string) error
	// CDP sends one DevTools command to a tab. out may be nil.
	CDP(ctx context.Context, tab, method string, params, out any) error
	// Call runs one of the shared page functions (page-fns.js) in the tab,
	// on the remote object objectID when it is not "".
	Call(ctx context.Context, tab, fn, objectID string, args []any, out any) error
	Close()
}

//go:embed page-fns.js
var pageFnsJS string

// PageFnsSource is the shared page-functions file (for the copy test).
func PageFnsSource() string { return pageFnsJS }

var pageFns = parsePageFns(pageFnsJS)

var fnRe = regexp.MustCompile("(?s)\\n  (\\w+): `([^`]*)`")

func parsePageFns(src string) map[string]string {
	m := map[string]string{}
	for _, g := range fnRe.FindAllStringSubmatch(src, -1) {
		m[g[1]] = g[2]
	}
	return m
}

// pageFn returns the source of a shared page function.
func pageFn(name string) (string, error) {
	s, ok := pageFns[name]
	if !ok {
		return "", fmt.Errorf("unknown page function %q", name)
	}
	return s, nil
}

// evalExpr is how a page function without a target object is run (the
// extension builds the same string).
func evalExpr(src string, args []any) string {
	if args == nil {
		args = []any{}
	}
	b, _ := json.Marshal(args)
	return "(" + src + ").apply(null, " + string(b) + ")"
}
