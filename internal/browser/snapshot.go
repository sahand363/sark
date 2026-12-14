package browser

import (
	"encoding/json"
	"fmt"
	"strings"
)

// axNode is one node of Accessibility.getFullAXTree.
type axNode struct {
	NodeID  string   `json:"nodeId"`
	Ignored bool     `json:"ignored"`
	Role    *axValue `json:"role"`
	Name    *axValue `json:"name"`
	Value   *axValue `json:"value"`
	Props   []struct {
		Name  string  `json:"name"`
		Value axValue `json:"value"`
	} `json:"properties"`
	ChildIDs []string `json:"childIds"`
	ParentID string   `json:"parentId"`
	Backend  int64    `json:"backendDOMNodeId"`
}

type axValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func (v *axValue) str() string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	return strings.Trim(string(v.Value), `"`)
}

// refRoles get a ref: the things an agent clicks, types into or picks.
var refRoles = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true, "combobox": true, "checkbox": true,
	"radio": true, "switch": true, "slider": true, "spinbutton": true, "menuitem": true, "menuitemcheckbox": true,
	"menuitemradio": true, "option": true, "tab": true, "treeitem": true, "listbox": true, "textField": true,
	"PopUpButton": true, "ToggleButton": true, "DisclosureTriangle": true, "TextField": true, "MenuListPopup": false, "MenuListOption": false,
	"summary": true, "image": false, "gridcell": false, "columnheader": false,
}

// hoistRoles are containers shown only through their children when unnamed.
var hoistRoles = map[string]bool{
	"generic": true, "none": true, "presentation": true, "GenericContainer": true, "Section": true, "div": true,
	"LayoutTable": true, "LayoutTableRow": true, "LayoutTableCell": true, "Pre": false, "group": true,
	"paragraph": true, "Abbr": true, "Ruby": true, "time": true, "emphasis": true, "strong": true, "mark": true,
	"subscript": true, "superscript": true, "code": false, "deletion": true, "insertion": true, "LabelText": true,
	"Legend": false, "MenuListPopup": true, "sectionheader": true, "sectionfooter": true,
}

// skipRoles produce nothing (their text is already in the parent).
var skipRoles = map[string]bool{"InlineTextBox": true, "LineBreak": true, "ListMarker": true}

// refInfo is what a ref points to.
type refInfo struct {
	Tab      string
	Backend  int64
	Role     string
	Name     string
	Password bool
	Doc      int64 // backend id of the document the ref was taken in
}

// snapshotOpts tunes rendering.
type snapshotOpts struct {
	MaxChars  int
	doc       int64
	Passwords map[int64]bool                 // backend ids of password inputs
	refFor    func(backend int64) string     // stable ref per element
	onRef     func(ref string, info refInfo) // records the ref
	tab       string
}

