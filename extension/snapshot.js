// sark compact snapshot: shrinks Accessibility.getFullAXTree on this PC to
// only what the server's outline needs, so a heavy page is a few hundred KB
// instead of many MB over a slow link. Pure functions (no chrome.* calls) so
// node can test them. It must produce the same tree as compactAX in
// internal/browser/compact.go (a Go test runs both on the same page).
(function (root) {
  const VERSION = 1;
  const NAME_RUNES = 4000;
  const VALUE_RUNES = 1000;
  const MAX_NODES = 40000;
  const MAX_BYTES = 1500000;
  const MAX_PW = 20;
  // SKIP_ROLES must match skipRoles in internal/browser/snapshot.go (a Go test checks).
  const SKIP_ROLES = ["InlineTextBox", "LineBreak", "ListMarker"];
  const skip = new Set(SKIP_ROLES);

  // str is axValue.str in Go: strings as they are, other JSON as text.
  function str(v) {
    if (!v || v.value === undefined || v.value === null) return "";
    if (typeof v.value === "string") return v.value;
    return JSON.stringify(v.value).replace(/^"+|"+$/g, "");
  }

  // utf8Len is Go's len() of the string.
  function utf8Len(s) {
    let n = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i);
      if (c < 0x80) n += 1;
      else if (c < 0x800) n += 2;
      else if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length && (s.charCodeAt(i + 1) & 0xfc00) === 0xdc00) { n += 4; i++; }
      else n += 3;
    }
    return n;
  }

  function clip(s, n) {
    if (s.length <= n) return s;
    const r = Array.from(s);
    if (r.length <= n) return s;
    return r.slice(0, n).join("") + "\u2026";
  }

  function keepProp(role, name, v) {
    switch (name) {
      case "focusable": case "disabled": case "selected": case "focused": return v === "true";
      case "checked": case "pressed": return v === "true" || v === "mixed";
      case "expanded": return v === "true" || v === "false";
      case "level": return role === "heading" && v !== "";
      case "url": return role === "link" && v !== "" && utf8Len(v) < 300;
    }
    return false;
  }

  // compact builds the compact tree from the raw getFullAXTree nodes.
  function compact(nodes, pw, doc) {
    nodes = nodes || [];
    pw = pw || [];
    const t = { v: VERSION, nodes: [], total: nodes.length };
    if (pw.length) t.pw = pw;
    if (doc) t.doc = doc;
    if (!nodes.length) return t;
    const isPw = new Set(pw);
    const byId = new Map();
    for (const n of nodes) byId.set(n.nodeId, n);
    let rootNode = nodes[0];
    for (const n of nodes) { if (!n.parentId || !byId.has(n.parentId)) { rootNode = n; break; } }
    const seen = new Set();
    const idx = new Map();
    let size = 0;
    function mk(n) {
      const role = str(n.role);
      const c = { i: n.nodeId };
      size += 24 + utf8Len(n.nodeId);
      let r = "", name = "", value = "";
      if (n.ignored) {
        c.x = true;
        if (role === "StaticText") { r = role; name = clip(str(n.name), NAME_RUNES); }
        else if (skip.has(role)) r = role;
      } else {
        r = role;
        if (!skip.has(role)) {
          name = clip(str(n.name), NAME_RUNES);
          if (!isPw.has(n.backendDOMNodeId || 0)) value = clip(str(n.value), VALUE_RUNES);
          if (n.backendDOMNodeId) c.b = n.backendDOMNodeId;
          for (const p of n.properties || []) {
            const v = str(p.value);
            if (!keepProp(role, p.name, v)) continue;
            if (!c.p) c.p = {};
            if (Object.prototype.hasOwnProperty.call(c.p, p.name)) continue;
            c.p[p.name] = v;
            size += utf8Len(p.name) + utf8Len(v) + 6;
          }
        }
      }
      if (r) c.r = r;
      if (name) c.n = name;
      if (value) c.v = value;
      if (!(role === "StaticText" && !n.ignored) && !(skip.has(role) && !n.ignored)) {
        const kids = n.childIds || [];
        if (kids.length) c.c = kids;
        for (const k of kids) size += utf8Len(k) + 3;
      }
      size += utf8Len(r) + utf8Len(name) + utf8Len(value) + 12;
      return c;
    }
    function add(n) {
      seen.add(n.nodeId);
      idx.set(n.nodeId, t.nodes.length);
      t.nodes.push(mk(n));
    }
    add(rootNode);
    function expand(id, depth) {
      if (t.cut || depth > 1000) return;
      const kids = t.nodes[idx.get(id)].c || [];
      const added = [];
      for (const k of kids) {
        if (seen.has(k)) continue;
        const n = byId.get(k);
        if (!n) continue;
        if (t.nodes.length >= MAX_NODES || size >= MAX_BYTES) { t.cut = true; return; }
        add(n);
        added.push(k);
      }
      for (const k of added) expand(k, depth + 1);
    }
    expand(rootNode.nodeId, 0);
    return t;
  }

  root.SARK_SNAPSHOT = { VERSION, MAX_PW, SKIP_ROLES, compact, str, utf8Len };
})(typeof self !== "undefined" ? self : globalThis);
