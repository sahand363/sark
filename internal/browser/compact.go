package browser

import (
	"encoding/json"
	"unicode/utf8"
)

// The compact snapshot tree.
//
// Accessibility.getFullAXTree is large: every node carries its name sources,
// all properties, ignored reasons, frame ids and so on, and a heavy shop page
// is many megabytes of it. Over a slow link (phone hotspot + VPN) shipping
// that from the user's PC timed out. So the tree is compacted next to the
// browser: in the extension for the user's Chrome ("snapshot" method,
// extension/snapshot.js) and here for the server's Chromium, with the same
// rules, and renderAX draws the outline from the compact form for both.
// The compact tree keeps exactly what renderAX reads, so the outline is the
// same as from the raw tree (except names longer than compactNameRunes).
//
// The JavaScript copy (extension/snapshot.js) must follow these rules
// byte for byte in its output; TestCompactMatchesExtension compares them.

const (
	compactVersion   = 1
	compactNameRunes = 4000    // longer names (huge text nodes) are clipped
	compactValueRune = 1000    // renderAX shows at most 300
	compactMaxNodes  = 40000   // nodes kept, in reading order
	compactMaxBytes  = 1500000 // estimated JSON size kept, in reading order
	compactMaxPw     = 20      // password fields marked
)

// compactTree is what the extension's "snapshot" method returns (before
// optional gzip) and what the server builds for its own Chromium.
type compactTree struct {
	V     int           `json:"v"`
	Nodes []compactNode `json:"nodes"`
	Pw    []int64       `json:"pw,omitempty"`  // backend ids of password inputs
	Doc   int64         `json:"doc,omitempty"` // backend id of the document
	Total int           `json:"total"`         // nodes in the raw tree
	Cut   bool          `json:"cut,omitempty"` // node or size cap reached
}

// compactNode is one kept node. The first node is the root.
type compactNode struct {
	ID      string            `json:"i"`
	Role    string            `json:"r,omitempty"`
	Name    string            `json:"n,omitempty"`
	Value   string            `json:"v,omitempty"`
	Props   map[string]string `json:"p,omitempty"`
	Kids    []string          `json:"c,omitempty"`
	Backend int64             `json:"b,omitempty"`
	Ignored bool              `json:"x,omitempty"`
}

// keepProp reports whether renderAX can use property name with value v on
// a node with this role.
func keepProp(role, name, v string) bool {
	switch name {
	case "focusable", "disabled", "selected", "focused":
		return v == "true"
	case "checked", "pressed":
		return v == "true" || v == "mixed"
	case "expanded":
		return v == "true" || v == "false"
	case "level":
		return role == "heading" && v != ""
	case "url":
		return role == "link" && v != "" && len(v) < 300
	}
	return false
}

func clipText(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// compactAX builds the compact tree from the raw nodes. pw are the backend
// ids of password inputs (their values are never kept).
func compactAX(nodes []axNode, pw []int64, doc int64) *compactTree {
	t := &compactTree{V: compactVersion, Doc: doc, Total: len(nodes), Pw: pw, Nodes: []compactNode{}}
	if len(nodes) == 0 {
		return t
	}
	isPw := map[int64]bool{}
	for _, b := range pw {
		isPw[b] = true
	}
	byID := make(map[string]*axNode, len(nodes))
	for i := range nodes {
		byID[nodes[i].NodeID] = &nodes[i]
	}
	root := &nodes[0]
	for i := range nodes { // same rule as renderAX
		if nodes[i].ParentID == "" || byID[nodes[i].ParentID] == nil {
			root = &nodes[i]
			break
		}
	}
	seen := map[string]bool{}
	size := 0
	mk := func(n *axNode) compactNode {
		role := n.Role.str()
		c := compactNode{ID: n.NodeID}
		size += 24 + len(n.NodeID)
		if n.Ignored {
			c.Ignored = true
			if role == "StaticText" {
				c.Role, c.Name = role, clipText(n.Name.str(), compactNameRunes)
			} else if skipRoles[role] {
				c.Role = role
			}
		} else {
			c.Role = role
			if !skipRoles[role] {
				c.Name = clipText(n.Name.str(), compactNameRunes)
				if !isPw[n.Backend] {
					c.Value = clipText(n.Value.str(), compactValueRune)
				}
				c.Backend = n.Backend
				for _, p := range n.Props {
					if v := p.Value.str(); keepProp(role, p.Name, v) {
						if c.Props == nil {
							c.Props = map[string]string{}
						}
						if _, dup := c.Props[p.Name]; dup {
							continue // renderAX reads the first one
						}
						c.Props[p.Name] = v
						size += len(p.Name) + len(v) + 6
					}
				}
			}
		}
		// renderAX never looks below text and skipped nodes (only an
		// ignored StaticText's children are walked, and those are kept)
		if !(role == "StaticText" && !n.Ignored) && !(skipRoles[role] && !n.Ignored) {
			if len(n.ChildIDs) > 0 {
				c.Kids = n.ChildIDs
			}
			for _, k := range n.ChildIDs {
				size += len(k) + 3
			}
		}
		size += len(c.Role) + len(c.Name) + len(c.Value) + 12
		return c
	}
	idx := map[string]int{}
	add := func(n *axNode) {
		seen[n.NodeID] = true
		idx[n.NodeID] = len(t.Nodes)
		t.Nodes = append(t.Nodes, mk(n))
	}
	add(root)
	// Reading order: a node's children are added together (so a node's text
	// check sees all of them), then each child's subtree in turn.
	var expand func(id string, depth int)
	expand = func(id string, depth int) {
		if t.Cut || depth > 1000 {
			return
		}
		kids := t.Nodes[idx[id]].Kids
		var added []string
		for _, k := range kids {
			if seen[k] {
				continue
			}
			n := byID[k]
			if n == nil {
				continue
			}
			if len(t.Nodes) >= compactMaxNodes || size >= compactMaxBytes {
				t.Cut = true
				return
			}
			add(n)
			added = append(added, k)
		}
		for _, k := range added {
			expand(k, depth+1)
		}
	}
	expand(root.NodeID, 0)
	return t
}

// toAX turns the compact tree back into nodes renderAX understands.
func (t *compactTree) toAX() []axNode {
	out := make([]axNode, len(t.Nodes))
	sv := func(s string) *axValue {
		if s == "" {
			return nil
		}
		b, _ := json.Marshal(s)
		return &axValue{Value: b}
	}
	for i, c := range t.Nodes {
		n := axNode{NodeID: c.ID, Ignored: c.Ignored, Role: sv(c.Role), Name: sv(c.Name), Value: sv(c.Value), ChildIDs: c.Kids, Backend: c.Backend}
		for k, v := range c.Props {
			b, _ := json.Marshal(v)
			n.Props = append(n.Props, struct {
				Name  string  `json:"name"`
				Value axValue `json:"value"`
			}{k, axValue{Value: b}})
		}
		out[i] = n
	}
	return out
}

// passwordSet is the compact tree's password ids as a set.
func (t *compactTree) passwordSet() map[int64]bool {
	m := map[int64]bool{}
	for _, b := range t.Pw {
		m[b] = true
	}
	return m
}