// renderAX turns the accessibility tree into a compact, indented outline
// like Playwright MCP's: `- button "Sign in" [ref=e7]`.
func renderAX(nodes []axNode, o snapshotOpts) (text string, truncated bool) {
	if len(nodes) == 0 {
		return "(empty page)", false
	}
	byID := make(map[string]*axNode, len(nodes))
	for i := range nodes {
		byID[nodes[i].NodeID] = &nodes[i]
	}
	root := &nodes[0]
	for i := range nodes { // the root is the node without a known parent
		if nodes[i].ParentID == "" || byID[nodes[i].ParentID] == nil {
			root = &nodes[i]
			break
		}
	}
	var b strings.Builder
	limit := o.MaxChars
	if limit <= 0 {
		limit = 40000
	}
	visited := map[string]bool{}
	var walk func(n *axNode, depth int)
	write := func(depth int, line string) {
		if truncated {
			return
		}
		if b.Len()+len(line) > limit {
			truncated = true
			return
		}
		b.WriteString(strings.Repeat("  ", depth))
		b.WriteString(line)
		b.WriteByte('\n')
	}
	childText := func(n *axNode) string { // concatenated static text directly below n
		var parts []string
		for _, id := range n.ChildIDs {
			c := byID[id]
			if c == nil {
				continue
			}
			if r := c.Role.str(); r == "StaticText" {
				parts = append(parts, strings.TrimSpace(c.Name.str()))
			} else if c.Ignored || hoistRoles[r] {
				parts = append(parts, "")
			} else {
				return "\x00" // has real children
			}
		}
		return strings.Join(parts, "")
	}
	walk = func(n *axNode, depth int) {
		if n == nil || visited[n.NodeID] || truncated || depth > 80 {
			return
		}
		visited[n.NodeID] = true
		role := n.Role.str()
		kids := func(d int) {
			for _, id := range n.ChildIDs {
				walk(byID[id], d)
			}
		}
		if n.Ignored || skipRoles[role] {
			if !skipRoles[role] {
				kids(depth)
			}
			return
		}
		name := oneLine(n.Name.str())
		if role == "RootWebArea" || role == "WebArea" {
			kids(depth)
			return
		}
		if role == "StaticText" {
			if name != "" {
				write(depth, "- text: "+quoteIf(name))
			}
			return
		}
		ref := ""
		if n.Backend != 0 && (refRoles[role] || n.prop("focusable") == "true" && !hoistRoles[role]) {
			ref = o.refFor(n.Backend)
		}
		if hoistRoles[role] && name == "" && ref == "" {
			kids(depth)
			return
		}
		line := "- " + role
		if name != "" {
			line += " " + quote(clipRunes(name, 200))
		}
		var attrs []string
		for _, p := range []string{"checked", "pressed"} {
			switch n.prop(p) {
			case "true":
				attrs = append(attrs, p)
			case "mixed":
				attrs = append(attrs, p+"=mixed")
			}
		}
		if n.prop("disabled") == "true" {
			attrs = append(attrs, "disabled")
		}
		switch n.prop("expanded") {
		case "true":
			attrs = append(attrs, "expanded")
		case "false":
			attrs = append(attrs, "collapsed")
		}
		if n.prop("selected") == "true" {
			attrs = append(attrs, "selected")
		}
		if lv := n.prop("level"); lv != "" && role == "heading" {
			attrs = append(attrs, "level="+lv)
		}
		if n.prop("focused") == "true" {
			attrs = append(attrs, "focused")
		}
		pw := o.Passwords[n.Backend]
		if pw {
			attrs = append(attrs, "password")
		}
		if ref != "" {
			attrs = append(attrs, "ref="+ref)
			o.onRef(ref, refInfo{Tab: o.tab, Doc: o.doc, Backend: n.Backend, Role: role, Name: name, Password: pw})
		}
		for _, a := range attrs {
			line += " [" + a + "]"
		}
		if v := oneLine(n.Value.str()); v != "" && !pw && v != name {
			line += ": " + quoteIf(clipRunes(v, 300))
		}
		if role == "link" {
			if u := n.prop("url"); u != "" && len(u) < 300 {
				line += " → " + u
			}
		}
		ct := childText(n)
		leafy := refRoles[role] || role == "heading" || role == "image" || role == "img"
		if len(n.ChildIDs) == 0 || ct != "\x00" && (leafy && name != "" || name != "" && strings.EqualFold(oneLine(ct), name)) {
			write(depth, line) // its only text is its own name
			return
		}
		write(depth, line)
		kids(depth + 1)
	}
	walk(root, 0)
	text = strings.TrimRight(b.String(), "\n")
	if text == "" {
		text = "(no accessible content)"
	}
	return text, truncated
}

func (n *axNode) prop(name string) string {
	for _, p := range n.Props {
		if p.Name == name {
			return p.Value.str()
		}
	}
	return ""
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func quote(s string) string { return fmt.Sprintf("%q", s) }

// quoteIf quotes text only when it would be ambiguous in the outline.
func quoteIf(s string) string {
	if s == "" || strings.ContainsAny(s, "\"[]:") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, " ") {
		return quote(s)
	}
	return s
}
