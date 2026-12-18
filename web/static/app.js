"use strict";
// Minimal vanilla-JS client. No inline handlers (strict CSP).

const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const S = {
  okModels: new Set(), // models whose last test passed (shown with ✓ in dropdowns)
  name: "agent", csrf: "agent", me: null,
  providers: [], projects: [], chats: [], servers: [], settings: null,
  sel: null,        // {type:'chat'|'project', id}
  chat: null,       // current chat object
  es: null,         // EventSource
  streamEl: null,   // streaming assistant body
  streamText: "",
  toolEls: {},      // call_id -> details element
  running: false,
};

// ---------- helpers ----------
async function api(method, path, body) {
  const opt = { method, headers: { "X-Requested-With": S.csrf }, credentials: "same-origin" };
  if (body !== undefined) { opt.headers["Content-Type"] = "application/json"; opt.body = JSON.stringify(body); }
  const r = await fetch(path, opt);
  let data = null;
  try { data = await r.json(); } catch { /* empty */ }
  if (r.status === 401 && path !== "/api/login") { showLogin(); throw new Error("not logged in"); }
  if (!r.ok) throw new Error((data && data.error) || r.statusText);
  return data;
}
function h(tag, attrs = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "text") el.textContent = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of kids.flat()) if (c != null) el.append(c.nodeType ? c : document.createTextNode(String(c)));
  return el;
}
const esc = s => String(s).replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
// costOpts: how costs are shown (Settings > General: Toman, USD, both, or tokens only).
const costOpts = () => ({ rate: S.fxRate || 0, priced: S.priced, display: (S.settings && S.settings.cost_display) || "toman" });
const money = v => sarkCost.money(v || 0, costOpts());
const fmtN = n => (n || 0).toLocaleString("en-US");
const show = (el, on = true) => el.classList.toggle("hidden", !on);

// Tiny, safe markdown: escape first, then format.
// Direction per paragraph: Persian text that starts with an English word
// ("Slint یک فریمورک…") must still read right-to-left.
const RTL_RE = /[\u0590-\u08FF\uFB1D-\uFDFF\uFE70-\uFEFF]/g, LTR_RE = /[A-Za-z\u00C0-\u024F]/g;
function textDir(t) {
  const r = (t.match(RTL_RE) || []).length, l = (t.match(LTR_RE) || []).length;
  if (!r && !l) return "";
  return r >= l * 0.3 ? "rtl" : "ltr";
}
function fixDir(root) {
  root.querySelectorAll("p,li,h1,h2,h3,h4,h5,h6,blockquote,td,th,ul,ol,table").forEach(el => {
    const d = textDir(el.textContent); if (d) el.dir = d;
  });
  return root;
}
function md(src) {
  const blocks = [];
  let s = String(src || "").replace(/```([\w+-]*)\n?([\s\S]*?)```/g, (_, lang, code) => {
    blocks.push(`<pre><code>${esc(code.replace(/\n$/, ""))}</code></pre>`);
    return `\u0000${blocks.length - 1}\u0000`;
  });
  s = esc(s);
  s = s.replace(/`([^`\n]+)`/g, "<code>$1</code>")
       .replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>")
       .replace(/(^|[\s(])_([^_\n]+)_(?=[\s).,!?]|$)/g, "$1<em>$2</em>")
       .replace(/\[([^\]]+)\]\((https?:\/\/[^)\s]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
  const out = [];
  let list = null;
  for (const line of s.split("\n")) {
    const m = line.match(/^\s*([-*]|\d+\.)\s+(.*)$/);
    if (m) {
      const t = /\d/.test(m[1]) ? "ol" : "ul";
      if (!list || list.t !== t) { if (list) out.push(`</${list.t}>`); list = { t }; out.push(`<${t}>`); }
      out.push(`<li>${m[2]}</li>`); continue;
    }
    if (list) { out.push(`</${list.t}>`); list = null; }
    const hm = line.match(/^(#{1,3})\s+(.*)$/);
    if (hm) { out.push(`<h${hm[1].length}>${hm[2]}</h${hm[1].length}>`); continue; }
    out.push(line === "" ? "\n" : line + "<br>");
  }
  if (list) out.push(`</${list.t}>`);
  let html = out.join("").replace(/(<br>)+\n/g, "</p><p>").replace(/\n+/g, "</p><p>");
  html = "<p>" + html + "</p>";
  html = html.replace(/<p>(<\/?(ul|ol|h\d|pre)[^>]*>)/g, "$1").replace(/(<\/(ul|ol|h\d|pre)>)<\/p>/g, "$1").replace(/<p><\/p>/g, "");
  return html.replace(/\u0000(\d+)\u0000/g, (_, i) => blocks[+i]);
}

// ---------- theme / direction ----------
function applyPrefs() {
  const t = localStorage.getItem("theme") || "auto";
  if (t === "auto") document.documentElement.removeAttribute("data-theme");
  else document.documentElement.setAttribute("data-theme", t);
  document.documentElement.dir = localStorage.getItem("dir") || "ltr";
}
$("#btnTheme").addEventListener("click", () => {
  const order = ["auto", "light", "dark"];
  const cur = localStorage.getItem("theme") || "auto";
  localStorage.setItem("theme", order[(order.indexOf(cur) + 1) % 3]);
  applyPrefs();
});
$("#btnDir").addEventListener("click", () => {
  localStorage.setItem("dir", document.documentElement.dir === "rtl" ? "ltr" : "rtl");
  applyPrefs();
});
applyPrefs();

// ---------- auth ----------
function showLogin() { show($("#login"), true); show($("#app"), false); }
$("#loginForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target;
  $("#loginError").textContent = "";
  try {
    await api("POST", "/api/login", { username: f.username.value, password: f.password.value });
    f.password.value = "";
    await boot();
  } catch (err) { $("#loginError").textContent = err.message; }
});
$("#btnLogout").addEventListener("click", async () => { await api("POST", "/api/logout"); location.reload(); });

// ---------- data loading ----------
async function loadAll() {
  [S.providers, S.projects, S.chats, S.servers, S.settings] = await Promise.all([
    api("GET", "/api/providers"), api("GET", "/api/projects"), api("GET", "/api/chats"),
    api("GET", "/api/servers"), api("GET", "/api/settings"),
  ]);
  applyCostPref();
  renderNav();
}

function renderNav() {
  const nav = $("#navList");
  nav.replaceChildren();
  const chatItem = c => h("div", {
    class: "nav-item" + (S.sel && S.sel.type === "chat" && S.sel.id === c.id ? " active" : ""),
    title: c.title, onclick: () => openChat(c.id),
  }, c.state === "running" ? h("span", { class: "dot" }) : null, h("span", { class: "t", dir: "auto", text: c.title }),
    h("button", { class: "x", title: "Delete chat", onclick: ev => { ev.stopPropagation(); deleteChat(c.id); } }, "✕"));
  if (S.projects.length) {
    nav.append(h("h4", { text: "Projects" }));
    for (const p of S.projects) {
      nav.append(h("div", {
        class: "nav-item project" + (S.sel && S.sel.type === "project" && S.sel.id === p.id ? " active" : ""),
        onclick: () => openProject(p.id),
      }, h("span", { text: "▸" }), h("span", { class: "t", dir: "auto", text: p.name })));
      const kids = S.chats.filter(c => c.project_id === p.id);
      if (kids.length) nav.append(h("div", { class: "nav-children" }, kids.map(chatItem)));
    }
  }
  const loose = S.chats.filter(c => !c.project_id || !S.projects.some(p => p.id === c.project_id));
  nav.append(h("h4", { text: "Chats" }));
  if (!loose.length) nav.append(h("div", { class: "muted small", style: "padding:4px 8px", text: "No chats yet" }));
  loose.forEach(c => nav.append(chatItem(c)));
}

function closeStream() { if (S.es) { S.es.close(); S.es = null; } }

function setView(v) {
  show($("#empty"), v === "empty");
  show($("#chatView"), v === "chat");
  show($("#projectView"), v === "project");
  $("#sidebar").classList.remove("open");
}

// ---------- projects ----------
async function openProject(id) {
  closeStream();
  S.sel = { type: "project", id }; S.chat = null;
  const p = S.projects.find(x => x.id === id);
  if (!p) return;
  setView("project");
  const f = $("#projectForm");
  f.name.value = p.name; f.workdir.value = p.workdir; f.instructions.value = p.instructions;
  f.github_repo.value = p.github_repo || ""; f.github_branch.value = p.github_branch || ""; f.github_mode.value = p.github_mode || "pr";
  $("#ghProjectMsg").textContent = ""; ghProjectHint();
  fillServerSelect(f.server_id, p.server_id);
  $("#projectMsg").textContent = "";
  $("#projectTitle").textContent = p.name;
  renderNav();
  resetTrace();
  setProjectTab(S.ptab || "files");
}
function setProjectTab(t) {
  S.ptab = t;
  $$("#projectTabs button").forEach(b => b.classList.toggle("on", b.dataset.ptab === t));
  show($("#filesPane"), t === "files");
  show($("#projectForm"), t === "settings");
  $("#projectView").classList.toggle("files-mode", t === "files");
  if (t === "files") filesOpen(S.sel.id);
}
$$("#projectTabs button").forEach(b => b.addEventListener("click", () => setProjectTab(b.dataset.ptab)));
function fillServerSelect(sel, value) {
  sel.replaceChildren(h("option", { value: "0", text: "— none —" }), ...S.servers.map(s => h("option", { value: s.id, text: s.name })));
  sel.value = String(value || 0);
}
$("#btnNewProject").addEventListener("click", async () => {
  const name = prompt("Project name");
  if (!name) return;
  try {
    const p = await api("POST", "/api/projects", { name });
    await loadAll(); openProject(p.id);
  } catch (e) { alert(e.message); }
});
$("#projectForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target;
  try {
    await api("PUT", "/api/projects/" + S.sel.id, { name: f.name.value, workdir: f.workdir.value, server_id: +f.server_id.value, instructions: f.instructions.value,
      github_repo: f.github_repo.value, github_branch: f.github_branch.value, github_mode: f.github_mode.value });
    $("#projectMsg").textContent = "Saved."; await loadAll();
  } catch (err) { $("#projectMsg").textContent = err.message; }
});
function ghProjectHint() {
  const f = $("#projectForm");
  const repo = f.github_repo.value.trim();
  let t = "";
  if (repo) {
    t = f.workdir.value.trim() ? "Checkout: the working directory above." : "Checkout: a folder for this repo inside the sark workspace (or set a working directory above).";
    if (f.github_mode.value === "push") t += " Push mode: every publish goes straight to the base branch and asks for your approval unless the host approval mode is Autonomous.";
    else t += " PR mode: each chat gets its own branch and pull request; nothing reaches the base branch until you merge.";
  }
  $("#ghProjectHint").textContent = t;
}
for (const n of ["github_repo", "github_mode", "workdir"]) $("#projectForm")[n].addEventListener("input", ghProjectHint);
$("#btnProjectGhTest").addEventListener("click", async () => {
  const f = $("#projectForm"), msg = $("#ghProjectMsg");
  msg.textContent = "Saving and testing…";
  try {
    await api("PUT", "/api/projects/" + S.sel.id, { name: f.name.value, workdir: f.workdir.value, server_id: +f.server_id.value, instructions: f.instructions.value,
      github_repo: f.github_repo.value, github_branch: f.github_branch.value, github_mode: f.github_mode.value });
    await loadAll();
    const r = await api("POST", "/api/projects/" + S.sel.id + "/github-test");
    msg.textContent = `✓ ${r.repo} (${r.private ? "private" : "public"}, default branch ${r.default_branch})` + (r.can_push ? "" : " — warning: your account cannot push to it");
  } catch (err) { msg.textContent = "✗ " + err.message; }
});
$("#btnProjectDelete").addEventListener("click", async () => {
  if (!confirm("Delete this project? Its chats are kept.")) return;
  await api("DELETE", "/api/projects/" + S.sel.id);
  S.sel = null; await loadAll(); setView("empty");
});
$("#btnProjectNewChat").addEventListener("click", () => newChat(S.sel.id));

// ---------- chats ----------
async function deleteChat(id) {
  const c = S.chats.find(x => x.id === id);
  if (!confirm(`Delete chat "${c ? c.title : id}"? Its messages and history are removed for good.`)) return;
  try {
    await api("DELETE", "/api/chats/" + id);
    if (S.sel && S.sel.type === "chat" && S.sel.id === id) { closeStream(); S.sel = null; S.chat = null; setView("empty"); }
    await loadAll();
  } catch (e) { alert(e.message); }
}
$("#btnChatDelete").addEventListener("click", () => { if (S.sel && S.sel.type === "chat") deleteChat(S.sel.id); });
async function newChat(projectId = 0) {
  try {
    const c = await api("POST", "/api/chats", { project_id: projectId || 0 });
    await loadAll(); openChat(c.id); $("#input").focus();
  } catch (e) { alert(e.message); }
}
$("#btnNewChat").addEventListener("click", () => newChat(S.sel && S.sel.type === "project" ? S.sel.id : 0));

async function openChat(id) {
  closeStream();
  S.running = false; workingLine(false);
  S.sel = { type: "chat", id };
  const data = await api("GET", `/api/chats/${id}?page_size=${MSG_SIZE}`);
  if (!S.sel || S.sel.type !== "chat" || S.sel.id !== id) return;
  S.chat = data.chat; S.priced = data.priced;
  S.mp = data.msg_page || { page: 1, pages: 1, size: MSG_SIZE, total: data.messages.length };
  if (!S.fxRate) { try { S.fxRate = (await usdToman()).rate || 0; } catch { S.fxRate = 0; } }
  setView("chat");
  renderNav();
  renderChatHead();
  S.undoTurns = null;
  renderMessages(data.messages);
  markUndo(data.undo_turns); renderPlan(data.plan);
  resetTrace();
  setRunning(data.running);
  updateBanner();
  if (data.running) connectStream();
  refreshBrowserChip();
}

function renderChatHead() {
  const c = S.chat;
  $("#chatTitle").value = c.title;
  show($("#btnChatFiles"), !!c.project_id);
  $("#chatCap").value = c.cost_cap;
  updateCost(c.cost);
  setState(c.state);
  const ps = $("#chatProvider");
  ps.replaceChildren(...S.providers.map(p => h("option", { value: p.id, text: p.name })));
  if (!S.providers.length) ps.append(h("option", { value: "0", text: "No providers — add in Settings" }));
  ps.value = String(c.provider_id || (S.providers[0] && S.providers[0].id) || 0);
  const pj = $("#chatProject");
  pj.replaceChildren(h("option", { value: "0", text: "No project" }), ...S.projects.map(p => h("option", { value: p.id, text: p.name })));
  pj.value = String(c.project_id || 0);
  loadModels(+ps.value);
}
// Model pickers: a <select> filled from the provider's model list, keeping the
// current value even if it isn't listed, plus "Other…" to type any model id.
const OTHER = "__other__";
function fillModelSelect(sel, models, current, emptyText) {
  const list = [...(models || [])];
  if (current && !list.includes(current)) list.unshift(current);
  sel.replaceChildren(
    h("option", { value: "", text: emptyText || (list.length ? "— choose a model —" : "— no models listed —") }),
    ...list.map(m => h("option", { value: m, text: S.okModels.has(m) ? "✓ " + m : m })),
    h("option", { value: OTHER, text: "Other (type model id)…" }));
  sel.value = current || "";
  sel.dataset.prev = sel.value;
}
// Returns the chosen model id, asking for one on "Other…"; null = cancelled.
function pickedModel(sel) {
  if (sel.value !== OTHER) { sel.dataset.prev = sel.value; return sel.value; }
  const v = (prompt("Model id:", sel.dataset.prev || "") || "").trim();
  if (!v) { sel.value = sel.dataset.prev || ""; return null; }
  if (![...sel.options].some(o => o.value === v)) sel.insertBefore(h("option", { value: v, text: v }), sel.options[1]);
  sel.value = v; sel.dataset.prev = v;
  return v;
}
async function providerModelList(pid) {
  if (!pid) return [];
  try {
    const r = await api("GET", `/api/providers/${pid}/models?detail=1`);
    (r.ok || []).forEach(m => S.okModels.add(m));
    return r.models || [];
  } catch { return []; }
}
async function loadModels(pid) {
  const sel = $("#chatModel");
  const cur = S.chat ? S.chat.model : "";
  fillModelSelect(sel, [], cur, "Loading models…");
  const models = await providerModelList(pid);
  if (S.chat && S.chat.model === cur) fillModelSelect(sel, models, cur);
}
function updateTokens() {
  const c = S.chat || {};
  const tin = c.tokens_in || 0, tout = c.tokens_out || 0;
  $("#chatTokens").textContent = `${fmtTok(tin + tout)} tokens · in ${fmtTok(tin)} / out ${fmtTok(tout)}`;
  $("#chatTokens").title = `Total tokens used in this chat: ${fmtN(tin + tout)} (input ${fmtN(tin)}, output ${fmtN(tout)})`;
}
function fmtTok(n) {
  if (n >= 1e6) return (n / 1e6).toFixed(n >= 1e7 ? 0 : 1) + "M";
  if (n >= 1e3) return (n / 1e3).toFixed(n >= 1e4 ? 0 : 1) + "k";
  return String(n);
}
function updateCost(total) {
  if (S.chat) S.chat.cost = total;
  updateTokens();
  const m = money(total);
  $("#chatCost").textContent = m ? m + (S.priced === false ? " (unpriced model)" : "") : "";
  show($("#chatCost"), !!m);
}
// The header chips open a breakdown of the chat's totals by kind of request.
async function openUsage() {
  if (!S.chat) return;
  const body = $("#inspBody");
  body.replaceChildren(h("p", { class: "muted", text: "Loading…" }));
  $("#inspTitle") && ($("#inspTitle").textContent = "Usage of this chat");
  show($("#inspector"), true);
  let u;
  try { u = await api("GET", `/api/chats/${S.chat.id}/usage`); } catch (e) { body.replaceChildren(h("p", { class: "err-text", text: e.message })); return; }
  const cur = costOpts().display !== "tokens";
  const row = (label, c, cls) => h("tr", { class: cls || "" }, h("td", { text: label }), h("td", { class: "num", text: c.requests == null ? "" : fmtN(c.requests) }),
    h("td", { class: "num", text: fmtN(c.input) }), h("td", { class: "num", text: fmtN(c.output) }), h("td", { class: "num", text: c.cached ? fmtN(c.cached) : "" }),
    cur ? h("td", { class: "num", text: money(c.cost) }) : null);
  const cats = u.categories.filter(c => c.requests || c.input || c.output || c.cost);
  body.replaceChildren(
    h("table", { class: "ctx-table", dir: "ltr" },
      h("thead", {}, h("tr", {}, h("th", { text: "Kind" }), h("th", { text: "Requests" }), h("th", { text: "In" }), h("th", { text: "Out" }), h("th", { text: "Cached" }), cur ? h("th", { text: "Cost" }) : null)),
      h("tbody", {}, ...cats.map(c => row(c.label, c)), row("Total (header)", u.total, "total"))),
    h("p", { class: "muted small", text: "Each reply's line is the sum of every request of its turn (tool steps and nudges included). Background requests are listed below; together they add up to the header." }),
    h("h3", { text: `Background requests (${u.background.length})` }),
    u.background.length ? h("table", { class: "ctx-table", dir: "ltr" },
      h("thead", {}, h("tr", {}, h("th", { text: "Kind" }), h("th", { text: "When" }), h("th", { text: "In" }), h("th", { text: "Out" }), cur ? h("th", { text: "Cost" }) : null)),
      h("tbody", {}, ...u.background.map(b => h("tr", {}, h("td", { text: b.kind === "memory" ? "Memory review" : b.kind === "summary" ? "Summary" : b.kind }),
        h("td", { text: new Date(b.created * 1000).toLocaleString() }), h("td", { class: "num", text: fmtN(b.input) }), h("td", { class: "num", text: fmtN(b.output) }),
        cur ? h("td", { class: "num", text: money(b.cost) }) : null)))) : h("p", { class: "muted small", text: "None yet." }));
}
$("#chatTokens").addEventListener("click", openUsage);
$("#chatCost").addEventListener("click", openUsage);
function setState(st) {
  const b = $("#chatState");
  b.textContent = st || "idle";
  b.className = "badge " + (st || "");
  if (S.chat) S.chat.state = st;
}
async function patchChat(body) {
  if (!S.chat) return;
  S.chat = await api("PUT", "/api/chats/" + S.chat.id, body);
  const i = S.chats.findIndex(c => c.id === S.chat.id);
  if (i >= 0) S.chats[i] = S.chat;
}
$("#chatTitle").addEventListener("change", async e => { await patchChat({ title: e.target.value }); renderNav(); });
$("#chatCap").addEventListener("change", async e => { await patchChat({ cost_cap: +e.target.value }); updateBanner(); });
$("#chatProvider").addEventListener("change", async e => {
  const p = S.providers.find(x => x.id === +e.target.value);
  await patchChat({ provider_id: +e.target.value, model: (p && p.default_model) || "" });
  loadModels(+e.target.value);
});
$("#chatModel").addEventListener("change", async e => {
  const m = pickedModel(e.target);
  if (m === null) return;
  await patchChat({ model: m });
  S.priced = undefined; updateCost(S.chat.cost);
});
$("#btnMakeDefault").addEventListener("click", async e => {
  if (!S.chat || !S.chat.model) { alert("Pick a model first."); return; }
  const pid = S.chat.provider_id || +$("#chatProvider").value;
  const all = confirm(`Make ${S.chat.model} the default model for new chats.\n\nOK = also switch every existing chat to it\nCancel = only new chats`);
  try {
    const r = await api("POST", "/api/default-model", { provider_id: pid, model: S.chat.model, all_chats: all });
    S.settings = await api("GET", "/api/settings");
    if (all) { S.chats = await api("GET", "/api/chats"); }
    e.target.textContent = all ? `★ Default (${r.chats_updated} chats)` : "★ Default set";
    setTimeout(() => { e.target.textContent = "★ Make default"; }, 2500);
  } catch (err) { alert(err.message); }
});
$("#chatProject").addEventListener("change", async e => { await patchChat({ project_id: +e.target.value }); renderNav(); });

// ---------- plan & undo ----------
function renderPlan(items) {
  const box = $("#planBox");
  if (!items || !items.length) { show(box, false); return; }
  const done = items.filter(i => i.status === "done").length;
  const cur = items.find(i => i.status === "in_progress");
  const open = box.querySelector("details") ? box.querySelector("details").open : false;
  const icon = st => st === "done" ? "✓" : st === "in_progress" ? "▶" : "○";
  box.replaceChildren(h("details", { open },
    h("summary", { dir: "auto" }, h("b", { text: `Plan ${done}/${items.length}` }), cur ? " · " + cur.text : (done === items.length ? " · done" : "")),
    h("ol", {}, ...items.map(i => h("li", { class: "plan-" + i.status, dir: "auto" }, h("span", { class: "pi", text: icon(i.status) }), " " + i.text)))));
  show(box, true);
}
// Undo buttons on user messages whose turn (or a later one) changed files.
function markUndo(turns) {
  S.undoTurns = turns || {};
  const ids = Object.keys(S.undoTurns).map(Number);
  document.querySelectorAll("#messages .msg.user").forEach(el => {
    const id = +el.dataset.id; let btn = el.querySelector(".undo-btn");
    const n = ids.filter(t => t >= id).reduce((a, t) => a + S.undoTurns[t], 0);
    if (!n || !ids.includes(id)) { if (btn) btn.remove(); return; }
    if (!btn) {
      btn = h("button", { class: "undo-btn small", type: "button" });
      btn.addEventListener("click", async () => {
        if (!confirm("Put back every file sark changed from this message on? (Only changes made with its file tools; shell commands are not undone.)")) return;
        try {
          const r = await api("POST", `/api/chats/${S.chat.id}/undo`, { from: id });
          notice("↺ Restored: " + r.files.join(", ") + (r.error ? " — some failed: " + r.error : ""));
          await refreshChatExtras();
        } catch (err) { notice(err.message, true); }
      });
      el.append(btn);
    }
    btn.textContent = `↺ Undo file changes (${n})`;
    btn.title = "Restore the files sark changed from this message on";
  });
}
async function refreshChatExtras() {
  if (!S.chat) return;
  try { const d = await api("GET", `/api/chats/${S.chat.id}?page_size=1`); markUndo(d.undo_turns); renderPlan(d.plan); } catch { /* ignore */ }
}

// ---------- messages ----------
// Long chats open on their last page of messages (MSG_SIZE each, page 1 =
// oldest); scrolling to the top loads the page before. The pill at the top
// says which page is on screen and jumps to the first or last one.
const MSG_SIZE = 60;
function renderMessages(msgs) {
  const box = $("#messages");
  box.replaceChildren();
  S.toolEls = {}; S.streamEl = null; S.streamText = "";
  rendered.clear();
  S.mpLo = S.mp ? S.mp.page : 1; S.mpBusy = false;
  if (S.mp && S.mp.pages > 1) box.append(msgPager());
  for (const m of msgs) { rendered.add(m.id); appendMessage(m); }
  tagPage(box, S.mpLo);
  scrollDown(true);
  renderMsgPager();
  msgFill();
}
// With steps hidden a page can be too short to scroll: load older pages
// until the chat scrolls (or the start is reached).
async function msgFill() {
  const box = $("#messages");
  for (let i = 0; i < 20 && S.mpLo > 1 && box.scrollHeight <= box.clientHeight + 200; i++) if (!(await msgLoadOlder())) break;
}
function tagPage(box, n) { for (const el of box.children) if (!el.dataset.pg && !el.classList.contains("msg-pager")) el.dataset.pg = n; }
function msgPager() {
  return h("div", { class: "msg-pager", dir: "ltr" },
    h("button", { class: "icon", type: "button", title: "First page (oldest messages)", "aria-label": "First page", onclick: () => msgGo(1) }, "⏮"),
    h("label", { class: "pager-pos" }, "Page ", h("input", { type: "number", min: 1, inputmode: "numeric", class: "mp-in", "aria-label": "Page",
      onchange: e => msgGo(+e.target.value), onkeydown: e => { if (e.key === "Enter") { e.preventDefault(); msgGo(+e.target.value); } } }), " of ", h("b", { class: "mp-n" })),
    h("button", { class: "icon", type: "button", title: "Last page (newest)", "aria-label": "Last page", onclick: () => { const b = $("#messages"); b.scrollTop = b.scrollHeight; } }, "⏭"),
    h("span", { class: "muted small mp-more" }));
}
function msgCurrentPage() {
  const box = $("#messages"), top = box.getBoundingClientRect().top + 40;
  if (box.scrollHeight - box.scrollTop - box.clientHeight < 4) return S.mp ? S.mp.pages : 1; // at the bottom: the last page
  for (const el of box.children) if (el.dataset.pg && el.getBoundingClientRect().bottom > top) return +el.dataset.pg;
  return S.mp ? S.mp.pages : 1;
}
function renderMsgPager() {
  const bar = $("#messages > .msg-pager");
  if (!bar || !S.mp) return;
  const inp = $(".mp-in", bar);
  if (document.activeElement !== inp) inp.value = msgCurrentPage();
  inp.max = S.mp.pages;
  $(".mp-n", bar).textContent = S.mp.pages;
  $(".mp-more", bar).textContent = S.mpLo > 1 ? "· scroll up for older" : "· start of chat";
}
async function msgLoadOlder() {
  if (S.mpBusy || !S.chat || !S.mp || S.mpLo <= 1) return false;
  S.mpBusy = true;
  const id = S.chat.id, n = S.mpLo - 1, box = $("#messages");
  let p;
  try { p = await api("GET", `/api/chats/${id}/messages?page=${n}&size=${S.mp.size}`); } catch { S.mpBusy = false; return false; }
  if (!S.chat || S.chat.id !== id) return false;
  const frag = h("div");
  for (const m of p.items) { if (rendered.has(m.id)) continue; rendered.add(m.id); appendMessage(m, frag); }
  tagPage(frag, n);
  const before = box.scrollHeight, anchor = $("#messages > .msg-pager");
  (anchor ? anchor.after.bind(anchor) : box.prepend.bind(box))(...frag.children);
  box.scrollTop += box.scrollHeight - before;
  S.mpLo = n; S.mpBusy = false;
  if (S.undoTurns) markUndo(S.undoTurns);
  renderMsgPager();
  return true;
}
// Jump to page n: earlier pages load in order, so there are never gaps.
async function msgGo(n) {
  if (!S.mp) return;
  n = Math.max(1, Math.min(S.mp.pages, n | 0));
  while (S.mpLo > n) { if (!(await msgLoadOlder())) break; }
  const el = $(`#messages > [data-pg="${n}"]`);
  if (el) { // leave room for the sticky page pill so it never covers the first bubble
    const box = $("#messages"), pill = $("#messages > .msg-pager");
    box.scrollTop += el.getBoundingClientRect().top - box.getBoundingClientRect().top - (pill ? pill.offsetHeight + 24 : 16);
  }
  renderMsgPager();
}
$("#messages").addEventListener("scroll", () => {
  if ($("#messages").scrollTop < 200) msgLoadOlder();
  renderMsgPager();
}, { passive: true });
function scrollDown(force) {
  const box = $("#messages");
  if (force || box.scrollHeight - box.scrollTop - box.clientHeight < 160) box.scrollTop = box.scrollHeight;
}
function argPreview(name, args) {
  if (!args) return "";
  return args.command || args.path || JSON.stringify(args);
}
function toolBlock(tc) {
  let args = tc.args;
  if (typeof args === "string") { try { args = JSON.parse(args); } catch { /* keep */ } }
  const el = h("details", { class: "tool" },
    h("summary", {}, h("span", { class: "tname", text: tc.name }),
      tc.server || (args && args.server) ? h("span", { class: "muted", text: "@" + (args.server || "") }) : null,
      h("span", { class: "targ", text: argPreview(tc.name, args) }),
      h("span", { class: "tstat", text: "…" })),
    h("pre", { text: JSON.stringify(args, null, 2) }));
  S.toolEls[tc.id] = el;
  return el;
}
function appendMessage(sm, into) {
  const m = sm.msg, box = into || $("#messages");
  if (m.role === "user" && m.nudge) {
    box.append(h("details", { class: "nudge-note muted small" }, h("summary", { text: `↻ sark nudged the model to continue (hidden message, ≈ ${fmtN(Math.round((m.content || "").length / 4))} tokens)` }), h("div", { dir: "ltr", text: m.content })));
    return;
  }
  if (m.role === "user") {
    let text = m.content || "", note = null;
    const END = "[/Editor changes]";
    if (text.startsWith("[Editor changes]") && text.includes(END)) {
      const i = text.indexOf(END);
      const block = text.slice("[Editor changes]".length, i).trim();
      const files = (block.match(/^\+\+\+ b\/(.+)$/gm) || []).map(x => x.slice(6));
      note = h("details", { class: "editor-note" }, h("summary", { text: "✎ Your editor changes" + (files.length ? ": " + files.join(", ") : "") }), h("pre", { dir: "ltr", text: block }));
      text = text.slice(i + END.length).trim();
    }
    let undoNote = null;
    if (text.startsWith("[Undo]")) {
      const lines = text.split("\n"), keep = [];
      let notes = [];
      for (const l of lines) (l.startsWith("[Undo]") && !keep.length ? notes : keep).push(l);
      undoNote = h("div", { class: "editor-note muted small", text: "↺ Earlier file changes were undone" });
      text = keep.join("\n").trim();
    }
    const imgs = (m.images || []).length ? h("div", { class: "msg-images" }, ...m.images.map(im => h("img", { src: `data:${im.mime};base64,${im.data}`, alt: "attached image", onclick: ev => window.open().document.write(`<img src="${ev.target.src}" style="max-width:100%">`) }))) : null;
    if (text === "(image attached)") text = "";
    const att = []; // collapse attached text files into a details block
    text = text.replace(/\n*\[Attached file: ([^\]]+)\]\n```\n([\s\S]*?)\n```/g, (_, name, body) => { att.push(h("details", { class: "editor-note" }, h("summary", { text: "📄 " + name }), h("pre", { dir: "ltr", text: body }))); return ""; }).trim();
    const el = h("div", { class: "msg user", "data-id": sm.id }, h("div", { class: "body", dir: "auto" }, undoNote, note, imgs, ...att, text));
    box.append(el);
    if (S.undoTurns && !into) markUndo(S.undoTurns);
  } else if (m.role === "assistant") {
    if (S.streamEl && !into) { S.streamEl.closest(".msg").remove(); S.streamEl = null; S.streamText = ""; }
    const body = h("div", { class: "body", dir: "auto" });
    body.innerHTML = md(m.content || ""); fixDir(body);
    const wrap = h("div", { class: "msg assistant" + ((m.content || "").trim() ? "" : " steps-only"), "data-id": sm.id }, body);
    (m.tool_calls || []).forEach(tc => wrap.append(toolBlock(tc)));
    // one line per turn (the sum of all its requests) on its last message;
    // messages from before v0.4.3 keep their own line
    if (sm.turn_usage || (!sm.in_turn && !sm.live && (sm.input_tokens || sm.output_tokens || sm.cost))) wrap.append(costButton(sm));
    box.append(wrap);
  } else if (m.role === "tool") {
    const el = S.toolEls[m.tool_call_id];
    const out = h("div", {}, h("pre", { class: "out", text: m.content }),
      ...(m.images || []).map(im => h("img", { class: "shot", src: `data:${im.mime};base64,${im.data}`, alt: "screenshot" })));
    if (el) {
      el.append(out);
      const st = $(".tstat", el);
      st.textContent = m.is_error ? "error" : "done";
      st.className = "tstat " + (m.is_error ? "err" : "ok");
    } else {
      box.append(h("details", { class: "tool" }, h("summary", {}, h("span", { class: "tname", text: m.tool_name || "tool" }), h("span", { class: "targ", text: "result" })), out));
    }
  }
  if (!into) scrollDown();
}
function notice(text, err) {
  $("#messages").append(h("div", { class: "notice" + (err ? " err" : ""), dir: "auto", text }));
  scrollDown();
}
function onDelta(t) {
  if (!S.streamEl) {
    if (S.running) { const w = $("#workingBtn .wl-text"); if (w) w.textContent = "Writing"; }
    S.streamEl = h("div", { class: "body streaming", dir: "auto" });
    $("#messages").append(h("div", { class: "msg assistant" }, S.streamEl));
    S.streamText = "";
  }
  S.streamText += t;
  S.streamEl.innerHTML = md(hideKeyNotes(S.streamText)); fixDir(S.streamEl);
  scrollDown();
}
function approvalCard(d) {
  const card = h("div", { class: "approval", id: "appr-" + d.call_id },
    h("div", {}, h("strong", { text: "Approval needed: " }), h("code", { text: d.name }), d.args && d.args.server ? h("span", { class: "muted", text: " on " + d.args.server }) : null),
    h("pre", { text: d.args && d.args.command ? d.args.command : JSON.stringify(d.args, null, 2) }),
    h("div", { class: "row" },
      h("button", { class: "primary", onclick: () => answer(d.call_id, true) }, "Approve"),
      h("button", { title: "Approve this and everything else until this task ends", onclick: () => api("POST", `/api/chats/${S.chat.id}/approve`, { all: true }) }, "Approve all"),
      h("button", { class: "danger", onclick: () => answer(d.call_id, false) }, "Deny")));
  $("#messages").append(card);
  scrollDown(true);
}
async function answer(callId, ok) {
  await api("POST", `/api/chats/${S.chat.id}/approve`, { call_id: callId, approved: ok });
}

// ---------- run control ----------
function setRunning(on) {
  S.running = on;
  show($("#btnSend"), true); // messages sent while running are queued and read before the next step
  const send = $("#btnSend");
  $(".cl", send).textContent = on ? "Queue" : "Send";
  send.title = on ? "Queue: the agent reads this before its next step" : "Send";
  send.setAttribute("aria-label", on ? "Queue message" : "Send");
  send.classList.toggle("queue", on);
  show($("#btnInterrupt"), on);
  show($("#btnStop"), on);
  show($("#btnPause"), on);
  const st = S.chat && S.chat.state;
  show($("#btnResume"), !on && ["paused", "capped", "stopped", "error"].includes(st));
  $("#chatProvider").disabled = on; $("#chatModel").disabled = on;
  composerMore();
}
// Phones: Interrupt / Pause / Resume live in the composer's ⋯ menu so the bar
// never gets wider than the screen; Send (Queue) and Stop stay visible.
const PHONE = matchMedia("(max-width: 640px)");
const SECONDARY = ["#btnInterrupt", "#btnPause", "#btnResume"];
function composerMore() {
  const any = SECONDARY.some(sel => !$(sel).classList.contains("hidden"));
  show($("#btnComposerMore"), any && PHONE.matches);
  $("#btnComposerMore").classList.toggle("dot", !$("#btnResume").classList.contains("hidden"));
  if (!any || !PHONE.matches) closeComposerMenu();
  else if (!$("#composerMenu").classList.contains("hidden")) fillComposerMenu();
}
function fillComposerMenu() {
  const m = $("#composerMenu");
  m.replaceChildren(...SECONDARY.map(sel => $(sel)).filter(b => !b.classList.contains("hidden")).map(b =>
    h("button", { type: "button", role: "menuitem", class: b.classList.contains("danger") ? "danger" : "", title: b.title,
      onclick: () => { closeComposerMenu(); b.click(); } },
      h("span", { class: "ci", "aria-hidden": "true", text: $(".ci", b).textContent }), h("span", { text: $(".cl", b).textContent }))));
}
function closeComposerMenu() {
  show($("#composerMenu"), false);
  $("#btnComposerMore").setAttribute("aria-expanded", "false");
}
$("#btnComposerMore").addEventListener("click", e => {
  e.stopPropagation();
  if (!$("#composerMenu").classList.contains("hidden")) return closeComposerMenu();
  fillComposerMenu(); show($("#composerMenu"), true);
  $("#btnComposerMore").setAttribute("aria-expanded", "true");
  const first = $("#composerMenu button"); if (first) first.focus();
});
document.addEventListener("click", e => { if (!e.target.closest("#composerMenu, #btnComposerMore")) closeComposerMenu(); });
document.addEventListener("keydown", e => { if (e.key === "Escape" && !$("#composerMenu").classList.contains("hidden")) { closeComposerMenu(); $("#btnComposerMore").focus(); } });
PHONE.addEventListener("change", composerMore);
function updateBanner() {
  const b = $("#banner"), c = S.chat;
  if (!c) return show(b, false);
  let t = "";
  if (c.state === "capped" || (c.cost_cap > 0 && c.cost >= c.cost_cap)) t = `Cost cap reached (${sarkCost.usd(c.cost)} of ${sarkCost.usd(c.cost_cap)}). Raise the cap above, then Resume.`;
  else if (c.state === "paused") t = "Paused. You can switch the model, then Resume to continue the same conversation.";
  b.textContent = t; show(b, !!t && !S.running);
}
function connectStream() {
  closeStream();
  const id = S.chat.id;
  const es = new EventSource(`/api/chats/${id}/stream`);
  S.es = es;
  es.onmessage = ev => {
    if (!S.chat || S.chat.id !== id) { es.close(); return; }
    handleEvent(JSON.parse(ev.data));
  };
  es.onerror = () => {
    // connection dropped without an "end" event: reload the chat and re-attach
    es.close();
    if (S.es === es) S.es = null;
    setTimeout(() => { if (S.chat && S.chat.id === id && !S.es) openChat(id); }, 1500);
  };
}
// Message ids already on screen. The server replays the whole run on every
// (re)connect, so replayed messages are skipped here.
const rendered = new Set();
function handleEvent(e) {
  switch (e.type) {
    case "delta": onDelta(e.data); break;
    case "message":
      if (rendered.has(e.data.id)) {
        if (e.data.msg.role === "assistant" && S.streamEl) { S.streamEl.closest(".msg").remove(); S.streamEl = null; S.streamText = ""; }
        break;
      }
      rendered.add(e.data.id);
      appendMessage({ ...e.data, live: true }); break;
    case "turn_usage": {
      const prev = S.turnAnchor && S.turnAnchor[e.data.turn];
      if (prev) { const old = $(`#messages .msg.assistant[data-id="${prev.id}"] > .msg-cost`); if (old) old.remove(); }
      const el = $(`#messages .msg.assistant[data-id="${e.data.msg_id}"]`);
      if (el) {
        const sm = { id: e.data.msg_id, chat_id: S.chat && S.chat.id, turn_usage: e.data.usage };
        const old = $(":scope > .msg-cost", el); if (old) old.remove();
        el.append(costButton(sm));
        (S.turnAnchor = S.turnAnchor || {})[e.data.turn] = sm;
      }
      break;
    }
    case "queued":
      if (!document.getElementById("q-" + e.data.id)) {
        $("#messages").append(h("div", { class: "msg user queued", id: "q-" + e.data.id, title: "Queued: the agent reads this before its next step" },
          h("div", { class: "body", dir: "auto" }, e.data.text || "", e.data.images ? ` 🖼×${e.data.images}` : "", h("div", { class: "muted small", text: "⏳ queued" }))));
        scrollDown(true);
      }
      break;
    case "dequeued": { const el = document.getElementById("q-" + e.data.id); if (el) el.remove(); break; }
    case "continuing": S.reattach = true; break;
    case "approval": if (!document.getElementById("appr-" + e.data.call_id)) approvalCard(e.data); break;
    case "approval_done": { const el = document.getElementById("appr-" + e.data.call_id); if (el) el.replaceWith(h("div", { class: "notice step-note", text: e.data.approved ? "Approved" : "Denied" })); break; }
    case "tool_start": { const el = S.toolEls[e.data.call_id]; if (el) $(".tstat", el).textContent = "running…"; workingLine(toolLabel(e.data.name || (el && $(".tname", el)?.textContent))); break; }
    case "cost": S.priced = e.data.priced; if (S.chat) { S.chat.cost_cap = e.data.cap; S.chat.tokens_in = e.data.tokens_in; S.chat.tokens_out = e.data.tokens_out; } updateCost(e.data.total); break;
    case "state": setState(e.data); setRunning(e.data === "running"); S.running = e.data === "running"; if (S.running) workingLine(); else { workingLine(false); refreshChatExtras(); } break;
    case "plan": renderPlan(e.data); break;
    case "browser": refreshBrowserChip(); break;
    case "title": if (S.chat) { S.chat.title = e.data; $("#chatTitle").value = e.data; const c = S.chats.find(x => x.id === S.chat.id); if (c) c.title = e.data; renderNav(); } break;
    case "notice": notice(e.data); break;
    case "model_switch": if (S.chat) { S.chat.provider_id = e.data.provider_id; S.chat.model = e.data.model; const c = S.chats.find(x => x.id === S.chat.id); if (c) { c.provider_id = e.data.provider_id; c.model = e.data.model; } renderChatHead(); } break;
    case "summary": notice("Older context was summarized."); break;
    case "error": notice("Error: " + e.data, true); break;
    case "trace": addTrace(e.data); break;
    case "end":
      S.running = false; workingLine(false);
      closeStream();
      if (S.streamEl) S.streamEl.classList.remove("streaming");
      setState(e.data.state); setRunning(false); updateBanner();
      api("GET", "/api/chats").then(cs => { S.chats = cs; renderNav(); });
      if (S.reattach && S.chat) { S.reattach = false; const id = S.chat.id; setTimeout(() => { if (S.chat && S.chat.id === id) openChat(id); }, 400); }
      break;
  }
}

// ---- attachments: images (resized in the browser) and text files ----
S.files = [];
function renderAttach() {
  const box = $("#attachList");
  box.replaceChildren(...S.files.map((f, i) => h("span", { class: "attach-chip" },
    f.mime.startsWith("image/") ? h("img", { src: `data:${f.mime};base64,${f.data}`, alt: "" }) : h("span", { text: "📄" }),
    h("span", { class: "an", text: f.name }),
    h("button", { type: "button", title: "Remove", onclick: () => { S.files.splice(i, 1); renderAttach(); } }, "✕"))));
  show(box, S.files.length > 0);
}
function readAs(file, how) {
  return new Promise((res, rej) => { const r = new FileReader(); r.onload = () => res(r.result); r.onerror = rej; r[how](file); });
}
async function shrinkImage(file) {
  const url = await readAs(file, "readAsDataURL");
  const img = await new Promise((res, rej) => { const i = new Image(); i.onload = () => res(i); i.onerror = rej; i.src = url; });
  const k = Math.min(1, 1600 / Math.max(img.width, img.height));
  if (k === 1 && file.size < 1.5e6 && file.type !== "image/gif") return { mime: file.type, data: url.split(",")[1] };
  const c = document.createElement("canvas"); c.width = Math.round(img.width * k); c.height = Math.round(img.height * k);
  c.getContext("2d").drawImage(img, 0, 0, c.width, c.height);
  return { mime: "image/jpeg", data: c.toDataURL("image/jpeg", 0.85).split(",")[1] };
}
async function addFiles(list) {
  for (const f of list) {
    try {
      if (f.type.startsWith("image/")) { const im = await shrinkImage(f); S.files.push({ name: f.name || "image", ...im }); }
      else {
        if (f.size > 300 * 1024) { notice(`${f.name} is larger than 300 KB; put it in the project folder instead.`, true); continue; }
        const url = await readAs(f, "readAsDataURL");
        S.files.push({ name: f.name, mime: f.type || "text/plain", data: url.split(",")[1] || "" });
      }
    } catch (err) { notice(`Could not read ${f.name}: ${err.message || err}`, true); }
  }
  renderAttach();
}
$("#btnAttach").addEventListener("click", () => $("#fileInput").click());
$("#fileInput").addEventListener("change", async e => { await addFiles([...e.target.files]); e.target.value = ""; });
$("#input").addEventListener("paste", e => {
  const fs = [...(e.clipboardData && e.clipboardData.files || [])];
  if (fs.length) { e.preventDefault(); addFiles(fs); }
});
for (const ev of ["dragover", "drop"]) $("#chatView") && $("#chatView").addEventListener(ev, e => {
  if (!e.dataTransfer || ![...e.dataTransfer.types].includes("Files")) return;
  e.preventDefault();
  if (ev === "drop") addFiles([...e.dataTransfer.files]);
});

$("#composer").addEventListener("submit", async e => {
  e.preventDefault();
  const text = $("#input").value;
  if ((!text.trim() && !S.files.length) || !S.chat) return;
  try {
    const r = await api("POST", `/api/chats/${S.chat.id}/send`, { text, files: S.files });
    $("#input").value = ""; $("#input").dispatchEvent(new Event("input")); S.files = []; renderAttach();
    if (r && r.queued) { if (!S.es) connectStream(); return; } // shown as "queued" by the run's event
    setRunning(true); show($("#banner"), false);
    connectStream();
  } catch (err) { notice(err.message, true); }
});
$("#input").addEventListener("keydown", e => {
  // Enter sends; Shift+Enter adds a new line. Ignore Enter while an IME is composing.
  // On touch phones Enter makes a new line; the Send button sends.
  if (e.key === "Enter" && !e.shiftKey && !e.isComposing && e.keyCode !== 229 && !TOUCH) { e.preventDefault(); $("#composer").requestSubmit(); }
});
$("#btnStop").addEventListener("click", () => api("POST", `/api/chats/${S.chat.id}/stop`));
$("#btnPause").addEventListener("click", () => api("POST", `/api/chats/${S.chat.id}/pause`));
$("#btnInterrupt").addEventListener("click", async () => {
  const r = await api("POST", `/api/chats/${S.chat.id}/interrupt`).catch(err => ({ error: err.message }));
  if (r && !r.ok) notice(r.error || "Nothing to interrupt right now (the model is thinking); your queued message is read after this step.");
});
$("#btnResume").addEventListener("click", async () => {
  try {
    await api("POST", `/api/chats/${S.chat.id}/resume`);
    setRunning(true); show($("#banner"), false); connectStream();
  } catch (err) { notice(err.message, true); }
});

// ---------- trace panel ----------
function traceOpen() { return !$("#trace").classList.contains("hidden"); }
$$("[data-toggle-trace]").forEach(b => b.addEventListener("click", () => {
  const on = !traceOpen();
  show($("#trace"), on); localStorage.setItem("trace", on ? "1" : "0");
  if (on) resetTrace();
}));
$$("[data-toggle-sidebar]").forEach(b => b.addEventListener("click", e => { e.stopPropagation(); $("#sidebar").classList.toggle("open"); }));
// narrow screens: a tap outside the open chat list closes it
document.addEventListener("click", e => {
  const sb = $("#sidebar");
  if (sb.classList.contains("open") && !e.target.closest("#sidebar, [data-toggle-sidebar], #settings")) sb.classList.remove("open");
});
$("#btnTraceRefresh").addEventListener("click", resetTrace);
// Behind the scenes is paged on the server (fixed pages, page 1 = oldest).
// The list keeps at most TRACE_KEEP pages in the DOM: scrolling up loads the
// page before, scrolling down the page after, and the far end is dropped.
const TRACE_SIZE = 50, TRACE_KEEP = 5;
const T = { lo: 0, hi: 0, pages: 1, total: 0, lastId: 0, busy: false, gen: 0 };
function traceQuery() { return S.sel ? (S.sel.type === "chat" ? "chat_id=" + S.sel.id : "project_id=" + S.sel.id) : ""; }
function resetTrace() { jumpTrace(0); }
function traceBlocks() { return $$("#traceList > .tpage"); }
function traceEmpty() {
  const list = $("#traceList");
  if (!traceBlocks().some(b => b.children.length) && !$(".trace-empty", list))
    list.append(h("div", { class: "muted small trace-empty", text: "Nothing yet. System prompt, model requests/responses and tool calls appear here." }));
}
async function fetchTracePage(params) {
  const q = traceQuery(); if (!q) return null;
  return api("GET", `/api/traces?${q}&size=${TRACE_SIZE}&${params}`);
}
function tracePageInfo(p) {
  T.pages = p.pages; T.total = p.total; T.lastId = Math.max(T.lastId, p.last_id || 0);
  if (p.totals) { T.totals = p.totals; renderTraceTotals(); }
}
// traceUsage reads tokens and cost from a record (model requests, summary,
// memory review) and the size of a tool result.
function traceUsage(t) {
  const d = t.data || {};
  const u = d.usage || (d.body && d.body.usage) || null;
  if (!u) return null;
  return { in: u.in ?? u.input_tokens ?? 0, out: u.out ?? u.output_tokens ?? 0, cached: u.cached ?? u.cache_read ?? 0, cost: d.cost || 0 };
}
function renderTraceTotals() {
  const el = $("#traceTotals"); if (!el) return;
  const t = T.totals || {};
  const m = money(t.cost || 0);
  el.textContent = `Total: in ${fmtN(t.input)} · out ${fmtN(t.output)}${m ? " · " + m : ""}`;
}
function pageSubtotal(items) {
  let i = 0, o = 0, c = 0, cost = 0, tool = 0, n = 0;
  for (const t of items) {
    const u = traceUsage(t);
    if (u) { n++; i += u.in; o += u.out; c += u.cached; cost += u.cost; }
    if (t.kind === "tool_result") tool += (t.data && t.data.tokens_est) || Math.round(((t.data && t.data.output) || "").length / 4);
  }
  const m = money(cost);
  return `This page: ${n} model call${n === 1 ? "" : "s"} · in ${fmtN(i)} · out ${fmtN(o)}${c ? " · " + fmtN(c) + " cached" : ""}${m ? " · " + m : ""} · tool results ≈ ${fmtN(tool)} tokens`;
}
function traceBlock(p) {
  const blk = h("div", { class: "tpage", "data-page": p.page });
  blk.append(h("div", { class: "tsub muted small", dir: "ltr", text: pageSubtotal(p.items) }));
  p.items.forEach((t, i) => blk.append(traceItem(t, (p.page - 1) * p.size + i + 1)));
  return blk;
}
// Open page n (0 = last) on its own; focusId scrolls to and opens that record.
async function jumpTrace(n, opts = {}) {
  const list = $("#traceList");
  const gen = ++T.gen;
  list.replaceChildren(); T.lo = T.hi = 0; T.lastId = 0; T.busy = true;
  if (!traceOpen() || !S.sel) { T.busy = false; renderTracePager(); return; }
  let p;
  try { p = await fetchTracePage(opts.msgId ? "msg_id=" + opts.msgId : "page=" + n); }
  catch (e) { T.busy = false; if (gen === T.gen) list.replaceChildren(h("div", { class: "muted small", text: e.message })); return; }
  if (gen !== T.gen || !p) return;
  tracePageInfo(p);
  T.lo = T.hi = p.page;
  list.append(traceBlock(p));
  traceEmpty();
  const focus = p.focus_id ? $(`.tr[data-id="${p.focus_id}"]`, list) : null;
  if (focus) { focus.classList.add("focus"); focus.scrollIntoView({ block: "start" }); list.scrollTop = Math.max(0, list.scrollTop - 4); }
  else if (n === 0 || n >= p.pages) list.scrollTop = list.scrollHeight;
  else list.scrollTop = 0;
  T.busy = false;
  renderTracePager();
  // a short page may not fill the panel: load neighbours until it scrolls
  traceFill(gen);
}
async function traceFill(gen) {
  const list = $("#traceList");
  for (let i = 0; i < TRACE_KEEP - 1 && gen === T.gen && list.scrollHeight <= list.clientHeight + 40; i++) {
    if (T.lo > 1) await traceLoad(-1); else if (T.hi < T.pages) await traceLoad(1); else break;
  }
}
// Load the page before (dir -1) or after (dir 1) what is shown.
async function traceLoad(dir) {
  const n = dir < 0 ? T.lo - 1 : T.hi + 1;
  if (T.busy || n < 1 || n > T.pages) return;
  T.busy = true;
  const gen = T.gen, list = $("#traceList");
  let p;
  try { p = await fetchTracePage("page=" + n); } catch { T.busy = false; return; }
  if (gen !== T.gen || !p || p.page !== n) { T.busy = false; return; }
  tracePageInfo(p);
  const blk = traceBlock(p);
  if (dir < 0) {
    const before = list.scrollHeight;
    list.prepend(blk); T.lo = n;
    list.scrollTop += list.scrollHeight - before; // keep what is on screen still
    while (traceBlocks().length > TRACE_KEEP) { traceBlocks().pop().remove(); T.hi--; }
  } else {
    list.append(blk); T.hi = n;
    while (traceBlocks().length > TRACE_KEEP) {
      const first = traceBlocks()[0], hgt = first.offsetHeight + 8;
      first.remove(); T.lo++; list.scrollTop -= hgt;
    }
  }
  T.busy = false;
  renderTracePager();
}
$("#traceList").addEventListener("scroll", () => {
  const list = $("#traceList");
  if (list.scrollTop < 300) traceLoad(-1);
  else if (list.scrollHeight - list.scrollTop - list.clientHeight < 300) traceLoad(1);
  renderTracePager();
}, { passive: true });
// the page the top of the panel is showing
function traceCurrentPage() {
  const list = $("#traceList"), top = list.getBoundingClientRect().top + 8;
  if (T.hi && list.scrollHeight - list.scrollTop - list.clientHeight < 4 && list.scrollTop > 0) return T.hi; // at the bottom: the newest page shown
  for (const b of traceBlocks()) if (b.getBoundingClientRect().bottom > top) return +b.dataset.page;
  return T.hi || 1;
}
function renderTracePager() {
  const bar = $("#tracePager");
  show(bar, T.total > 0);
  if (!T.total) return;
  const cur = traceCurrentPage();
  const inp = $("#tracePageInput");
  if (document.activeElement !== inp) inp.value = cur;
  inp.max = T.pages;
  $("#tracePages").textContent = T.pages;
  $("#traceTotal").textContent = fmtN(T.total) + (T.total === 1 ? " record" : " records");
  $("#traceFirst").disabled = $("#tracePrev").disabled = cur <= 1;
  $("#traceLast").disabled = $("#traceNext").disabled = cur >= T.pages;
}
function traceGo(n) {
  n = Math.max(1, Math.min(T.pages, n | 0));
  const blk = $(`#traceList > .tpage[data-page="${n}"]`);
  if (blk) { blk.scrollIntoView({ block: "start" }); renderTracePager(); return; }
  jumpTrace(n);
}
$("#traceFirst").addEventListener("click", () => traceGo(1));
$("#tracePrev").addEventListener("click", () => traceGo(traceCurrentPage() - 1));
$("#traceNext").addEventListener("click", () => traceGo(traceCurrentPage() + 1));
$("#traceLast").addEventListener("click", () => {
  if (T.hi === T.pages) { const l = $("#traceList"); l.scrollTop = l.scrollHeight; renderTracePager(); } else jumpTrace(0);
});
$("#tracePageInput").addEventListener("change", e => traceGo(+e.target.value));
$("#tracePageInput").addEventListener("keydown", e => { if (e.key === "Enter") { e.preventDefault(); traceGo(+e.target.value); } });
// Open Behind the scenes at the turn that produced this reply.
function openTraceForMessage(sm) {
  if (!traceOpen()) { show($("#trace"), true); localStorage.setItem("trace", "1"); }
  jumpTrace(0, { msgId: sm.id });
}
function traceItem(t, num) {
  let label = "";
  const d = t.data || {};
  if (t.kind === "tool_call" || t.kind === "tool_result") label = d.name || "";
  if (t.kind === "request") label = (d.model || "") + " · " + ((d.messages || d.contents || []).length) + " msgs";
  const u = traceUsage(t);
  if (u) { const m = money(u.cost); label = (label ? label + " · " : "") + `in ${fmtN(u.in)} / out ${fmtN(u.out)}` + (u.cached ? ` · ${fmtN(u.cached)} cached` : "") + (m && u.cost ? " · " + m : "") + (d.error ? " · error" : ""); }
  if (t.kind === "tool_result") label += ` · ≈ ${fmtN(d.tokens_est || Math.round((d.output || "").length / 4))} tokens`;
  if (t.kind === "nudge") label = `≈ ${fmtN(d.tokens_est || 0)} tokens · ${d.count}/${d.max}`;
  if (d.truncated_raw) label = "cut (Settings > General: Behind the scenes record size)";
  const pre = h("pre");
  const el = h("details", { class: "tr", "data-id": t.id },
    h("summary", {}, h("span", { class: "tn muted", text: "#" + num }), h("span", { class: "k " + t.kind, text: t.kind }), h("span", { class: "muted lbl", text: label }),
      h("span", { class: "spacer" }), h("span", { class: "muted tm", text: (S.sel && S.sel.type === "project" ? "#" + t.chat_id + " " : "") + new Date(t.created * 1000).toLocaleTimeString() })),
    pre);
  el.addEventListener("toggle", () => {
    if (el.open && !pre.textContent) {
      let v = d;
      if (t.kind === "system_prompt") v = d.system;
      pre.textContent = typeof v === "string" ? v : JSON.stringify(v, null, 2);
    }
  });
  return el;
}
// A record streamed live while the chat runs.
function addTrace(t) {
  if (!traceOpen() || T.busy && !T.hi || t.id <= T.lastId) return;
  if (S.sel && S.sel.type === "chat" && t.chat_id !== S.sel.id) return;
  const atTail = T.hi === T.pages || !T.total; // the newest page is on screen
  T.total++; T.pages = Math.max(1, Math.ceil(T.total / TRACE_SIZE));
  T.lastId = t.id;
  if (!atTail) { renderTracePager(); return; }
  const list = $("#traceList");
  const em = $(".trace-empty", list); if (em) em.remove();
  const atBottom = list.scrollHeight - list.scrollTop - list.clientHeight < 60;
  let blk = traceBlocks().pop();
  if (!blk || +blk.dataset.page !== T.pages) {
    blk = h("div", { class: "tpage", "data-page": T.pages }); list.append(blk); T.hi = T.pages; if (!T.lo) T.lo = T.pages;
    while (traceBlocks().length > TRACE_KEEP) { const f = traceBlocks()[0], hgt = f.offsetHeight + 8; f.remove(); T.lo++; if (!atBottom) list.scrollTop -= hgt; }
  }
  blk.append(traceItem(t, T.total));
  const u = traceUsage(t);
  if (u && T.totals) { T.totals.input += u.in; T.totals.output += u.out; T.totals.cost += u.cost; renderTraceTotals(); }
  if (atBottom) list.scrollTop = list.scrollHeight; // follow new items only when already at the bottom
  renderTracePager();
}

// ---------- settings ----------
$("#btnSettings").addEventListener("click", openSettings);
$("#btnCloseSettings").addEventListener("click", async () => { show($("#settings"), false); await loadAll(); if (S.chat) renderChatHead(); });
$$(".tabs button").forEach(b => b.addEventListener("click", () => {
  $$(".tabs button").forEach(x => x.classList.toggle("active", x === b));
  $$(".tab").forEach(t => show(t, t.id === "tab-" + b.dataset.tab));
}));
async function openSettings() {
  await loadAll();
  show($("#settings"), true);
  const s = S.settings, f = $("#generalForm");
  f.cost_display.value = s.cost_display || "toman";
  for (const k of ["approval_mode", "remote_approval_mode", "agent_style", "default_cost_cap", "shell_timeout_sec", "max_steps", "max_output_tokens", "custom_instructions"]) f[k].value = s[k] ?? "";
  f.show_msg_cost.checked = !s.hide_msg_cost;
  f.trace_max_kb.value = String(s.trace_max_kb || 0);
  if (f.trace_max_kb.selectedIndex < 0) { f.trace_max_kb.append(h("option", { value: s.trace_max_kb, text: s.trace_max_kb + " KB" })); f.trace_max_kb.value = String(s.trace_max_kb); }
  renderCtxDefaults();
  f.context_budget.value = String(s.context_budget || 0);
  if (f.context_budget.value === "" || f.context_budget.selectedIndex < 0) { f.context_budget.append(h("option", { value: s.context_budget, text: s.context_budget + " tokens" })); f.context_budget.value = String(s.context_budget); }
  f.default_provider_id.replaceChildren(h("option", { value: "0", text: "— first provider —" }), ...S.providers.map(p => h("option", { value: p.id, text: p.name })));
  f.default_provider_id.value = String(s.default_provider_id || 0);
  loadDefaultModels(s.default_model || "");
  renderFallbacks(s.fallback_models || []);
  f.switch_after_sec.value = String(s.silence_switch_sec ?? 1800);
  if (f.switch_after_sec.selectedIndex < 0) { f.switch_after_sec.append(h("option", { value: s.silence_switch_sec, text: Math.round(s.silence_switch_sec / 60) + " minutes" })); f.switch_after_sec.value = String(s.silence_switch_sec); }
  f.allowed_dirs.value = (s.allowed_dirs || []).join("\n");
  $("#sandboxNote").textContent = S.me && S.me.sandbox
    ? "Sandbox: bubblewrap is active — shell commands can only write inside allowed directories."
    : "Sandbox: bubblewrap not available — " + (S.me && S.me.sandbox_warning || "") + " Install the 'bubblewrap' package (on Ubuntu 24.04 also allow unprivileged user namespaces for bwrap) to restore isolation.";
  renderProviders(); renderServers(); renderPricing(); renderHostInfo(); renderGitHub(); renderMemories(); renderBrowser(); renderTelegram(); renderPersona(); renderExitProxy(); renderBrowserTab();
  if (S.me && S.me.desktop) renderNode();
}
async function renderHostInfo() {
  const box = $("#hostInfo");
  let i;
  try { i = await api("GET", "/api/host-info"); } catch (err) { box.textContent = err.message; return; }
  const row = (k, v) => h("div", { class: "hi-row" }, h("span", { class: "muted", text: k }), h("code", { dir: "ltr", text: v }));
  const modes = { autonomous: "runs every command without asking", safe: "read-only commands run freely, others ask you first", all: "asks before every command and file change" };
  box.replaceChildren(
    h("h3", { text: "This server (where sark itself runs)" }),
    h("p", { class: "muted small", text: "When the agent is not using one of your SSH servers, it works here. Files it creates go into the working directory below (or the project's own directory)." }),
    row("Default working directory", i.workspace),
    row("Allowed directories", (i.allowed_dirs || []).join(", ")),
    row("Runs as user", `${i.user || "?"} (uid ${i.uid || "?"})${i.is_root ? " — root!" : ""}`),
    row("Groups", (i.groups || []).join(", ") || "—"),
    row("sudo / root", i.is_root ? "yes (running as root)" : "no — cannot use sudo or change system files"),
    row("Sandbox", i.sandbox ? "bubblewrap on: commands can write only inside allowed directories; sark's own data is hidden" : "off: commands are limited only by the user's own permissions" + (i.sandbox_note ? " — " + i.sandbox_note : "")),
    row("Approvals here", modes[i.approval_mode] || i.approval_mode),
    h("p", { class: "muted small", text: "To give it more room, add directories to “Allowed directories” below (the sark user also needs Linux permission on them, e.g. chown -R sark:sark /path)." }));
}
async function loadDefaultModels(current) {
  const f = $("#generalForm");
  let pid = +f.default_provider_id.value || (S.providers[0] && S.providers[0].id) || 0;
  fillModelSelect(f.default_model, [], current, "Loading models…");
  fillModelSelect(f.default_model, await providerModelList(pid), current, "— provider's default model —");
}
$("#generalForm").default_provider_id.addEventListener("change", () => loadDefaultModels(""));
$("#generalForm").default_model.addEventListener("change", e => pickedModel(e.target));
$("#generalForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target;
  const body = { ...S.settings,
    approval_mode: f.approval_mode.value, remote_approval_mode: f.remote_approval_mode.value,
    agent_style: f.agent_style.value, cost_display: f.cost_display.value, summarize_level: S.settings.summarize_level || "", context_budget: +f.context_budget.value,
    default_cost_cap: +f.default_cost_cap.value, shell_timeout_sec: +f.shell_timeout_sec.value,
    max_steps: +f.max_steps.value, max_output_tokens: +f.max_output_tokens.value,
    default_provider_id: +f.default_provider_id.value, default_model: f.default_model.value === OTHER ? "" : f.default_model.value,
    custom_instructions: f.custom_instructions.value, fallback_models: collectFallbacks(), silence_switch_sec: +f.switch_after_sec.value,
    allowed_dirs: f.allowed_dirs.value.split("\n").map(x => x.trim()).filter(Boolean), hide_msg_cost: !f.show_msg_cost.checked,
    trace_max_kb: +f.trace_max_kb.value };
  try {
    S.settings = await api("PUT", "/api/settings", body);
    applyCostPref();
    let msg = "Saved.";
    if (f.apply_all.checked && body.default_model) {
      const pid = body.default_provider_id || (S.providers[0] && S.providers[0].id);
      const r = await api("POST", "/api/default-model", { provider_id: pid, model: body.default_model, all_chats: true });
      msg = `Saved. ${r.chats_updated} chats now use ${body.default_model}.`;
      f.apply_all.checked = false; S.chats = await api("GET", "/api/chats"); renderNav();
    }
    $("#generalMsg").textContent = msg; renderHostInfo();
  }
  catch (err) { $("#generalMsg").textContent = err.message; }
});

// providers
function renderProviders() {
  const list = $("#providerList");
  list.replaceChildren();
  if (!S.providers.length) list.append(h("p", { class: "muted", text: "No providers yet. Add Anthropic, OpenAI, Google Gemini, or any OpenAI-compatible endpoint (OpenRouter: https://openrouter.ai/api/v1, Ollama: http://127.0.0.1:11434/v1)." }));
  for (const p of S.providers) {
    const res = h("div", { class: "result" });
    const panel = h("div", { class: "model-panel hidden" });
    list.append(h("div", { class: "list-item" },
      h("div", { class: "meta" }, h("strong", { text: p.name }), " ", h("span", { class: "muted small", text: `${p.kind} · ${p.base_url || "default URL"} · ${p.has_key ? "key saved" : "no key"} · ${p.default_model || "no default model"}` })),
      h("button", { onclick: async () => {
        res.textContent = "Testing…"; res.className = "result";
        try {
          const r = await api("POST", `/api/providers/${p.id}/test`);
          res.className = "result " + (r.ok ? "ok-text" : "err-text");
          res.textContent = r.ok ? `✓ Connected (${r.latency_ms} ms) — ${r.models.length} models: ${r.models.slice(0, 12).join(", ")}${r.models.length > 12 ? "…" : ""}` : "✗ " + r.error;
        } catch (err) { res.className = "result err-text"; res.textContent = "✗ " + err.message; }
      } }, "Test connection"),
      h("button", { onclick: () => toggleModelCards(p, panel) }, "Models"),
      h("button", { onclick: () => editProvider(p) }, "Edit"),
      h("button", { class: "danger", onclick: async () => { if (confirm("Delete provider " + p.name + "?")) { await api("DELETE", "/api/providers/" + p.id); await loadAll(); renderProviders(); } } }, "Delete"),
      res, panel));
  }
  modelSheetWidth();
}
// ---- model table: every model of a provider with price, context, what it
// is good for and its test result; tick Active to offer it in the chat's
// model dropdown, pick Default for new chats, click a header to sort.
const MT_COLS = [
  { k: "active", t: "Active", c: "stick s1" }, { k: "default", t: "Def.", c: "stick s2" }, { k: "model", t: "Model · test", c: "stick s3" }, { k: "tags", t: "Good for" },
  { k: "input", t: "Input /1M", c: "num" }, { k: "output", t: "Output /1M", c: "num" }, { k: "cached", t: "Cached /1M", c: "num" },
  { k: "peak", t: "Peak in / out /1M", c: "num" }, { k: "context", t: "Context", c: "num" }, { k: "tools", t: "Tools" }];
const MT_SORTS = [["status", "Working first"], ["rank", "Popular (provider rank)"], ["model", "Name"], ["input", "Input price"], ["output", "Output price"], ["context", "Context"]];
const MT_SRC = { url: ["P", "Price from the provider's own price list (Pricing URL)"], provider: ["P", "Price from the provider's model list"], manual: ["M", "Your price (exact entry in Settings > Pricing) — wins over everything"], table: ["T", "Price from the Settings > Pricing table (prefix match)"], unknown: ["?", "Price unknown — click ✎ to enter it"] };
let fxCache = null;
async function usdToman(refresh) {
  if (!refresh && fxCache && Date.now() - fxCache.got < 5 * 60e3) return fxCache;
  try { fxCache = await api("GET", "/api/fx/usd-toman" + (refresh ? "?refresh=1" : "")); fxCache.got = Date.now(); } catch (e) { fxCache = fxCache || { rate: 0 }; }
  return fxCache;
}
const fmtUsd = v => v == null ? "—" : v === 0 ? "0" : v < 0.01 ? v.toPrecision(2) : v < 10 ? v.toFixed(3).replace(/0$/, "") : v.toFixed(2);
const fmtCtx = n => !n ? "—" : n >= 1e6 ? (n / 1e6).toFixed(1).replace(/\.0$/, "") + "M" : Math.round(n / 1000) + "K";
function modelSheetWidth() { // the settings sheet takes the whole window while a model table is open
  const sheet = $("#settings .sheet");
  if (sheet) sheet.classList.toggle("wide", !!document.querySelector("#providerList .model-panel:not(.hidden)"));
}
async function toggleModelCards(p, panel, refresh) {
  panel.classList.add("model-panel");
  if (!refresh && !panel.classList.contains("hidden")) { show(panel, false); modelSheetWidth(); return; }
  show(panel, true); modelSheetWidth();
  panel.replaceChildren(h("div", { class: "muted small", text: "Loading models…" }));
  let data;
  const fxP = usdToman();
  try { data = await api("GET", `/api/providers/${p.id}/model-cards${refresh ? "?refresh=1" : ""}`); }
  catch (err) { panel.replaceChildren(h("div", { class: "err-text small", text: "✗ " + err.message })); return; }
  let fx = await fxP;
  const o = { rate: fx.rate || 0 };
  const models = data.models || [];
  const isDefault = m => S.settings.default_model === m.model && (+S.settings.default_provider_id || (S.providers[0] && S.providers[0].id)) === p.id;
  const val = (m, k) => {
    switch (k) {
      case "active": return m.enabled ? 0 : 1;
      case "default": return isDefault(m) ? 0 : 1;
      case "model": return m.model.toLowerCase();
      case "tags": return (m.tags || []).length ? -(m.tags || []).length : null;
      case "peak": return m.peak_in == null ? null : m.peak_in;
      case "rank": return m.rank || (m.pinned ? 0.5 : null);
      case "context": return m.context || null;
      case "tools": return m.tools == null ? null : m.tools ? 0 : 1;
      case "status": return m.status === "ok" ? m.latency_ms : m.status === "fail" ? 1e12 : null;
      default: return m[k] == null ? null : m[k];
    }
  };
  let sort = { k: "status", dir: 1 };
  try { sort = Object.assign(sort, JSON.parse(localStorage.getItem("sark.modelTableSort") || "{}")); } catch (e) { /* default */ }
  const filter = h("input", { type: "search", placeholder: "Search name or id…", dir: "ltr" });
  const useSel = h("select", { title: "Good for" }, ...["all", "cheap", "fast", "image", "tools", "thinking"].map(v => h("option", { value: v, text: v === "all" ? "All uses" : v })));
  const sortSel = h("select", { title: "Sort" }, ...MT_SORTS.map(([v, t]) => h("option", { value: v, text: "Sort: " + t })));
  const curSel = h("select", { title: "Currency" }, h("option", { value: "usd", text: "$" }), h("option", { value: "toman", text: "Toman" }), h("option", { value: "both", text: "$ + Toman" }));
  curSel.value = localStorage.getItem("sark.modelCurrency") || "both";
  const onlyActive = h("input", { type: "checkbox" }), onlyWorking = h("input", { type: "checkbox" });
  const count = h("span", { class: "muted small" });
  const tbody = h("tbody");
  const ths = MT_COLS.map(c => h("th", { class: (c.c || "") + " sortable", "data-k": c.k, title: "Sort by " + c.t, onclick: () => {
    sort = sort.k === c.k ? { k: c.k, dir: -sort.dir } : { k: c.k, dir: 1 };
    localStorage.setItem("sark.modelTableSort", JSON.stringify(sort)); apply();
  } }, c.t, h("span", { class: "sort-ind" })));
  o.cur = curSel.value;
  const table = h("table", { class: "model-table", dir: "ltr" }, h("thead", {}, h("tr", {}, ...ths)), tbody);
  Object.assign(o, { isDefault, onChange: () => updateCount(), onDefault: () => rows.forEach(r => r.paint()) });
  const rows = models.map(m => modelRow(p, m, o));
  function updateCount() {
    const vis = rows.filter(r => !r.classList.contains("hidden")).length;
    const a = models.filter(m => m.enabled).length, ok = models.filter(m => m.status === "ok").length;
    count.textContent = `${vis === models.length ? models.length : vis + " of " + models.length} models · ${ok} working · ${a} active` + (a ? "" : " (none active: the chat shows all)");
  }
  function apply() {
    const q = filter.value.trim().toLowerCase(), use = useSel.value;
    const idx = models.map((_, i) => i);
    idx.sort((a, b) => {
      const x = val(models[a], sort.k), y = val(models[b], sort.k);
      if (x == null && y == null) return models[a].model.localeCompare(models[b].model);
      if (x == null) return 1; // unknowns last either way
      if (y == null) return -1;
      const c = typeof x === "string" ? x.localeCompare(y) : x - y;
      return c * sort.dir || models[a].model.localeCompare(models[b].model);
    });
    tbody.append(...idx.map(i => rows[i]));
    rows.forEach((r, i) => { const m = models[i];
      show(r, (!q || m.model.toLowerCase().includes(q) || (m.name || "").toLowerCase().includes(q)) && (use === "all" || (m.tags || []).includes(use))
        && (!onlyActive.checked || m.enabled) && (!onlyWorking.checked || m.status === "ok")); });
    sortSel.value = MT_SORTS.some(([v]) => v === sort.k) ? sort.k : "";
    ths.forEach(th => { const on = th.dataset.k === sort.k; th.classList.toggle("sorted", on); th.lastChild.textContent = on ? (sort.dir > 0 ? " ▲" : " ▼") : ""; });
    updateCount();
  }
  filter.addEventListener("input", apply);
  for (const el of [useSel, onlyActive, onlyWorking]) el.addEventListener("change", apply);
  curSel.addEventListener("change", () => { localStorage.setItem("sark.modelCurrency", curSel.value); o.cur = curSel.value; rows.forEach(r => r.paint()); });
  sortSel.addEventListener("change", () => { sort = { k: sortSel.value, dir: 1 }; localStorage.setItem("sark.modelTableSort", JSON.stringify(sort)); apply(); });
  const testVisible = h("button", { onclick: async () => {
    const vis = rows.filter(r => !r.classList.contains("hidden"));
    if (vis.length > 30 && !confirm(`Test ${vis.length} models? Each test is a tiny paid request.`)) return;
    for (const r of vis) await r.runTest();
    apply();
  } }, "Test visible");
  const activateWorking = h("button", { title: "Tick Active on every model that passed its test", onclick: async () => {
    const todo = rows.filter((r, i) => models[i].status === "ok" && !models[i].enabled);
    if (!todo.length) { alert("No working model left to activate. Test some first."); return; }
    for (const r of todo) await r.setActive(true);
    apply();
  } }, "Activate working");
  const fxNote = h("span", { class: "muted small" });
  const paintFx = () => {
    fxNote.title = fx.from === "manual" ? "Manual rate (Settings > Pricing)" : fx.auto && fx.auto.source ? `${fx.auto.source}, ${new Date(fx.auto.at * 1000).toLocaleString()}` : "";
    fxNote.textContent = o.rate ? `1 $ = ${fmtN(Math.round(o.rate))} Toman${fx.from === "manual" ? " (manual)" : ""}` : "Toman rate: fetching…";
    if (shop) fxNote.textContent = `${shop.provider} rate: ${fmtN(Math.round(shop.fx))} Toman/$ (its own Toman prices)` + (o.rate ? ` · others: 1 $ = ${fmtN(Math.round(o.rate))} Toman` : "");
  };
  const shop = data.pricing && data.pricing.fx ? data.pricing : null;
  paintFx();
  if (!o.rate) setTimeout(async () => { // the server fetches it in the background on first use
    fxCache = null; fx = await usdToman();
    o.rate = fx.rate || 0; paintFx();
    if (!o.rate) fxNote.textContent = "Toman rate not available (set one in Settings > Pricing)";
    else rows.forEach(r => r.paint());
  }, 4000);
  panel.replaceChildren(
    h("div", { class: "row model-tools" }, filter, sortSel, useSel, curSel,
      h("label", { class: "inline small" }, onlyActive, " Only active"), h("label", { class: "inline small" }, onlyWorking, " Only working"),
      testVisible, activateWorking, h("button", { onclick: () => toggleModelCards(p, panel, true) }, "Refresh"), count),
    h("div", { class: "row small mt-legend" }, fxNote, h("span", { class: "muted" }, "Price: ", h("b", { class: "src src-provider" }, "P"), " provider's own" + (data.pricing_url ? " (price list)" : "") + " · ", h("b", { class: "src src-manual" }, "M"), " yours · ", h("b", { class: "src src-table" }, "T"), " pricing table · ", h("b", { class: "src src-unknown" }, "?"), " unknown (✎ to set)")),
    data.error ? h("div", { class: "err-text small", text: "Couldn't load the model list: " + data.error }) : "",
    data.pricing_error ? h("div", { class: "err-text small", text: `Couldn't read the price list (${data.pricing_url || ""}): ` + data.pricing_error }) : "",
    models.length ? h("div", { class: "model-table-wrap" }, table) : h("div", { class: "muted small", text: "No models. Check the API key, then Refresh." }));
  apply();
}
function modelRow(p, m, o) {
  const act = h("input", { type: "checkbox", title: "Offer this model in the chat's model dropdown" });
  const def = h("input", { type: "radio", name: "mt-default", title: "Default model for new chats" });
  const status = h("span", { class: "small" });
  const testBtn = h("button", { class: "mini" }, "Test");
  const cell = (k, cls) => h("td", { class: cls || "", "data-k": k });
  const c = Object.fromEntries(MT_COLS.map(col => [col.k, cell(col.k, col.c)]));
  const tr = h("tr", {}, ...MT_COLS.map(col => c[col.k]));
  c.active.append(act); c.default.append(def);
  const idBox = h("div", { class: "mt-idbox" });
  c.model.append(h("div", { class: "mt-model" }, testBtn, status, idBox));
  const editable = () => m.price_from !== "provider" && m.price_from !== "url";
  const tm = (shopV, usdV) => shopV != null ? shopV : usdV == null || !o.rate ? null : usdV * o.rate;
  const money = (usdV, tmV) => { // $ on top, Toman below (or just one, by the currency picker)
    const u = fmtUsd(usdV), t = tmV == null ? "—" : fmtN(Math.round(tmV));
    if (o.cur === "usd") return [u];
    if (o.cur === "toman") return [t];
    return [u, h("div", { class: "mt-tm", text: t })];
  };
  tr.paint = () => {
    tr.classList.toggle("ok", m.status === "ok"); tr.classList.toggle("fail", m.status === "fail"); tr.classList.toggle("active", !!m.enabled);
    act.checked = !!m.enabled; def.checked = o.isDefault(m);
    idBox.replaceChildren(h("div", { class: "mt-id", title: m.model, text: m.model }), m.name ? h("div", { class: "muted small mt-name", title: m.name, text: m.name }) : "");
    c.tags.replaceChildren(...(m.tags || []).map(t => h("span", { class: "tag tag-" + t, text: t })));
    const [sl, st] = MT_SRC[m.price_from] || MT_SRC.unknown;
    const [inU, ...inT] = money(m.input, tm(m.toman_in, m.input));
    c.input.replaceChildren(h("div", {}, inU, " ", h("b", { class: "src src-" + (m.price_from || "unknown"), title: st, text: sl }),
      editable() ? h("button", { class: "icon mini-edit", title: "Set this model's price", onclick: editPrice }, "✎") : ""), ...inT);
    c.output.replaceChildren(...money(m.output, tm(m.toman_out, m.output)));
    c.cached.replaceChildren(...money(m.cached, m.cached == null ? null : tm(null, m.cached)));
    c.peak.replaceChildren();
    if (m.peak_in != null) {
      const pu = `${fmtUsd(m.peak_in)} / ${fmtUsd(m.peak_out)}`;
      const pt = m.peak_toman_in != null ? `${fmtN(Math.round(m.peak_toman_in))} / ${fmtN(Math.round(m.peak_toman_out))}` : o.rate ? `${fmtN(Math.round(m.peak_in * o.rate))} / ${fmtN(Math.round(m.peak_out * o.rate))}` : "—";
      c.peak.title = "Busy-hour maximum price (cost accounting uses the normal price)";
      c.peak.append(...(o.cur === "usd" ? [pu] : o.cur === "toman" ? [pt] : [pu, h("div", { class: "mt-tm", text: pt })]));
    }
    c.context.textContent = fmtCtx(m.context);
    c.tools.textContent = m.tools == null ? "?" : m.tools ? "yes" : "no";
    c.tools.className = m.tools == null ? "muted" : m.tools ? "ok-text" : "";
    status.className = "small " + (m.status === "ok" ? "ok-text" : m.status === "fail" ? "err-text" : "muted");
    status.textContent = m.status === "ok" ? `✓ ${(m.latency_ms / 1000).toFixed(1)}s` : m.status === "fail" ? "✗ fail" : (m.listed === false ? "unlisted" : "–");
    status.title = m.error || (m.status ? "" : m.listed === false ? "The provider no longer lists this model" : "Not tested yet");
  };
  function editPrice() {
    if (tr.nextSibling && tr.nextSibling.classList && tr.nextSibling.classList.contains("mt-edit")) { tr.nextSibling.remove(); return; }
    const inp = (v, step) => h("input", { type: "number", min: "0", step, value: v == null ? "" : v, dir: "ltr" });
    const fi = inp(m.input, "0.01"), fo = inp(m.output, "0.01"), fc = inp(m.cached, "0.01"), fx = inp(m.context || "", "1000");
    const msg = h("span", { class: "small muted" });
    const er = h("tr", { class: "mt-edit" }, h("td", { colspan: MT_COLS.length },
      h("div", { class: "row small" }, h("b", { text: m.model }), " — USD per 1M tokens:",
        h("label", { class: "inline" }, "Input ", fi), h("label", { class: "inline" }, "Output ", fo), h("label", { class: "inline" }, "Cached ", fc), h("label", { class: "inline" }, "Context ", fx),
        h("button", { class: "primary mini", onclick: async () => {
          if (fi.value === "" || fo.value === "") { msg.textContent = "Input and output are needed."; return; }
          const pr = { input: +fi.value, output: +fo.value, context: +fx.value || 0 };
          if (fc.value !== "") pr.cached = +fc.value;
          try {
            S.settings = await api("PUT", "/api/settings", { ...S.settings, pricing: { ...(S.settings.pricing || {}), [m.model]: pr } });
            Object.assign(m, { input: pr.input, output: pr.output, cached: fc.value === "" ? null : pr.cached, context: pr.context || m.context, price_from: "manual" });
            er.remove(); tr.paint(); renderPricing();
          } catch (err) { msg.textContent = "✗ " + err.message; }
        } }, "Save"),
        h("button", { class: "mini", onclick: () => er.remove() }, "Cancel"), msg,
        h("span", { class: "muted" }, "Saved as an exact entry in Settings > Pricing, so cost accounting uses it too."))));
    tr.after(er);
  }
  tr.runTest = async () => {
    testBtn.disabled = true; tr.classList.add("testing");
    status.className = "small muted"; status.textContent = "Testing…";
    try { const r = await api("POST", `/api/providers/${p.id}/model-test`, { model: m.model }); const { listed, ...rest } = r.model; Object.assign(m, rest); }
    catch (err) { m.status = "fail"; m.error = err.message; }
    if (m.status === "ok") S.okModels.add(m.model); else S.okModels.delete(m.model);
    testBtn.disabled = false; tr.classList.remove("testing"); tr.paint(); o.onChange();
  };
  testBtn.addEventListener("click", tr.runTest);
  tr.setActive = async (on) => {
    try { await api("PUT", `/api/providers/${p.id}/model-enabled`, { model: m.model, enabled: on }); m.enabled = on; }
    catch (err) { alert(err.message); }
    tr.paint(); o.onChange();
  };
  act.addEventListener("change", () => tr.setActive(act.checked));
  def.addEventListener("change", async () => {
    try {
      S.settings = await api("PUT", "/api/settings", { ...S.settings, default_provider_id: p.id, default_model: m.model });
      const f = $("#generalForm"); f.default_provider_id.value = String(p.id); loadDefaultModels(m.model);
    } catch (err) { alert(err.message); }
    o.onDefault();
  });
  tr.paint();
  return tr;
}
function editProvider(p) {
  const f = $("#providerForm");
  f.id.value = p ? p.id : ""; f.name.value = p ? p.name : ""; f.kind.value = p ? p.kind : "anthropic";
  f.base_url.value = p ? p.base_url : ""; f.api_key.value = ""; f.pricing_url.value = p ? p.pricing_url || "" : "";
  autoPricingURL();
  fillModelSelect(f.default_model, [], p ? p.default_model : "", "— press Load models —");
  if (p) providerModelList(p.id).then(ms => { if (f.id.value === String(p.id)) fillModelSelect(f.default_model, ms, f.default_model.value === OTHER ? "" : f.default_model.value); });
  f.api_key.placeholder = p && p.has_key ? "•••• saved (leave empty to keep)" : "";
  $("#providerFormTitle").textContent = p ? "Edit provider" : "Add provider";
  $("#providerMsg").textContent = "";
  updateBasePlaceholder();
  f.scrollIntoView({ behavior: "smooth" });
}
function updateBasePlaceholder() {
  const f = $("#providerForm");
  f.base_url.placeholder = { anthropic: "https://api.anthropic.com (default)", openai: "https://api.openai.com/v1 (default)", gemini: "https://generativelanguage.googleapis.com/v1beta/openai (default)", openai_compat: "https://openrouter.ai/api/v1", pc_node: "device:<id>" }[f.kind.value];
  const pcNode = f.kind.value === "pc_node";
  show($("#providerBaseLabel"), !pcNode); show($("#providerKeyLabel"), !pcNode);
  show($("#providerNodeLabel"), pcNode); show($("#providerNodeHint"), pcNode);
  if (pcNode) fillNodePick();
}
// PC node providers: pick one of the paired sark desktop PCs.
async function fillNodePick() {
  const f = $("#providerForm"), sel = $("#providerNodePick");
  let devs = [];
  try { devs = (await api("GET", "/api/devices")).devices.filter(d => d.kind === "node"); } catch (e) { /* shown below */ }
  sel.replaceChildren(...(devs.length ? devs.map(d => h("option", { value: "device:" + d.id, text: d.name + (d.online ? " (online)" : " (offline)") }))
    : [h("option", { value: "", text: "— no PC paired: Settings → Browser & PCs → Pair a PC —" })]));
  if (f.base_url.value.startsWith("device:")) sel.value = f.base_url.value;
  if (sel.selectedIndex < 0 && sel.options.length) sel.selectedIndex = 0;
  f.base_url.value = sel.value;
  if (!f.name.value && devs.length) f.name.value = "LM Studio on " + (devs.find(d => "device:" + d.id === sel.value) || devs[0]).name;
}
$("#providerNodePick").addEventListener("change", e => { $("#providerForm").base_url.value = e.target.value; });
// Desktop: find LM Studio's local server and fill the form with it.
$("#btnDetectLMS").addEventListener("click", async () => {
  const f = $("#providerForm"), msg = $("#providerMsg");
  msg.textContent = "Looking for LM Studio on http://localhost:1234 …";
  try {
    const r = await api("POST", "/api/providers/preview-models", { kind: "openai_compat", base_url: "http://localhost:1234/v1", api_key: "" });
    if (!r.ok) { msg.textContent = "✗ LM Studio not found: open LM Studio → Developer → Start server (port 1234). " + r.error; return; }
    f.id.value = ""; f.kind.value = "openai_compat"; f.base_url.value = "http://localhost:1234/v1"; f.api_key.value = "";
    if (!f.name.value) f.name.value = "LM Studio";
    updateBasePlaceholder();
    fillModelSelect(f.default_model, r.models, r.models[0] || "");
    msg.textContent = `✓ LM Studio: ${r.models.length} models (${r.models.slice(0, 5).join(", ")}${r.models.length > 5 ? "…" : ""}). Pick one and Save. Set Context Length ≥ 32k in LM Studio.`;
  } catch (err) { msg.textContent = "✗ " + err.message; }
});
$("#providerForm").default_model.addEventListener("change", e => pickedModel(e.target));
$("#providerFetchModels").addEventListener("click", async () => {
  const f = $("#providerForm"), msg = $("#providerMsg");
  const cur = f.default_model.value === OTHER ? "" : f.default_model.value;
  msg.textContent = "Loading models…";
  try {
    const r = await api("POST", "/api/providers/preview-models", { id: +f.id.value || 0, kind: f.kind.value, base_url: f.base_url.value, api_key: f.api_key.value });
    if (!r.ok) { msg.textContent = "✗ " + r.error; return; }
    fillModelSelect(f.default_model, r.models, cur);
    msg.textContent = `✓ ${r.models.length} models`;
  } catch (err) { msg.textContent = "✗ " + err.message; }
});
$("#providerForm").kind.addEventListener("change", updateBasePlaceholder);
// AiPrime publishes its prices at {origin}/public/models: prefill the field.
function autoPricingURL() {
  const f = $("#providerForm");
  let host = "";
  try { host = new URL(f.base_url.value.trim()).host.toLowerCase(); } catch (e) { /* not a URL yet */ }
  const auto = /(^|\.)aiprime\.shop$/.test(host.replace(/:\d+$/, "")) ? `https://${host}/public/models` : "";
  if (auto && (!f.pricing_url.value || f.pricing_url.dataset.auto === "1")) { f.pricing_url.value = auto; f.pricing_url.dataset.auto = "1"; }
  else if (!auto && f.pricing_url.dataset.auto === "1") { f.pricing_url.value = ""; f.pricing_url.dataset.auto = ""; }
}
$("#providerForm").base_url.addEventListener("input", autoPricingURL);
$("#providerForm").pricing_url.addEventListener("input", e => { e.target.dataset.auto = ""; });
$("#providerReset").addEventListener("click", () => editProvider(null));
$("#providerForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target;
  const body = { name: f.name.value, kind: f.kind.value, base_url: f.base_url.value, api_key: f.api_key.value, default_model: f.default_model.value === OTHER ? "" : f.default_model.value, pricing_url: f.pricing_url.value };
  try {
    await api(f.id.value ? "PUT" : "POST", "/api/providers" + (f.id.value ? "/" + f.id.value : ""), body);
    $("#providerMsg").textContent = "Saved."; editProvider(null); await loadAll(); renderProviders();
  } catch (err) { $("#providerMsg").textContent = err.message; }
});

// servers
function renderServers() {
  const list = $("#serverList");
  list.replaceChildren();
  if (!S.servers.length) list.append(h("p", { class: "muted", text: "No servers. Add personal/remote servers the agent can reach over SSH." }));
  for (const s of S.servers) {
    const res = h("div", { class: "result" });
    list.append(h("div", { class: "list-item" },
      h("div", { class: "meta" }, h("strong", { text: s.name }), " ", h("span", { class: "muted small", text: `${s.username}@${s.host}:${s.port} · ${s.auth_type} · ${s.host_key ? "host key pinned" : "host key not yet seen"}` })),
      h("label", { class: "inline full-access" + (s.full_access ? " on" : ""), title: "Run any command and write any file on this server without asking" },
        h("input", { type: "checkbox", checked: !!s.full_access, onchange: async ev => {
          const on = ev.target.checked;
          try {
            await api("PUT", "/api/servers/" + s.id, { name: s.name, host: s.host, port: s.port, username: s.username, auth_type: s.auth_type, full_access: on });
            await loadAll(); renderServers();
          } catch (err) { ev.target.checked = !on; alert(err.message); }
        } }), "Full shell access"),
      h("button", { onclick: async () => {
        res.textContent = "Connecting…"; res.className = "result";
        try { const r = await api("POST", `/api/servers/${s.id}/test`); res.className = "result " + (r.ok ? "ok-text" : "err-text"); res.textContent = r.ok ? "✓ " + r.output : "✗ " + (r.error || r.output); await loadAll(); }
        catch (err) { res.className = "result err-text"; res.textContent = "✗ " + err.message; }
      } }, "Test connection"),
      h("button", { onclick: () => editServer(s) }, "Edit"),
      h("button", { class: "danger", onclick: async () => { if (confirm("Delete server " + s.name + "?")) { await api("DELETE", "/api/servers/" + s.id); await loadAll(); renderServers(); } } }, "Delete"),
      res));
  }
}
function syncAuth() {
  const t = $("#serverForm").auth_type.value;
  $$("[data-auth]", $("#serverForm")).forEach(el => show(el, el.dataset.auth === t));
}
$("#serverForm").auth_type.addEventListener("change", syncAuth);
function editServer(s) {
  const f = $("#serverForm");
  f.id.value = s ? s.id : ""; f.name.value = s ? s.name : ""; f.host.value = s ? s.host : "";
  f.port.value = s ? s.port : 22; f.username.value = s ? s.username : "root"; f.auth_type.value = s ? s.auth_type : "password";
  f.password.value = ""; f.private_key.value = ""; f.passphrase.value = ""; f.reset_host_key.checked = false; f.full_access.checked = !!(s && s.full_access);
  f.password.placeholder = s ? "leave empty to keep" : ""; f.private_key.placeholder = s ? "leave empty to keep" : "";
  $("#serverFormTitle").textContent = s ? "Edit server" : "Add server";
  $("#serverMsg").textContent = "";
  syncAuth();
}
$("#serverReset").addEventListener("click", () => editServer(null));
$("#serverForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target;
  const body = { name: f.name.value, host: f.host.value, port: +f.port.value, username: f.username.value, auth_type: f.auth_type.value,
    password: f.password.value, private_key: f.private_key.value, passphrase: f.passphrase.value, reset_host_key: f.reset_host_key.checked, full_access: f.full_access.checked };
  try {
    await api(f.id.value ? "PUT" : "POST", "/api/servers" + (f.id.value ? "/" + f.id.value : ""), body);
    $("#serverMsg").textContent = "Saved."; editServer(null); await loadAll(); renderServers();
  } catch (err) { $("#serverMsg").textContent = err.message; }
});

// pricing
function pricingRow(k = "", v = { input: 0, output: 0, context: 128000 }) {
  const tr = h("tr", {},
    h("td", {}, h("input", { value: k, dir: "ltr", "data-f": "k" })),
    h("td", {}, h("input", { type: "number", step: "0.01", value: v.input, "data-f": "input" })),
    h("td", {}, h("input", { type: "number", step: "0.01", value: v.output, "data-f": "output" })),
    h("td", {}, h("input", { type: "number", step: "0.01", value: v.cached || "", placeholder: "—", "data-f": "cached" })),
    h("td", {}, h("input", { type: "number", step: "1000", value: v.context, "data-f": "context" })),
    h("td", {}, h("button", { class: "icon", onclick: () => tr.remove() }, "✕")));
  return tr;
}
function renderPricing() {
  const body = $("#pricingBody");
  body.replaceChildren(...Object.keys(S.settings.pricing || {}).sort().map(k => pricingRow(k, S.settings.pricing[k])));
  $("#fxRate").value = S.settings.usd_toman_rate || "";
  renderFxInfo(false);
}
async function renderFxInfo(refresh) {
  const el = $("#fxInfo");
  el.textContent = refresh ? "Fetching…" : "";
  const r = await usdToman(refresh);
  const a = r.auto || {};
  el.textContent = (a.toman ? `Automatic: 1 $ = ${fmtN(Math.round(a.toman))} Toman (${a.source}, ${new Date(a.at * 1000).toLocaleString()})` : "Automatic rate not fetched yet")
    + (a.error ? ` · last try failed: ${a.error}` : "") + (r.from === "manual" ? " · the manual rate is in use" : "");
}
$("#fxRefresh").addEventListener("click", () => renderFxInfo(true));
$("#fxSave").addEventListener("click", async () => {
  const v = $("#fxRate").value.trim();
  try { S.settings = await api("PUT", "/api/settings", { ...S.settings, usd_toman_rate: v === "" ? 0 : Math.max(0, +v) }); fxCache = null; $("#pricingMsg").textContent = "Saved."; renderFxInfo(false); }
  catch (err) { $("#pricingMsg").textContent = err.message; }
});
$("#pricingAdd").addEventListener("click", () => $("#pricingBody").append(pricingRow()));
$("#pricingSave").addEventListener("click", async () => {
  const pricing = {};
  for (const tr of $$("#pricingBody tr")) {
    const g = f => $(`[data-f=${f}]`, tr).value;
    if (g("k").trim()) pricing[g("k").trim()] = { input: +g("input"), output: +g("output"), context: +g("context"), ...(g("cached") !== "" ? { cached: +g("cached") } : {}) };
  }
  try { S.settings = await api("PUT", "/api/settings", { ...S.settings, pricing }); $("#pricingMsg").textContent = "Saved."; }
  catch (err) { $("#pricingMsg").textContent = err.message; }
});

// ---------- boot ----------
async function boot() {
  try { S.me = await api("GET", "/api/me"); } catch { return showLogin(); }
  show($("#login"), false); show($("#app"), true);
  $("#versionLine").textContent = `${S.me.name} ${S.me.version} · ${S.me.user}`;
  if (S.me.sandbox_warning && !$("#sandboxBanner")) document.body.prepend(h("div", { id: "sandboxBanner", role: "alert", dir: "ltr",
    style: "background:#b42318;color:#fff;padding:6px 12px;font-size:13px;text-align:center", text: "⚠ " + S.me.sandbox_warning,
    title: "Tap to show it all", onclick: e => e.currentTarget.classList.toggle("open") }));
  if (localStorage.getItem("trace") === "1" && innerWidth > 900) show($("#trace"), true);
  show($("#tabBtnNode"), !!S.me.desktop); show($("#btnDetectLMS"), !!S.me.desktop);
  await loadAll();
  editProvider(null); editServer(null);
  if (S.chats.length) openChat(S.chats[0].id); else setView("empty");
}
(async () => {
  try {
    const info = await (await fetch("/api/info")).json();
    S.name = S.csrf = info.name;
    document.title = info.name;
    $$("[data-appname]").forEach(el => el.textContent = info.name);
    $("#projectForm").workdir.placeholder = `/var/lib/${info.name}/workspace/myproject`;
  } catch { /* offline */ }
  boot();
})();

// Composer grows with its text (up to 40% of the screen).
(() => {
  const ta = $("#input");
  // phones: at most a third of the visible area (the keyboard takes the rest)
  const maxH = () => PHONE.matches ? Math.max(88, (window.visualViewport ? visualViewport.height : innerHeight) * 0.33) : innerHeight * 0.4;
  const fit = () => { ta.style.height = "auto"; ta.style.height = Math.min(ta.scrollHeight + 2, maxH()) + "px"; };
  ta.addEventListener("input", fit);
  new MutationObserver(fit).observe(ta, { attributes: true, attributeFilter: ["value"] });
  $("#composer").addEventListener("submit", () => setTimeout(fit, 0));
})();

// ---------- GitHub ----------
async function renderGitHub(check = true) {
  const el = $("#ghStatus");
  try {
    const r = await api("GET", "/api/github" + (check ? "?check=1" : ""));
    if (!r.connected) el.textContent = "Not connected.";
    else if (r.error) el.textContent = "Token saved, but GitHub says: " + r.error;
    else el.textContent = "Connected" + (r.login ? " as " + r.login : "") + ".";
  } catch (e) { el.textContent = e.message; }
}
$("#ghForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target, msg = $("#ghMsg");
  if (!f.token.value.trim()) { msg.textContent = "Paste a token first."; return; }
  msg.textContent = "Checking…";
  try {
    const r = await api("PUT", "/api/github", { token: f.token.value });
    f.token.value = ""; msg.textContent = "Saved. Connected as " + r.login + "."; renderGitHub(false).then(() => $("#ghStatus").textContent = "Connected as " + r.login + ".");
  } catch (err) { msg.textContent = err.message; }
});
$("#btnGhRemove").addEventListener("click", async () => {
  if (!confirm("Remove the GitHub token? Projects stay, but the agent can no longer push.")) return;
  await api("PUT", "/api/github", { token: "" });
  $("#ghMsg").textContent = "Removed."; renderGitHub(false);
});

// ---------- exit proxy (browse through another server) ----------
function epFill(v) {
  const f = $("#epForm");
  f.host.value = v.host || ""; f.port.value = v.port || 8443; f.user.value = v.user || "sark";
  f.password.value = v.password || ""; f.allow_ip.value = v.allow_ip || ""; f.mode.value = v.mode || "off";
  f.domains.value = (v.domains || []).join("\n");
}
async function renderExitProxy() {
  try { epFill(await api("GET", "/api/exit-proxy")); } catch (e) { $("#epMsg").textContent = e.message; }
}
function epBody(extra = {}) {
  const f = $("#epForm");
  return { host: f.host.value.trim(), port: parseInt(f.port.value, 10) || 8443, user: f.user.value.trim(), mode: f.mode.value,
    allow_ip: f.allow_ip.value.trim(), password: f.password.value.trim(),
    domains: f.domains.value.split(/[\s,]+/).map(x => x.trim()).filter(Boolean), ...extra };
}
async function epSave(extra) {
  const v = await api("PUT", "/api/exit-proxy", epBody(extra));
  epFill(v);
  return v;
}
$("#epForm").addEventListener("submit", async e => {
  e.preventDefault();
  const msg = $("#epMsg");
  msg.textContent = "Saving…";
  try { await epSave(); msg.textContent = "Saved."; } catch (err) { msg.textContent = "✗ " + err.message; }
});
$("#btnEpShow").addEventListener("click", e => {
  const inp = $("#epForm").password, show = inp.type === "password";
  inp.type = show ? "text" : "password"; e.target.textContent = show ? "Hide" : "Show";
});
$("#btnEpNewPass").addEventListener("click", async () => {
  if (!confirm("Make a new password? The proxy on the other server must then be set up again with the new command.")) return;
  try { await epSave({ password: "", new_password: true }); $("#epMsg").textContent = "New password saved. Generate the setup command again."; } catch (err) { $("#epMsg").textContent = "✗ " + err.message; }
});
$("#btnEpResetDomains").addEventListener("click", async () => {
  try { await epSave({ reset_domains: true }); $("#epMsg").textContent = "List reset to the defaults."; } catch (err) { $("#epMsg").textContent = "✗ " + err.message; }
});
$("#btnEpSetup").addEventListener("click", async () => {
  const msg = $("#epMsg");
  msg.textContent = "Preparing…";
  try {
    await epSave();
    const r = await api("POST", "/api/exit-proxy/setup", {});
    $("#epPrimary").textContent = r.primary;
    $("#epFallback").textContent = r.fallback;
    $("#epUninstall").textContent = r.uninstall;
    const notes = [...(r.notes || [])];
    if (r.allow_ip) notes.unshift("Only " + r.allow_ip + " (this sark server) will be allowed to use the proxy.");
    if (r.bin_arch) notes.push("The panel serves the " + r.bin_arch + " binary; other architectures are downloaded from GitHub.");
    $("#epSetupNotes").textContent = notes.join(" ");
    show($("#epSetup"), true);
    msg.textContent = "Setup command ready (valid until " + new Date(r.expires_at * 1000).toLocaleTimeString() + ").";
  } catch (err) { msg.textContent = "✗ " + err.message; }
});
$$("#epSetup [data-copy]").forEach(b => b.addEventListener("click", async () => {
  const t = $("#" + b.dataset.copy).textContent;
  try { await navigator.clipboard.writeText(t); b.textContent = "Copied"; setTimeout(() => b.textContent = "Copy", 1500); }
  catch { const r = document.createRange(); r.selectNodeContents($("#" + b.dataset.copy)); getSelection().removeAllRanges(); getSelection().addRange(r); }
}));
$("#btnEpTest").addEventListener("click", async () => {
  const out = $("#epTest");
  out.textContent = "Testing through the proxy…";
  try {
    await epSave();
    const r = await api("POST", "/api/exit-proxy/test", {});
    if (!r.ok) { out.textContent = "✗ " + r.error; return; }
    out.textContent = "✓ Websites see the IP " + r.ip + (r.direct_ip ? " (this sark server is " + r.direct_ip + ")" : "") +
      (r.same ? " — that is the same IP, so the traffic is NOT going through the other server." : ".");
  } catch (err) { out.textContent = "✗ " + err.message; }
});

// ---------- memory ----------
async function renderMemories() {
  $("#memEnabled").checked = S.settings.memory_enabled !== false;
  const auto = S.settings.memory_auto || "ask";
  $("#memAuto").value = auto === "on" ? "auto" : auto;
  $("#memAuto").disabled = !$("#memEnabled").checked;
  const mp = $("#memProvider"), mm = S.settings.memory_model || {};
  mp.replaceChildren(h("option", { value: "0", text: "Same as the chat's model" }), ...S.providers.map(p => h("option", { value: p.id, text: p.name })));
  mp.value = String(mm.model ? mm.provider_id : 0);
  memModels(mm.model || "");
  const list = $("#memList"), pend = $("#memPending");
  let mems = [];
  try { mems = await api("GET", "/api/memories"); } catch (e) { list.textContent = e.message; return; }
  const src = m => {
    const bits = [];
    if (m.chat_id) bits.push(h("a", { href: "#", text: "chat #" + m.chat_id, title: "Open the chat this note came from", onclick: ev => { ev.preventDefault(); show($("#settings"), false); openChat(m.chat_id); } }));
    bits.push(document.createTextNode(" " + new Date(m.updated * 1000).toLocaleDateString()));
    return h("span", { class: "muted mem-src" }, ...bits);
  };
  const quote = m => m.source ? h("div", { class: "mem-quote muted small", dir: "auto", text: "“" + m.source + "”" }) : null;
  const pending = mems.filter(m => m.status === "pending"), active = mems.filter(m => m.status !== "pending");
  show(pend, pending.length > 0);
  pend.replaceChildren(...(pending.length ? [h("h4", { text: `Suggested notes (${pending.length}) — approve to keep` })] : []), ...pending.map(m =>
    h("div", { class: "mem pending" }, h("div", { class: "mem-text", dir: "auto" }, h("div", { text: m.text }), quote(m)), src(m),
      h("button", { class: "primary", text: "Keep", onclick: async () => { await api("POST", `/api/memories/${m.id}/approve`); renderMemories(); } }),
      h("button", { class: "danger", text: "Discard", onclick: async () => { await api("DELETE", "/api/memories/" + m.id); renderMemories(); } }))));
  if (!active.length) { list.replaceChildren(h("p", { class: "muted small", text: "Nothing saved yet." })); return; }
  list.replaceChildren(...active.map(m => {
    const inp = h("input", { value: m.text, dir: "auto" });
    const save = h("button", { class: "ghost hidden", text: "Save", onclick: async () => {
      try { await api("PUT", "/api/memories/" + m.id, { text: inp.value }); save.classList.add("hidden"); } catch (e) { alert(e.message); }
    } });
    inp.addEventListener("input", () => save.classList.remove("hidden"));
    inp.addEventListener("keydown", e => { if (e.key === "Enter") { e.preventDefault(); save.click(); } });
    return h("div", { class: "mem" }, h("div", { class: "mem-text" }, inp, quote(m)), src(m), save,
      h("button", { class: "danger", text: "Delete", onclick: async () => { await api("DELETE", "/api/memories/" + m.id); renderMemories(); } }));
  }));
}
async function memModels(current) {
  const pid = +$("#memProvider").value;
  const sel = $("#memModel");
  show(sel.parentElement, !!pid);
  if (!pid) return;
  fillModelSelect(sel, await providerModelList(pid), current, "— provider's default model —");
}
async function saveMemModel() {
  const pid = +$("#memProvider").value, sel = $("#memModel");
  const model = pid ? (sel.value === OTHER ? "" : sel.value) || (S.providers.find(p => p.id === pid) || {}).default_model || "" : "";
  try { S.settings = await api("PUT", "/api/settings", { ...S.settings, memory_model: { provider_id: model ? pid : 0, model } }); } catch (err) { alert(err.message); }
}
$("#memProvider").addEventListener("change", async () => { await memModels(""); saveMemModel(); });
$("#memModel").addEventListener("change", e => { pickedModel(e.target); saveMemModel(); });
$("#memEnabled").addEventListener("change", async e => {
  try { S.settings = await api("PUT", "/api/settings", { ...S.settings, memory_enabled: e.target.checked }); $("#memAuto").disabled = !e.target.checked; } catch (err) { alert(err.message); e.target.checked = !e.target.checked; }
});
$("#memAuto").addEventListener("change", async e => {
  try { S.settings = await api("PUT", "/api/settings", { ...S.settings, memory_auto: e.target.value }); } catch (err) { alert(err.message); }
});
$("#memAdd").addEventListener("submit", async e => {
  e.preventDefault();
  const t = e.target.text.value.trim();
  if (!t) return;
  try { await api("POST", "/api/memories", { text: t }); e.target.text.value = ""; renderMemories(); } catch (err) { alert(err.message); }
});
$("#btnMemClear").addEventListener("click", async () => {
  if (!confirm("Forget everything sark remembers about you?")) return;
  await api("DELETE", "/api/memories"); renderMemories();
});

// ---------- browser ----------
let browserPoll = null;
function browserText(b) {
  const st = b.status || {};
  if (st.state === "installing" || st.state === "removing") return "⏳ " + (st.message || "Working…");
  if (st.state === "error") return "✗ " + st.message;
  if (b.path) return (b.enabled ? "✓ Ready: " : "Installed (turned off): ") + (st.version || b.path);
  if (b.enabled) return b.unit_ready ? "Not installed yet." : "Not installed. " + "Open the menu once over SSH (sudo sark) so the panel can install it, or install it from the menu.";
  return "";
}
async function renderBrowser() {
  clearTimeout(browserPoll);
  let b;
  try { b = await api("GET", "/api/browser"); } catch (e) { $("#browserMsg").textContent = e.message; return; }
  $("#browserEnabled").checked = !!b.enabled;
  $("#browserMsg").textContent = browserText(b);
  show($("#btnBrowserRemove"), !!b.path && !b.enabled);
  const busy = b.status && (b.status.state === "installing" || b.status.state === "removing");
  if (busy && !$("#settings").classList.contains("hidden")) browserPoll = setTimeout(renderBrowser, 2500);
}
$("#browserEnabled").addEventListener("change", async e => {
  const on = e.target.checked;
  try {
    S.settings = await api("PUT", "/api/settings", { ...S.settings, browser_enabled: on });
    const b = await api("GET", "/api/browser");
    if (on && !b.path && !(b.status && b.status.state === "installing")) await api("POST", "/api/browser", { action: "install" });
  } catch (err) { $("#browserMsg").textContent = "✗ " + err.message; }
  renderBrowser();
});
$("#btnBrowserRemove").addEventListener("click", async () => {
  if (!confirm("Remove Chromium from this server?")) return;
  try { await api("POST", "/api/browser", { action: "remove" }); } catch (err) { $("#browserMsg").textContent = "✗ " + err.message; }
  renderBrowser();
});

// ---------- project files ----------
const FE = { pid: 0, path: "", mtime: 0, orig: "", expanded: new Set([""]) };
const CODE_EXT = /\.(go|js|ts|tsx|jsx|py|rs|java|c|h|cpp|rb|php|sh|css|html|vue|svelte|kt|swift|cs)$/i;
const CONF_EXT = /\.(json|ya?ml|toml|ini|conf|xml|lock)$/i;
const fileIcon = n => CODE_EXT.test(n) ? "📄" : /\.(md|txt|rst)$/i.test(n) ? "📝" : CONF_EXT.test(n) ? "⚙" : /\.(png|jpe?g|gif|svg|webp|ico)$/i.test(n) ? "🖼" : "📄";
function feDirty() { return !!FE.path && $("#feText").value !== FE.orig; }
async function filesOpen(pid) {
  if (FE.pid !== pid) {
    if (feDirty() && !confirm("Discard unsaved changes in " + FE.path + "?")) return;
    Object.assign(FE, { pid, path: "", mtime: 0, orig: "", expanded: new Set([""]) });
    feShow(null);
  }
  await treeRender();
}
async function treeRender() {
  const tree = $("#fTree");
  let rootData;
  try { rootData = await api("GET", `/api/projects/${FE.pid}/files?path=`); }
  catch (e) { tree.replaceChildren(h("p", { class: "muted small", style: "padding:10px", text: e.message })); $("#fRoot").textContent = ""; return; }
  $("#fRoot").textContent = rootData.root; $("#fRoot").title = rootData.root;
  feFoot(rootData.pending_edits);
  const build = async (rel, data, depth) => {
    const out = [];
    for (const e of data.entries) {
      const p = rel ? rel + "/" + e.name : e.name;
      const open = FE.expanded.has(p);
      const node = h("div", { class: "fnode" + (p === FE.path ? " active" : "") + (e.hidden ? " dim" : ""), style: `padding-left:${8 + depth * 14}px`, title: p },
        h("span", { class: "tw", text: e.dir ? (open ? "▾" : "▸") : "" }),
        h("span", { class: "ic", text: e.dir ? (open ? "📂" : "📁") : fileIcon(e.name) }),
        h("span", { class: "ellipsis", text: e.name }));
      node.addEventListener("click", () => {
        if (e.dir) { if (open) FE.expanded.delete(p); else FE.expanded.add(p); treeRender(); }
        else feOpen(p);
      });
      out.push(node);
      if (e.dir && open) {
        try { out.push(...await build(p, await api("GET", `/api/projects/${FE.pid}/files?path=${encodeURIComponent(p)}`), depth + 1)); } catch (_) {}
      }
    }
    return out;
  };
  const nodes = await build("", rootData, 0);
  tree.replaceChildren(...(nodes.length ? nodes : [h("p", { class: "muted small", style: "padding:10px", text: "Empty folder" })]));
}
function feFoot(n) {
  const f = $("#feFoot");
  f.classList.toggle("pending", n > 0);
  f.textContent = n > 0 ? `✎ ${n} saved edit${n > 1 ? "s" : ""} will be shown to the agent with your next message in this project.`
    : "Edits you save here are shown to the agent as a diff with your next message in this project.";
}
function feShow(file) {
  const t = $("#feText");
  if (!file) {
    t.value = ""; t.disabled = true; FE.path = ""; FE.orig = "";
    $("#fePath").textContent = "Open a file from the tree";
    $("#feSave").disabled = $("#feReload").disabled = true; feLines(); feMark(); return;
  }
  t.disabled = !!file.binary;
  t.value = file.binary ? "(binary file — not editable here)" : file.content;
  FE.orig = t.value; FE.mtime = file.mtime || 0; FE.path = file.path;
  $("#fePath").textContent = file.path;
  $("#feSave").disabled = !!file.binary; $("#feReload").disabled = false;
  $("#feMsg").textContent = "";
  t.scrollTop = 0; feLines(); feMark();
}
async function feOpen(path) {
  if (path !== FE.path && feDirty() && !confirm("Discard unsaved changes in " + FE.path + "?")) return;
  try { feShow(await api("GET", `/api/projects/${FE.pid}/file?path=${encodeURIComponent(path)}`)); }
  catch (e) { $("#feMsg").textContent = "✗ " + e.message; return; }
  $$("#fTree .fnode").forEach(n => n.classList.toggle("active", n.title === path));
}
function feLines() {
  const n = $("#feText").value.split("\n").length;
  const g = $("#feGutter");
  if (+g.dataset.n !== n) { g.textContent = Array.from({ length: n }, (_, i) => i + 1).join("\n"); g.dataset.n = n; }
  g.scrollTop = $("#feText").scrollTop;
}
function feMark() { show($("#feDirty"), feDirty()); }
async function feSave(force) {
  if (!FE.path) return;
  try {
    const r = await api("PUT", `/api/projects/${FE.pid}/file`, { path: FE.path, content: $("#feText").value, mtime: FE.mtime, force: !!force });
    FE.mtime = r.mtime; FE.orig = $("#feText").value; feMark(); feFoot(r.pending_edits);
    $("#feMsg").textContent = "Saved ✓";
  } catch (e) {
    if (/changed on disk|deleted on disk/.test(e.message) &&
        confirm(e.message + "\n\nOK = overwrite with my version, Cancel = keep the disk version (then use Reload).")) return feSave(true);
    $("#feMsg").textContent = "✗ " + e.message;
  }
}
$("#feText").addEventListener("input", () => { feLines(); feMark(); });
$("#feText").addEventListener("scroll", () => { $("#feGutter").scrollTop = $("#feText").scrollTop; });
$("#feText").addEventListener("keydown", e => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") { e.preventDefault(); feSave(); return; }
  if (e.key === "Tab" && !e.shiftKey) { e.preventDefault(); document.execCommand("insertText", false, "\t"); }
});
document.addEventListener("keydown", e => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s" && !$("#filesPane").classList.contains("hidden") && S.sel && S.sel.type === "project") { e.preventDefault(); feSave(); }
});
$("#feSave").addEventListener("click", () => feSave());
$("#feReload").addEventListener("click", () => { if (!feDirty() || confirm("Discard your unsaved changes?")) { FE.orig = $("#feText").value; feOpen(FE.path); } });
$("#fRefresh").addEventListener("click", () => treeRender());
const feBaseDir = () => FE.path.includes("/") ? FE.path.slice(0, FE.path.lastIndexOf("/")) : "";
$("#fNewFile").addEventListener("click", async () => {
  const p = prompt("New file path (relative to the project)", feBaseDir() ? feBaseDir() + "/" : "");
  if (!p || p.endsWith("/")) return;
  try {
    await api("PUT", `/api/projects/${FE.pid}/file`, { path: p, content: "", mtime: 0 });
    p.split("/").slice(0, -1).reduce((a, x) => { const q = a ? a + "/" + x : x; FE.expanded.add(q); return q; }, "");
    await treeRender(); feOpen(p);
  } catch (e) { alert(e.message); }
});
$("#fNewDir").addEventListener("click", async () => {
  const p = prompt("New folder path", feBaseDir() ? feBaseDir() + "/" : "");
  if (!p) return;
  try { await api("PUT", `/api/projects/${FE.pid}/file`, { path: p, dir: true }); FE.expanded.add(p.replace(/\/$/, "")); treeRender(); } catch (e) { alert(e.message); }
});
window.addEventListener("beforeunload", e => { if (feDirty()) { e.preventDefault(); e.returnValue = ""; } });
$("#btnChatFiles").addEventListener("click", () => { if (S.chat && S.chat.project_id) { S.ptab = "files"; openProject(S.chat.project_id); } });

// ---------- steps in chat vs Behind the scenes ----------
function applyShowSteps() {
  const on = localStorage.getItem("sark.showSteps") === "1";
  $("#showSteps").checked = on;
  $("#messages").classList.toggle("hide-steps", !on);
  if (typeof msgFill === "function" && S.mp) msgFill();
}
$("#showSteps").addEventListener("change", e => { localStorage.setItem("sark.showSteps", e.target.checked ? "1" : "0"); applyShowSteps(); });
applyShowSteps();
const TOOL_LABELS = { shell: "Running a command", read_file: "Reading files", write_file: "Writing files", edit_file: "Editing files", list_dir: "Looking at files",
  web_fetch: "Reading a web page", web_search: "Searching the web", browser_act: "Testing in the browser", browser_open: "Opening a web page", memory_save: "Remembering", memory_delete: "Forgetting",
  github_sync: "Syncing with GitHub", github_publish: "Publishing to GitHub", grep: "Searching the code", glob: "Finding files",
  job_output: "Checking a background job", job_stop: "Stopping a background job", update_plan: "Updating the plan", browser_screenshot: "Taking a screenshot" };
function toolLabel(name) {
  if (!name) return "Working";
  if (name.startsWith("ssh_")) return "Working on the server";
  return TOOL_LABELS[name] || "Working";
}
// The "working" button in the chat header: what sark is doing right now and
// how many steps this run took. Click it to open Behind the scenes.
var workSteps = 0;
function workingLine(label) {
  const el = $("#workingBtn");
  if (label === false) { el.classList.add("hidden"); return; }
  if (el.classList.contains("hidden")) workSteps = 0;
  el.classList.remove("hidden");
  if (label) { $(".wl-text", el).textContent = label; workSteps++; }
  else if (!workSteps) $(".wl-text", el).textContent = "Thinking";
  $(".wl-count", el).textContent = workSteps ? "· " + workSteps + (workSteps === 1 ? " step" : " steps") : "";
}
$("#workingBtn").addEventListener("click", () => { if ($("#trace").classList.contains("hidden")) $("#chatView [data-toggle-trace]").click(); });

// ---------- backup models (Settings > General) ----------
function fallbackRow(ref) {
  const ps = h("select", { "aria-label": "Provider" }, ...S.providers.map(p => h("option", { value: p.id, text: p.name })));
  const ms = h("select", { class: "fb-model", dir: "ltr", "aria-label": "Model" });
  const row = h("div", { class: "fb-row" }, h("span", { class: "fb-n" }), ps, ms,
    h("span", { class: "fb-btns" },
      h("button", { type: "button", class: "icon", title: "Move up", text: "↑", onclick: () => { if (row.previousElementSibling) row.parentNode.insertBefore(row, row.previousElementSibling); numberFallbacks(); } }),
      h("button", { type: "button", class: "icon", title: "Move down", text: "↓", onclick: () => { if (row.nextElementSibling) row.parentNode.insertBefore(row.nextElementSibling, row); numberFallbacks(); } }),
      h("button", { type: "button", class: "icon", title: "Remove", text: "✕", onclick: () => { row.remove(); numberFallbacks(); } })));
  ps.value = String(ref.provider_id || (S.providers[0] && S.providers[0].id) || "");
  const load = async (cur) => { fillModelSelect(ms, [], cur, "Loading models…"); fillModelSelect(ms, await providerModelList(+ps.value), cur); };
  ps.addEventListener("change", () => load(""));
  ms.addEventListener("change", () => pickedModel(ms));
  load(ref.model || "");
  return row;
}
function numberFallbacks() {
  const rows = $$("#fallbackList .fb-row");
  rows.forEach((r, i) => { $(".fb-n", r).textContent = i + 1; });
  $("#btnAddFallback").disabled = rows.length >= 10 || !S.providers.length;
}
function renderFallbacks(list) {
  $("#fallbackList").replaceChildren(...list.slice(0, 10).map(fallbackRow));
  numberFallbacks();
}
function collectFallbacks() {
  return $$("#fallbackList .fb-row").map(r => {
    const [ps, ms] = r.querySelectorAll("select");
    return { provider_id: +ps.value, model: ms.value === OTHER ? "" : ms.value };
  }).filter(x => x.provider_id && x.model);
}
$("#btnAddFallback").addEventListener("click", () => { $("#fallbackList").append(fallbackRow({})); numberFallbacks(); });

// ---------- phones ----------
const TOUCH = matchMedia("(pointer: coarse)").matches && !matchMedia("(pointer: fine)").matches;
if (TOUCH) $("#input").placeholder = "Message…";
$("#btnChatMore").addEventListener("click", () => $("#chatView").classList.toggle("more-open"));

// ---------- Telegram ----------
async function renderTelegram() {
  let r;
  try { r = await api("GET", "/api/telegram"); } catch (e) { $("#tgStatus").textContent = e.message; return; }
  const st = $("#tgStatus");
  if (r.connected) st.textContent = "Connected to @" + r.username + (r.paired ? " · paired with your Telegram account." : " · waiting for pairing.");
  else if (r.error) st.textContent = "Token saved, but Telegram says: " + r.error;
  else st.textContent = "Not connected.";
  const pair = $("#tgPair");
  if (r.pair_code && !r.paired) {
    pair.replaceChildren(h("span", { text: "Send this code to " + (r.username ? "@" + r.username : "your bot") + ": " }), h("b", { class: "code", dir: "ltr", text: r.pair_code }), h("span", { class: "muted small", text: " (valid 10 minutes; a new one appears here) " }),
      r.username ? h("a", { href: `https://t.me/${r.username}?start=${r.pair_code}`, target: "_blank", rel: "noopener", text: "Open in Telegram" }) : null);
    show(pair, true);
  } else show(pair, false);
  $("#tgNotify").checked = r.notify;
  if (document.activeElement !== $("#tgProxyForm").proxy) $("#tgProxyForm").proxy.value = r.proxy || "";
  show($("#btnTgUnpair"), r.paired);
  if (S.tgWait) clearTimeout(S.tgWait);
  if (r.connected && !r.paired && !$("#settings").classList.contains("hidden")) S.tgWait = setTimeout(renderTelegram, 3000);
}
$("#tgForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target, msg = $("#tgMsg");
  if (!f.token.value.trim()) return;
  msg.textContent = "Checking…";
  try { await api("PUT", "/api/telegram", { token: f.token.value.trim() }); f.token.value = ""; msg.textContent = "Saved."; renderTelegram(); }
  catch (err) { msg.textContent = err.message; }
});
$("#btnTgRemove").addEventListener("click", async () => {
  if (!confirm("Disconnect the Telegram bot?")) return;
  await api("PUT", "/api/telegram", { token: "" }); $("#tgMsg").textContent = "Removed."; renderTelegram();
});
$("#tgNotify").addEventListener("change", async e => { await api("PUT", "/api/telegram", { notify: e.target.checked }); });
$("#btnTgUnpair").addEventListener("click", async () => {
  if (!confirm("Unpair the current Telegram account? You will get a new pairing code.")) return;
  await api("POST", "/api/telegram/unpair"); renderTelegram();
});
$("#tgProxyForm").addEventListener("submit", async e => {
  e.preventDefault();
  try { await api("PUT", "/api/telegram", { proxy: e.target.proxy.value.trim() }); $("#tgMsg").textContent = "Proxy saved."; setTimeout(renderTelegram, 1500); }
  catch (err) { $("#tgMsg").textContent = err.message; }
});

// ---------- persona bot ----------
async function renderPersona() {
  let r;
  try { r = await api("GET", "/api/persona"); } catch (e) { $("#pbStatus").textContent = e.message; return; }
  const st = r.status, c = r.config, f = $("#pbForm");
  $("#pbStatus").textContent = !st.has_token ? "No token yet." :
    !c.enabled ? "Token saved; the bot is off." :
    st.connected ? `Running as @${st.username} · today ${st.today_messages} messages, $${st.today_cost.toFixed(3)}` :
    (st.error ? "Not connected: " + st.error : "Connecting…");
  f.enabled.checked = c.enabled; f.web_search.checked = c.web_search; f.stickers.checked = c.stickers; f.effort.value = c.effort || ""; f.samples_public.checked = !!c.samples_public;
  for (const k of ["owner_name", "persona", "samples", "public_samples", "notice", "limit_text", "daily_messages", "daily_cost", "total_cost", "voice_model", "voice_off_text", "sticker_sets", "tts_model", "tts_voice"]) f[k].value = c[k] ?? "";
  f.voice_provider_id.replaceChildren(h("option", { value: "0", text: "— off (reply with the text below) —" }), ...S.providers.map(p => h("option", { value: p.id, text: `${p.name} (${p.kind})` })));
  f.voice_provider_id.value = String(c.voice_provider_id || 0);
  f.tts_provider_id.replaceChildren(h("option", { value: "0", text: "— off —" }), ...S.providers.map(p => h("option", { value: p.id, text: `${p.name} (${p.kind})` })));
  f.tts_provider_id.value = String(c.tts_provider_id || 0);
  for (const k of PB_NUMS) f[k].value = c[k] || "";
  f.suggest_model.value = c.suggest_model || ""; f.suggest_from_samples.checked = !!c.suggest_from_samples;
  f.suggest_provider_id.replaceChildren(h("option", { value: "0", text: "— the bot's provider —" }), ...S.providers.map(p => h("option", { value: p.id, text: `${p.name} (${p.kind})` })));
  f.suggest_provider_id.value = String(c.suggest_provider_id || 0);
  tokEst(f); pbSuggestions(); pbPreview();
  $("#pbStickerInfo").replaceChildren(
    `It learns stickers you send it from your own chat (marked “This is me”): ${r.stickers} so far. `,
    r.stickers ? h("a", { href: "#", onclick: async e => { e.preventDefault(); if (!confirm("Forget the learned stickers?")) return; await api("POST", "/api/persona/stickers/clear", {}); renderPersona(); } }, "Forget them") : "");
  f.provider_id.replaceChildren(h("option", { value: "0", text: "— default provider —" }), ...S.providers.map(p => h("option", { value: p.id, text: p.name })));
  f.provider_id.value = String(c.provider_id || 0);
  await pbModels(c.model);
  pbCount();
  renderPersonaUsers();
}
async function pbModels(current) {
  const f = $("#pbForm");
  const pid = +f.provider_id.value || S.settings.default_provider_id || (S.providers[0] && S.providers[0].id) || 0;
  fillModelSelect(f.model, [], current, "Loading models…");
  fillModelSelect(f.model, await providerModelList(pid), current, "— provider's default model —");
}
const PB_NUMS = ["public_max_chars", "private_max_chars", "own_max_chars", "history_msgs", "max_out_tokens", "suggest_max_chars", "suggest_every"];
function pbCount() {
  const f = $("#pbForm"), n = f.samples.value.length, cap = +f.private_max_chars.value || 12000;
  $("#pbSampleCount").textContent = n ? `(${n.toLocaleString()} characters${n > cap ? `; only the last ${cap.toLocaleString()} are sent (cap below)` : ""})` : "";
}
// pbConfig reads the persona form as the config the server takes.
function pbConfig() {
  const f = $("#pbForm");
  const c = { enabled: f.enabled.checked, web_search: f.web_search.checked, provider_id: +f.provider_id.value,
    model: f.model.value === OTHER ? "" : f.model.value, owner_name: f.owner_name.value.trim(), persona: f.persona.value,
    samples: f.samples.value, public_samples: f.public_samples.value, samples_public: f.samples_public.checked,
    notice: f.notice.value, limit_text: f.limit_text.value,
    daily_messages: +f.daily_messages.value, daily_cost: +f.daily_cost.value, total_cost: +f.total_cost.value,
    voice_provider_id: +f.voice_provider_id.value, voice_model: f.voice_model.value.trim(), voice_off_text: f.voice_off_text.value,
    stickers: f.stickers.checked, effort: f.effort.value, sticker_sets: f.sticker_sets.value.trim(),
    tts_provider_id: +f.tts_provider_id.value, tts_model: f.tts_model.value.trim(), tts_voice: f.tts_voice.value.trim(),
    suggest_provider_id: +f.suggest_provider_id.value, suggest_model: f.suggest_model.value.trim(), suggest_from_samples: f.suggest_from_samples.checked };
  for (const k of PB_NUMS) c[k] = Math.round(+f[k].value) || 0;
  return c;
}
let pbPrevTimer = 0;
async function pbPreview() {
  const box = $("#pbPreview");
  let sides;
  try { sides = await api("POST", "/api/persona/preview", { config: pbConfig() }); } catch (e) { box.textContent = e.message; return; }
  const f = $("#pbForm");
  const own = sides.find(x => x.who.startsWith("You"));
  if (own) $("#pbHistEst").textContent = `(now ≈ ${fmtN(own.history.tokens)} tokens for you)`;
  box.replaceChildren(...sides.map(sd => {
    const parts = [...sd.sections, sd.history].map(p => ({ ...p, label: p.label + (p.cap && p.full > p.cap ? ` — newest ${fmtN(p.cap)} of ${fmtN(p.full)} chars` : "") }));
    if (sd.tools_tokens) parts.push({ key: "tools", label: "Web tools (definitions)", tokens: sd.tools_tokens, text: "" });
    return h("details", { class: "ctx-part pb-side" },
      h("summary", {}, h("span", { class: "ctx-label", text: sd.who }), h("span", { class: "ctx-tok", dir: "ltr", text: `≈ ${fmtN(sd.total)} tokens in + up to ${fmtN(sd.max_out)} out` })),
      partsBar(parts), ...parts.map(p => partBlock(p)),
      h("details", { class: "ctx-part" }, h("summary", {}, h("span", { class: "ctx-label", text: "Full system prompt as sent" })), h("pre", { class: "ctx-text", dir: "auto", text: sd.sections.map(x => x.text).join("") })));
  }));
}
async function pbSuggestions(r) {
  const box = $("#pbSuggestions");
  try { r = r || await api("GET", "/api/persona/suggestions"); } catch (e) { box.textContent = e.message; return; }
  const run = r.last_run || {};
  $("#pbSuggestMsg").textContent = run.at ? `Last run: ${run.model}, sent ${fmtN(run.sent_chars)} chars (≈ ${fmtN(run.est_tokens)} tokens), used ${fmtN(run.tokens_in)} in / ${fmtN(run.tokens_out)} out, $${(run.cost || 0).toFixed(4)} · ${run.proposed} proposed, ${run.rejected} dropped` : "";
  const decide = async (id, keep) => {
    try { const nr = await api("POST", `/api/persona/suggestions/${id}`, { keep }); if (keep) { const c = await api("GET", "/api/persona"); $("#pbForm").public_samples.value = c.config.public_samples || ""; } pbSuggestions(nr); pbPreview(); }
    catch (e) { $("#pbSuggestMsg").textContent = e.message; }
  };
  box.replaceChildren(...(r.suggestions || []).map(sg => h("div", { class: "mem pb-sugg" },
    h("div", { style: "flex:1;min-width:0" }, h("div", { dir: "auto", text: sg.line }), h("div", { class: "muted small", dir: "auto", text: "from: " + sg.source })),
    h("button", { type: "button", text: "Keep", onclick: () => decide(sg.id, true) }),
    h("button", { type: "button", class: "ghost", text: "Discard", onclick: () => decide(sg.id, false) }))));
}
$("#btnPbSuggest").addEventListener("click", async () => {
  const m = $("#pbSuggestMsg"); m.textContent = "Asking the model…";
  try { await api("PUT", "/api/persona", { config: pbConfig() }); pbSuggestions(await api("POST", "/api/persona/suggest", {})); }
  catch (e) { m.textContent = "✗ " + e.message; }
});
$("#pbForm").addEventListener("input", e => { tokEst(e.currentTarget); pbCount(); clearTimeout(pbPrevTimer); pbPrevTimer = setTimeout(pbPreview, 400); });
$("#pbForm").addEventListener("change", () => { clearTimeout(pbPrevTimer); pbPrevTimer = setTimeout(pbPreview, 400); });
$("#pbForm").samples.addEventListener("input", pbCount);
$("#pbForm").provider_id.addEventListener("change", () => pbModels(""));
$("#pbForm").model.addEventListener("change", e => pickedModel(e.target));
$("#pbSampleFile").addEventListener("change", async e => {
  const ta = $("#pbForm").samples;
  for (const file of e.target.files) {
    let t = await file.text();
    if (/\.html?$/i.test(file.name)) { const d = new DOMParser().parseFromString(t, "text/html"); t = [...d.querySelectorAll(".message")].map(m => { const n = m.querySelector(".from_name"), x = m.querySelector(".text"); return x ? ((n ? n.textContent.trim() + ": " : "") + x.textContent.trim()) : ""; }).filter(Boolean).join("\n") || d.body.innerText; }
    else if (/\.json$/i.test(file.name)) { try { const j = JSON.parse(t); t = (j.messages || []).map(m => { const x = Array.isArray(m.text) ? m.text.map(p => typeof p === "string" ? p : p.text).join("") : m.text; return x ? (m.from || "") + ": " + x : ""; }).filter(Boolean).join("\n"); } catch {} }
    ta.value = (ta.value ? ta.value.trimEnd() + "\n\n" : "") + t.trim();
  }
  e.target.value = ""; pbCount();
});
$("#pbForm").addEventListener("submit", async e => {
  e.preventDefault();
  const config = pbConfig();
  try { await api("PUT", "/api/persona", { config }); $("#pbMsg").textContent = "Saved."; renderPersona(); }
  catch (err) { $("#pbMsg").textContent = err.message; }
});
$("#pbTokenForm").addEventListener("submit", async e => {
  e.preventDefault();
  try { await api("PUT", "/api/persona", { token: e.target.token.value.trim() }); e.target.token.value = ""; $("#pbMsg").textContent = "Token saved."; renderPersona(); }
  catch (err) { $("#pbMsg").textContent = err.message; }
});
$("#btnPbRemove").addEventListener("click", async () => {
  if (!confirm("Remove the persona bot token? Conversations stay saved.")) return;
  await api("PUT", "/api/persona", { token: "" }); renderPersona();
});
async function renderPersonaUsers() {
  const box = $("#pbUsers");
  let us = [];
  try { us = await api("GET", "/api/persona/users"); } catch (e) { box.textContent = e.message; return; }
  if (!us.length) { box.replaceChildren(h("p", { class: "muted small", text: "Nobody has talked to it yet." })); return; }
  const tin = us.reduce((a, u) => a + u.tokens_in, 0), tout = us.reduce((a, u) => a + u.tokens_out, 0), tc = us.reduce((a, u) => a + u.cost, 0);
  box.replaceChildren(
    h("p", { class: "muted small", text: `All time: ${fmtTok(tin + tout)} tokens (${fmtTok(tin)} in, ${fmtTok(tout)} out) · $${tc.toFixed(3)}` }),
    ...us.map(u => h("div", { class: "mem pb-user", onclick: () => openPersonaUser(u) },
    h("div", { style: "flex:1;min-width:0" },
      h("strong", { text: (u.name || "(no name)") + (u.is_owner ? " · me" : "") + (u.blocked ? " · blocked" : "") }),
      h("span", { class: "muted small", text: (u.username ? " @" + u.username : "") + ` · ${u.messages} messages · ${fmtTok(u.tokens_in + u.tokens_out)} tokens (≈ ${fmtTok(Math.round((u.tokens_in + u.tokens_out) / Math.max(u.messages, 1)))}/message; last reply ${fmtTok(u.last_in || 0)} in, ${fmtTok(u.last_out || 0)} out) · $${u.cost.toFixed(3)} · ` + new Date(u.last_seen * 1000).toLocaleString() }),
      h("div", { class: "muted small", dir: "auto", text: u.last_text })))));
}
async function openPersonaUser(u) {
  const box = $("#pbUsers");
  let ms = [];
  try { ms = await api("GET", `/api/persona/users/${u.tg_id}/messages`); } catch (e) { box.textContent = e.message; return; }
  box.replaceChildren(
    h("div", { class: "row" },
      h("button", { onclick: renderPersonaUsers }, "← Back"),
      h("strong", { style: "flex:1", text: (u.name || "") + (u.username ? " @" + u.username : "") }),
      h("label", { class: "check", title: "Your own messages in this chat teach the bot how you write" },
        h("input", { type: "checkbox", checked: u.is_owner, onchange: async e => { await api("POST", `/api/persona/users/${u.tg_id}/owner`, { owner: e.target.checked }); u.is_owner = e.target.checked; } }),
        " This is me — learn my writing"),
      h("button", { onclick: async () => { await api("POST", `/api/persona/users/${u.tg_id}/block`, { blocked: !u.blocked }); u.blocked = !u.blocked; renderPersonaUsers(); } }, u.blocked ? "Unblock" : "Block"),
      h("button", { class: "danger", onclick: async () => { if (!confirm("Delete this person and all their messages?")) return; await api("DELETE", `/api/persona/users/${u.tg_id}`); renderPersonaUsers(); } }, "Delete")),
    h("p", { class: "muted small", text: `${u.messages} messages · ${fmtTok(u.tokens_in)} tokens in (${fmtTok(u.tokens_cached)} from cache), ${fmtTok(u.tokens_out)} out · $${u.cost.toFixed(4)}` }),
    h("div", { class: "pb-convo" }, ...ms.map(m => h("div", { class: "pb-msg " + m.role },
      h("div", { dir: "auto", text: m.content }),
      h("div", { class: "muted small", text: new Date(m.created * 1000).toLocaleString() + (m.tokens_in ? ` · ${fmtTok(m.tokens_in)} in` + (m.tokens_cached ? ` (${fmtTok(m.tokens_cached)} cached)` : "") + `, ${fmtTok(m.tokens_out)} out` : "") + (m.cost ? ` · $${m.cost.toFixed(4)}` : "") })))));
}

// ---------- browser: chat chip and Settings > Browser ----------
function ago(ts) {
  if (!ts) return "never";
  const s = Math.max(0, Math.round(Date.now() / 1000 - ts));
  if (s < 60) return "just now";
  if (s < 3600) return Math.round(s / 60) + " min ago";
  if (s < 86400) return Math.round(s / 3600) + " h ago";
  return new Date(ts * 1000).toLocaleDateString();
}
function deviceState(d) {
  let st = {};
  try { st = typeof d.state === "string" ? JSON.parse(d.state) : (d.state || {}); } catch { /* ignore */ }
  if (!d.online) return { cls: "off", text: "offline · last seen " + ago(d.last_seen) };
  if (st.enabled === false) return { cls: "bad", text: "online, but switched off on the PC" };
  return { cls: "on", text: "online" + (st.controlling ? " · controlling tabs" : "") };
}
async function refreshBrowserChip() {
  const chip = $("#browserChip");
  if (!S.chat) return show(chip, false);
  const id = S.chat.id;
  let b;
  try { b = await api("GET", `/api/chats/${id}/browser`); } catch { return show(chip, false); }
  if (!S.chat || S.chat.id !== id) return;
  const devs = (b.devices || []).filter(d => d.kind !== "node");
  if (!b.server_available && !devs.length) return show(chip, false);
  const sel = $("#chatBrowser");
  const opts = [];
  if (b.server_available || b.current === "server") opts.push(h("option", { value: "server", text: "Server" + (b.server_available ? "" : " (Chromium off)") }));
  for (const d of devs) opts.push(h("option", { value: "device:" + d.id, text: d.name + (d.online ? " ●" : " (offline)") }));
  if (b.current === "ask") opts.unshift(h("option", { value: "ask", text: "Not chosen — the agent asks" }));
  sel.replaceChildren(...opts);
  sel.value = b.current;
  sel.title = b.chosen ? "Chosen for this chat" : "The default from Settings > Browser";
  const dot = $("#browserDot");
  const cur = devs.find(d => "device:" + d.id === b.current);
  dot.className = "bdot " + (b.current === "server" ? (b.server_available ? "on" : "bad") : cur ? deviceState(cur).cls : "off");
  dot.title = b.current === "server" ? "Server browser" : cur ? deviceState(cur).text : "";
  show(chip, true);
}
$("#chatBrowser").addEventListener("change", async e => {
  if (!S.chat) return;
  try {
    const b = await api("PUT", `/api/chats/${S.chat.id}/browser`, { browser: e.target.value });
    if (e.target.value.startsWith("device:") && !b.online) notice("Your PC is offline right now: open Chrome there (with the sark extension) before the agent uses it.", true);
  } catch (err) { notice("✗ " + err.message, true); }
  refreshBrowserChip();
});
setInterval(() => { if (S.chat && !document.hidden && !$("#browserChip").classList.contains("hidden")) refreshBrowserChip(); }, 20000);

let pairPoll = null, pairKnown = null;
async function renderDevices() {
  let r;
  try { r = await api("GET", "/api/devices"); } catch (e) { $("#devMsg").textContent = e.message; return null; }
  const list = $("#devList");
  if (!r.devices.length) list.replaceChildren(h("p", { class: "muted small", text: "No PC paired yet." }));
  else list.replaceChildren(...r.devices.map(d => {
    const st = deviceState(d);
    if (d.kind === "node") return nodeDeviceRow(d, st);
    const ask = h("input", { type: "checkbox" }); ask.checked = d.ask_first;
    ask.addEventListener("change", async () => { try { await api("PUT", "/api/devices/" + d.id, { ask_first: ask.checked }); } catch (e) { $("#devMsg").textContent = "✗ " + e.message; } });
    return h("div", { class: "dev-row" },
      h("span", { class: "bdot " + st.cls, title: st.text }),
      h("span", { class: "dev-name", dir: "auto", text: d.name }),
      h("span", { class: "muted small", text: (d.kind === "chrome" ? "Chrome" : d.kind) + (d.version ? " · v" + d.version : "") + " · " + st.text }),
      h("span", { class: "spacer" }),
      h("label", { class: "small", title: "The extension shows a notification on the PC the first time a chat wants to use it" }, ask, " Ask on the PC before first use in each chat"),
      h("button", { type: "button", class: "ghost", onclick: async () => {
        const n = prompt("Name for this PC", d.name); if (!n) return;
        try { await api("PUT", "/api/devices/" + d.id, { name: n }); renderBrowserTab(); } catch (e) { $("#devMsg").textContent = "✗ " + e.message; }
      } }, "Rename"),
      h("button", { type: "button", class: "danger", onclick: async () => {
        if (!confirm(`Revoke “${d.name}”? Its token stops working at once and the extension there forgets it.`)) return;
        try { await api("DELETE", "/api/devices/" + d.id); renderBrowserTab(); } catch (e) { $("#devMsg").textContent = "✗ " + e.message; }
      } }, "Revoke"));
  }));
  return r;
}
function nodeDeviceRow(d, st) {
  let s = {};
  try { s = d.state ? (typeof d.state === "string" ? JSON.parse(d.state) : d.state) : {}; } catch (e) { s = {}; }
  const folders = (s.folders || []).map(f => f.path + (f.write ? " (rw)" : " (ro)")).join(", ");
  const sy = d.sync || {};
  const bits = [d.online ? (s.models ? "models on" : "models off") : "", folders ? "folders: " + folders : (d.online ? "no folders shared" : ""), s.run && s.run !== "off" ? "pc_run: " + s.run : "",
    sy.at ? "last sync " + new Date(sy.at * 1000).toLocaleString() : "never synced",
    sy.model_calls ? `online models from the PC: ${sy.model_calls} calls, $${(sy.model_cost || 0).toFixed(4)}` : ""].filter(Boolean);
  return h("div", { class: "dev-row" },
    h("span", { class: "bdot " + st.cls, title: st.text }),
    h("span", { class: "dev-name", dir: "auto", text: d.name }),
    h("span", { class: "muted small", dir: "auto", text: "sark desktop" + (d.version ? " · " + d.version : "") + " · " + st.text + (bits.length ? " · " + bits.join(" · ") : "") }),
    h("span", { class: "spacer" }),
    h("button", { type: "button", class: "ghost", onclick: async () => {
      const n = prompt("Name for this PC", d.name); if (!n) return;
      try { await api("PUT", "/api/devices/" + d.id, { name: n }); renderBrowserTab(); } catch (e) { $("#devMsg").textContent = "✗ " + e.message; }
    } }, "Rename"),
    h("button", { type: "button", class: "danger", onclick: async () => {
      if (!confirm(`Revoke “${d.name}”? Its token stops working at once; its models and folders are no longer reachable.`)) return;
      try { await api("DELETE", "/api/devices/" + d.id); renderBrowserTab(); } catch (e) { $("#devMsg").textContent = "✗ " + e.message; }
    } }, "Revoke"));
}
function showPair(code, expires) {
  const box = $("#pairBox");
  $$(".pairUrl").forEach(x => { x.textContent = location.origin; });
  if (!code) { show(box, false); clearInterval(pairPoll); pairPoll = null; return; }
  $("#pairCode").textContent = code.slice(0, 4) + "-" + code.slice(4);
  $("#pairPanelUrl").textContent = location.origin;
  $("#pairHttpWarn").textContent = location.protocol === "http:" && !/^(127\.0\.0\.1|localhost)$/.test(location.hostname)
    ? "This panel is on plain http: pairing works, but the PC's token then travels unencrypted. Turn on HTTPS (sudo sark → SSL) or use a VPN/SSH tunnel if you can." : "";
  const tick = () => {
    const left = Math.round(expires - Date.now() / 1000);
    $("#pairExp").textContent = left > 0 ? `(works once, ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")} left)` : "(expired — make a new one)";
  };
  tick();
  show(box, true);
  clearInterval(pairPoll);
  pairPoll = setInterval(async () => {
    tick();
    if ($("#settings").classList.contains("hidden")) return;
    const r = await renderDevices();
    if (r && pairKnown !== null && r.devices.length > pairKnown) { showPair(""); $("#devMsg").textContent = "✓ Paired “" + r.devices[r.devices.length - 1].name + "”."; pairKnown = r.devices.length; renderBrowserPrefs(); }
  }, 3000);
}
async function renderBrowserPrefs() {
  let r, devs = [];
  try { r = await api("GET", "/api/browser/prefs"); devs = (await api("GET", "/api/devices")).devices.filter(d => d.kind !== "node"); } catch (e) { $("#bpMsg").textContent = e.message; return; }
  S.defaultDeny = r.default_deny;
  const f = $("#bpForm"), p = r.prefs;
  f.default.replaceChildren(h("option", { value: "server", text: "Server (headless Chromium)" + (r.server_available ? "" : " — not installed") }),
    ...devs.map(d => h("option", { value: "device:" + d.id, text: "My PC: " + d.name })),
    h("option", { value: "ask", text: "Ask in each chat" }));
  f.default.value = p.default;
  f.screenshots.value = p.screenshots;
  f.ask_password.checked = !!p.ask_password;
  f.release_after_min.value = p.release_after_min == null ? 2 : p.release_after_min;
  for (const k of ["action_snap_max", "full_snap_max", "diff_max_pct"]) f[k].value = p[k] || "";
  tokEst(f);
  f.deny.value = (p.deny || []).join("\n");
}
async function renderBrowserTab() {
  const r = await renderDevices();
  if (r) { pairKnown = r.devices.length; showPair(r.pair_code, r.pair_expires); }
  renderBrowserPrefs();
}
$("#btnPairNode").addEventListener("click", () => pairStart(true));
$("#btnPairDevice").addEventListener("click", () => pairStart(false));
async function pairStart(nodeSteps) {
  show($("#pairStepsNode"), nodeSteps); show($("#pairStepsChrome"), !nodeSteps);
  try { const r = await api("POST", "/api/devices/pair-code"); const d = await renderDevices(); pairKnown = d ? d.devices.length : 0; showPair(r.code, r.expires); $("#devMsg").textContent = ""; }
  catch (e) { $("#devMsg").textContent = "✗ " + e.message; }
}
$("#btnPairCancel").addEventListener("click", async () => { await api("DELETE", "/api/devices/pair-code"); showPair(""); });
$("#bpForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target, msg = $("#bpMsg");
  msg.textContent = "Saving…";
  try {
    await api("PUT", "/api/browser/prefs", { default: f.default.value, screenshots: f.screenshots.value, ask_password: f.ask_password.checked,
      release_after_min: f.release_after_min.value === "" ? 2 : Math.max(0, Math.round(+f.release_after_min.value || 0)),
      deny: f.deny.value.split(/[\s,]+/).map(x => x.trim()).filter(Boolean),
      action_snap_max: Math.round(+f.action_snap_max.value) || 0, full_snap_max: Math.round(+f.full_snap_max.value) || 0, diff_max_pct: Math.round(+f.diff_max_pct.value) || 0 });
    msg.textContent = "Saved."; renderBrowserPrefs();
  } catch (err) { msg.textContent = "✗ " + err.message; }
});
// tokEst fills each "≈ N tokens" span of a form from its characters input.
function tokEst(f) {
  for (const sp of $$(".tokest[data-for]", f)) {
    const inp = f.querySelector(`[name="${sp.dataset.for}"]`);
    if (!inp) continue;
    const v = +inp.value || +inp.placeholder || 0;
    sp.textContent = v > 0 ? `(≈ ${fmtN(estTok(v))} tokens max)` : v < 0 ? "(none sent)" : "";
  }
}
$("#bpForm").addEventListener("input", e => tokEst(e.currentTarget));
$("#btnBpResetDeny").addEventListener("click", () => { if (S.defaultDeny) $("#bpForm").deny.value = S.defaultDeny.join("\n"); });

// ---------- desktop: Online server (node mode) ----------
let nodeCfg = null, nodePoll = null;
function nodeFoldersUI() {
  const list = $("#nodeFolders");
  if (!nodeCfg.folders.length) { list.replaceChildren(h("p", { class: "muted small", text: "No folders shared." })); return; }
  list.replaceChildren(...nodeCfg.folders.map((f, i) => {
    const w = h("input", { type: "checkbox" }); w.checked = !!f.write;
    w.addEventListener("change", () => { f.write = w.checked; });
    return h("div", { class: "dev-row" },
      h("span", { class: "dev-name", dir: "ltr", text: f.path }),
      h("span", { class: "spacer" }),
      h("label", { class: "small" }, w, " can write"),
      h("button", { type: "button", class: "danger", onclick: () => { nodeCfg.folders.splice(i, 1); nodeFoldersUI(); } }, "Remove"));
  }));
}
function nodeStatusUI(st) {
  const names = { online: "Connected", connecting: "Connecting…", error: "Not connected", revoked: "Pairing removed on the server — pair again", off: st.paired ? "Off" : "Not paired" };
  $("#nodeState").textContent = (names[st.state] || st.state) + (st.state === "online" && st.name ? " as “" + st.name + "”" : "");
  $("#nodeErr").textContent = st.error || "";
  $("#nodeDot").className = "bdot " + (st.state === "online" ? "on" : "off");
}
async function renderNode() {
  let r;
  try { r = await api("GET", "/api/node"); } catch (e) { $("#nodeMsg").textContent = e.message; return; }
  nodeCfg = r.config; nodeCfg.folders = nodeCfg.folders || [];
  const f = $("#nodeForm");
  f.server_url.value = nodeCfg.server_url || ""; f.name.value = nodeCfg.name || ""; f.insecure_tls.checked = !!nodeCfg.insecure_tls;
  f.enabled.checked = !!nodeCfg.enabled; f.models.checked = !!nodeCfg.models; f.model_url.value = nodeCfg.model_url || "";
  f.run.value = nodeCfg.run || "off";
  nodeFoldersUI(); nodeStatusUI(r.status);
  renderSync();
  clearInterval(nodePoll);
  nodePoll = setInterval(async () => {
    if ($("#settings").classList.contains("hidden")) { clearInterval(nodePoll); return; }
    try { nodeStatusUI((await api("GET", "/api/node")).status); syncStatusUI((await api("GET", "/api/sync")).status); } catch (e) { /* keep last */ }
  }, 3000);
}
// ---------- desktop: sync with the online panel ----------
const syncKindNames = { provider: "providers", model: "model table", project: "projects", chat: "chats", msg: "messages", settings: "settings" };
function syncStatusUI(st) {
  const names = { off: "Sync is off", offline: "Not connected — sync waits", idle: "Up to date", syncing: "Syncing…", error: "Sync failed" };
  const pend = Object.entries(st.pending || {}).map(([k, n]) => n + " " + (syncKindNames[k] || k)).join(", ");
  $("#syncState").textContent = (names[st.state] || st.state) + (st.progress ? " (" + st.progress + ")" : "");
  $("#syncInfo").textContent = (st.last_sync ? "Last sync: " + new Date(st.last_sync * 1000).toLocaleString() : "Not synced yet") +
    (pend ? " · waiting to send: " + pend : "") + (st.state !== "idle" || !st.first_done ? (st.first_done ? "" : " · first full sync not finished") : "");
  $("#syncErr").textContent = st.error || "";
}
async function renderSync() {
  let r;
  try { r = await api("GET", "/api/sync"); } catch (e) { $("#syncErr").textContent = e.message; return; }
  const f = $("#syncForm");
  for (const k of ["enabled", "chats", "settings", "providers", "keys"]) f[k].checked = !!r.prefs[k];
  syncStatusUI(r.status);
}
$("#syncForm").addEventListener("change", async e => {
  const f = $("#syncForm");
  if (e.target.name === "keys" && f.keys.checked && !confirm("Also sync API keys? Keys of providers on both sides are copied to the other side (sent over the encrypted link, stored encrypted there).")) { f.keys.checked = false; return; }
  const p = {}; for (const k of ["enabled", "chats", "settings", "providers", "keys"]) p[k] = f[k].checked;
  try { syncStatusUI((await api("PUT", "/api/sync", p)).status); } catch (err) { $("#syncErr").textContent = "✗ " + err.message; }
});
$("#btnSyncNow").addEventListener("click", async () => {
  $("#syncState").textContent = "Syncing…";
  try { const r = await api("POST", "/api/sync/now"); syncStatusUI(r.status); if (r.error) $("#syncErr").textContent = "✗ " + r.error; } catch (err) { $("#syncErr").textContent = "✗ " + err.message; }
});
function nodeFormConfig() {
  const f = $("#nodeForm");
  return { ...nodeCfg, server_url: f.server_url.value.trim(), name: f.name.value.trim(), insecure_tls: f.insecure_tls.checked, enabled: f.enabled.checked,
    models: f.models.checked, model_url: f.model_url.value.trim(), run: f.run.value, folders: nodeCfg.folders };
}
$("#btnNodeFolderAdd").addEventListener("click", () => {
  const inp = $("#nodeFolderAdd"); let p = inp.value.trim().replace(/^"(.*)"$/, "$1");
  if (!p || !nodeCfg) return;
  if (!nodeCfg.folders.some(x => x.path.toLowerCase() === p.toLowerCase())) nodeCfg.folders.push({ path: p, write: false });
  inp.value = ""; nodeFoldersUI();
  $("#nodeMsg").textContent = "Press Save to share it.";
});
$("#nodeForm").addEventListener("submit", async e => {
  e.preventDefault();
  const msg = $("#nodeMsg");
  if ($("#nodeForm").run.value === "allow" && nodeCfg.run !== "allow" && !confirm("Let the online agent run commands on this PC without asking? Commands are not sandboxed.")) return;
  msg.textContent = "Saving…";
  try { const r = await api("PUT", "/api/node", nodeFormConfig()); nodeCfg = r.config; nodeCfg.folders = nodeCfg.folders || []; nodeFoldersUI(); nodeStatusUI(r.status); msg.textContent = "Saved."; }
  catch (err) { msg.textContent = "✗ " + err.message; }
});
$("#btnNodePair").addEventListener("click", async () => {
  const f = $("#nodeForm"), msg = $("#nodeMsg");
  msg.textContent = "Pairing…";
  try {
    const r = await api("POST", "/api/node/pair", { server_url: f.server_url.value.trim(), code: f.code.value.trim(), name: f.name.value.trim(), insecure_tls: f.insecure_tls.checked });
    f.code.value = ""; nodeStatusUI(r.status); f.enabled.checked = true; msg.textContent = "Connecting… the status above turns to Connected when it worked.";
  } catch (err) { msg.textContent = "✗ " + err.message; }
});
$("#btnNodeUnpair").addEventListener("click", async () => {
  if (!confirm("Unpair this PC from the online server? Revoke it in the online panel too.")) return;
  try { const r = await api("POST", "/api/node/unpair"); nodeStatusUI(r.status); $("#nodeForm").enabled.checked = false; } catch (err) { $("#nodeMsg").textContent = "✗ " + err.message; }
});

// ---------- tokens and cost per message, context inspector ----------
function applyCostPref() { $("#messages").classList.toggle("no-cost", !!(S.settings && S.settings.hide_msg_cost)); }
function hideKeyNotes(t) { return t.replace(/<keynotes>[\s\S]*?(<\/keynotes>|$)/gi, "").replace(/<keyn?o?t?e?s?$/i, ""); }
function costButton(sm) {
  return h("button", { type: "button", class: "msg-cost", dir: "ltr",
    title: (sm.model ? sm.model + " · " : "") + "Click to see exactly what was sent to the model",
    text: sarkCost.costLine(sm, costOpts()), onclick: () => openInspector(sm) });
}
const tokN = n => fmtN(n) + " tok";
function partBlock(p, open) {
  const items = (p.items || []).length ? h("ul", { class: "ctx-items" }, ...p.items.map(x => h("li", { dir: "auto", text: x }))) : null;
  return h("details", { class: "ctx-part", open: open ? "" : null },
    h("summary", {}, h("span", { class: "ctx-label", text: p.label }), h("span", { class: "ctx-tok", dir: "ltr", text: tokN(p.tokens) })),
    items, p.text ? h("pre", { class: "ctx-text", dir: "auto", text: p.text }) : null);
}
function partsBar(parts, total) {
  const colors = { core: "#6b8afd", tool_notes: "#8f7cf6", tools: "#f59e0b", memories: "#ec4899", keynotes: "#14b8a6", custom: "#0ea5e9", project: "#22c55e",
    agents_md: "#84cc16", nudge: "#eab308", rules: "#6b8afd", persona: "#22c55e", public: "#0ea5e9", private: "#ec4899", own: "#f59e0b", chat: "#14b8a6", stickers: "#f97316", summary: "#a855f7", history: "#64748b", tool_results: "#ef4444", message: "#111827", images: "#f97316", draft: "#9ca3af" };
  return h("div", { class: "ctx-bar", dir: "ltr" }, ...parts.filter(p => p.tokens > 0).map(p =>
    h("span", { title: `${p.label}: ${fmtN(p.tokens)} tokens`, style: `flex:${p.tokens};background:${colors[p.key] || "#999"}` })));
}
async function openInspector(sm) {
  const body = $("#inspBody");
  $("#inspTitle").textContent = "What was sent";
  body.replaceChildren(h("p", { class: "muted", text: "Loading…" }));
  show($("#inspector"), true);
  let rec;
  try { rec = await api("GET", `/api/chats/${sm.chat_id}/inspect/${sm.id}`); } catch (e) {
    body.replaceChildren(h("p", { class: "muted", text: "No record for this reply (older than v0.4.1, or more than 200 requests ago)." }),
      h("p", { class: "msg-cost static", dir: "ltr", text: sarkCost.costLine(sm, costOpts()) }),
      h("div", { class: "row" }, h("button", { type: "button", class: "insp-bts", text: "⟨/⟩ Behind the scenes of this reply", onclick: () => { show($("#inspector"), false); openTraceForMessage(sm); } })));
    return;
  }
  const d = rec.data || {};
  const parts = d.parts || [];
  const rows = [
    ["Model", d.model || sm.model || "—"],
    ["Input (provider)", fmtN(d.input_tokens) + " tokens" + (d.cache_read ? ` (${fmtN(d.cache_read)} cached)` : "")],
    ["Input (estimate of the parts)", fmtN(d.est_total) + " tokens"],
    ["Output", fmtN(d.output_tokens) + " tokens"],
    ["Cost", d.cost ? sarkCost.usd(d.cost) + (S.fxRate ? " · " + sarkCost.toman(d.cost, S.fxRate) : "") + " (this request only)" : d.priced === false ? "unknown (no price for this model)" : "$0"],
  ];
  body.replaceChildren(
    h("div", { class: "ctx-sum" }, ...rows.map(([k, v]) => h("div", { class: "hi-row" }, h("span", { class: "muted", text: k }), h("b", { dir: "ltr", text: v })))),
    partsBar(parts),
    h("p", { class: "muted small", text: "Every part of the request, largest first. Token counts are estimates (about 4 characters per token, 2.5 for Persian); the provider's number above is exact. Open a part to read its full text." }),
    ...[...parts].sort((a, b) => b.tokens - a.tokens).map(p => partBlock(p)),
    h("details", { class: "ctx-part" }, h("summary", {}, h("span", { class: "ctx-label", text: "Raw request JSON" + (d.raw_truncated ? " (cut at 150 KB)" : "") }), h("span", { class: "ctx-tok muted", text: "keys and passwords hidden" })),
      h("pre", { class: "ctx-text", dir: "ltr", text: (() => { try { return JSON.stringify(JSON.parse(d.raw_request), null, 2); } catch { return d.raw_request || ""; } })() })),
    h("div", { class: "row" }, h("button", { type: "button", text: "Change what is sent…", onclick: () => { show($("#inspector"), false); openCtxDialog(); } }),
      h("button", { type: "button", class: "insp-bts", text: "⟨/⟩ Behind the scenes of this reply", onclick: () => { show($("#inspector"), false); openTraceForMessage(sm); } })));
}
$("#btnInspClose").addEventListener("click", () => show($("#inspector"), false));
$("#inspector").addEventListener("click", e => { if (e.target.id === "inspector") show($("#inspector"), false); });

// ---------- context settings (per chat and defaults) ----------
const CTX_GROUPS = ["files", "shell", "web", "browser", "servers", "admin", "pc", "memory", "github"];
const CTX_FIELDS = [
  ["tools", "Tools sent", [["auto", "On demand — a tiny loader; the model asks for groups it needs (default)"], ["all", "All tools every time"], ["none", "No tools (plain chat)"], ["groups", "Only the groups I pick"]]],
  ["sticky_tools", "Tool groups loaded on demand", [["on", "Stay loaded for this chat (default)"], ["off", "Only for the current task"]]],
  ["memories", "Memories", [["relevant", "Only notes related to my message (default)"], ["all", "All notes"], ["off", "None"]]],
  ["history", "History", [["lean", "Lean — key notes + last few exchanges (default)"], ["full", "Full, summarized when it gets long"]]],
  ["core", "System prompt", [["full", "Full (default)"], ["compact", "Compact — for small models"]]],
  ["custom_instr", "Custom instructions (Settings > General)", [["on", "Send (default)"], ["off", "Don't send"]]],
  ["project_instr", "Project instructions", [["on", "Send (default)"], ["off", "Don't send"]]],
  ["agents_md", "AGENTS.md of the working folder", [["on", "Send (default)"], ["off", "Don't send"]]],
];
// Numeric context settings: [key, label, built-in default, unit, global only].
// unit "chars" shows its token estimate; -1 has the meaning in the label.
const CTX_NUMS = [
  ["budget", "Context budget per request, tokens (-1 = the model's whole window)", 32000, "tokens"],
  ["summarize_at", "Summarize older messages when a request reaches N tokens (-1 = never)", 24000, "tokens"],
  ["lean_keep", "Earlier exchanges kept word for word (lean history)", 2, "count"],
  ["memory_top_n", "Related memory notes sent (relevant)", 5, "count"],
  ["tool_output_max", "Largest tool result, characters", 30000, "chars"],
  ["clip_keep", "Newest tool results sent whole (default 4 lean / 8 full)", 0, "count"],
  ["clip_chars", "Older tool results cut to N characters (default 800 lean / 2000 full)", 0, "chars"],
  ["keep_snapshots", "Browser page snapshots sent whole (older ones become a one-line stub)", 1, "count"],
  ["mem_user_chars", "Memory review: characters per message of yours", 4000, "chars", true],
  ["mem_agent_chars", "Memory review: characters per agent reply", 300, "chars", true],
  ["mem_max_out", "Memory review: max output tokens", 1500, "tokens", true],
  ["summary_max_out", "Summary: max output tokens", 4096, "tokens", true],
];
const estTok = chars => Math.round(chars / 4);
// ctxDefault is what an inherited field means: the Settings > Context value
// (for a chat) or the built-in default.
function ctxDefault(k, forChat) {
  const g = (forChat && S.settings && S.settings.context) || {};
  const f = CTX_FIELDS.find(x => x[0] === k);
  let v = g[k] != null && g[k] !== "" && g[k] !== 0 ? String(g[k]) : null;
  if (v == null) v = f[2][0][0];
  const o = f[2].find(x => x[0] === v);
  return (o ? o[1] : v).replace(/ \(default.*?\)/, "").replace(/ — .*/, "");
}
function numDefault(k, forChat) {
  const g = (forChat && S.settings && S.settings.context) || {};
  if (g[k]) return g[k];
  if (k === "budget" && S.settings && S.settings.context_budget) return S.settings.context_budget;
  return CTX_NUMS.find(x => x[0] === k)[2];
}
function ctxForm(prefs, forChat, groups, onChange) {
  const box = h("div", { class: "ctx-form grid2" });
  const els = {};
  for (const [k, label, opts] of CTX_FIELDS) {
    const sel = h("select", { name: k }, h("option", { value: "", text: (forChat ? "Default: " : "Built-in: ") + ctxDefault(k, forChat) }), ...opts.map(([v, t]) => h("option", { value: v, text: t })));
    sel.value = prefs[k] == null || prefs[k] === 0 ? "" : String(prefs[k]);
    if (sel.selectedIndex < 0) sel.value = "";
    els[k] = sel;
    box.append(h("label", {}, label, sel));
  }
  const nums = {};
  for (const [k, label, , unit, globalOnly] of CTX_NUMS) {
    if (globalOnly && forChat) continue;
    const d = numDefault(k, forChat);
    const inp = h("input", { type: "number", name: k, dir: "ltr", step: unit === "count" ? "1" : "100", placeholder: d ? String(d) : "auto", value: prefs[k] || "" });
    const est = h("span", { class: "muted small tokest" });
    const upd = () => { const v = +inp.value || +d || 0; est.textContent = unit === "chars" && v > 0 ? `≈ ${fmtN(estTok(v))} tokens max` : ""; };
    inp.addEventListener("input", () => { upd(); onChange && onChange(); }); upd();
    nums[k] = inp;
    box.append(h("label", {}, label, " ", est, inp));
  }
  const gbox = h("div", { class: "ctx-groups" }, ...(groups || CTX_GROUPS).map(g => {
    const name = typeof g === "string" ? g : g.name;
    const cb = h("input", { type: "checkbox", value: name });
    cb.checked = (prefs.tool_groups || []).includes(name);
    return h("label", { class: "check", title: g.desc || "" }, cb, " " + name);
  }));
  const gwrap = h("div", { class: "ctx-groups-wrap" }, h("span", { class: "muted small", text: "Tool groups to send:" }), gbox);
  const syncG = () => show(gwrap, els.tools.value === "groups");
  els.tools.addEventListener("change", syncG); syncG();
  if (onChange) { box.addEventListener("change", onChange); gbox.addEventListener("change", onChange); }
  const wrap = h("div", {}, box, gwrap);
  wrap.read = () => {
    const o = {};
    for (const [k] of CTX_FIELDS) { const v = els[k].value; if (v !== "") o[k] = v; }
    for (const k in nums) { const v = Math.round(+nums[k].value); if (v) o[k] = v; }
    if (o.tools === "groups") o.tool_groups = $$("input:checked", gbox).map(x => x.value);
    return o;
  };
  return wrap;
}
function renderCtxDefaults() {
  let timer = 0;
  const f = ctxForm(S.settings.context || {}, false, null, () => { clearTimeout(timer); timer = setTimeout(ctxDefaultTable, 300); });
  $("#ctxDefaults").replaceChildren(f);
  const nz = S.settings.nudge || {}, nb = $("#nudgeBox");
  nb.querySelector("[name=nudge_mode]").value = nz.mode || "auto";
  nb.querySelector("[name=nudge_max]").value = nz.max || "";
  $("#nudgeTok").textContent = "about 30 tokens each";
  let rules = (nz.rules || []).map(r => ({ ...r }));
  const drawRules = () => {
    $("#nudgeRules").replaceChildren(
      h("p", { class: "muted small", text: "Per provider / model (first match wins; empty model = every model of that provider):" }),
      ...rules.map((r, i) => {
        const prov = h("select", {}, h("option", { value: "0", text: "Any provider" }), ...S.providers.map(p => h("option", { value: p.id, text: p.name })));
        prov.value = String(r.provider_id || 0); prov.onchange = () => r.provider_id = +prov.value;
        const model = h("input", { dir: "ltr", placeholder: "model name starts with…", value: r.model || "" }); model.oninput = () => r.model = model.value.trim();
        const mode = h("select", {}, ...["auto", "always", "off"].map(m => h("option", { value: m, text: m }))); mode.value = r.mode || "auto"; mode.onchange = () => r.mode = mode.value;
        const mx = h("input", { type: "number", min: "0", max: "20", dir: "ltr", placeholder: "max", value: r.max || "", style: "max-width:5em" }); mx.oninput = () => r.max = +mx.value || 0;
        return h("div", { class: "row nudge-rule" }, prov, model, mode, mx, h("button", { type: "button", class: "ghost", text: "✕", onclick: () => { rules.splice(i, 1); drawRules(); } }));
      }),
      h("button", { type: "button", class: "ghost", text: "+ Rule for a provider or model", onclick: () => { rules.push({ provider_id: 0, model: "", mode: "off" }); drawRules(); } }));
  };
  drawRules();
  $("#btnCtxDefaultsSave").onclick = async () => {
    const nudge = { mode: nb.querySelector("[name=nudge_mode]").value, max: Math.round(+nb.querySelector("[name=nudge_max]").value) || 0, rules };
    try { S.settings = await api("PUT", "/api/settings", { ...S.settings, context: f.read(), nudge }); $("#ctxDefaultsMsg").textContent = "Saved."; }
    catch (err) { $("#ctxDefaultsMsg").textContent = err.message; }
  };
  async function ctxDefaultTable() {
    const box = $("#ctxDefaultTable");
    let pv;
    try { pv = await api("POST", "/api/context/preview", { context: f.read() }); } catch (e) { box.replaceChildren(h("p", { class: "muted small", text: e.message })); return; }
    box.replaceChildren(
      h("table", { class: "ctx-table", dir: "ltr" },
        h("thead", {}, h("tr", {}, h("th", { text: "Part" }), h("th", { text: "Tokens" }), h("th", { text: "Share" }))),
        h("tbody", {}, ...pv.parts.map(p => h("tr", {}, h("td", {}, partBlock(p)), h("td", { class: "num", text: fmtN(p.tokens) }),
          h("td", { class: "num", text: pv.total ? Math.round(100 * p.tokens / pv.total) + "%" : "" }))),
          h("tr", { class: "total" }, h("td", { text: "Total" }), h("td", { class: "num", text: fmtN(pv.total) }), h("td", { text: "" })))),
      h("p", { class: "muted small", text: `Budget in effect: ${fmtN(pv.budget)} tokens · summarize at ${pv.prefs.summarize_at < 0 ? "never" : fmtN(pv.prefs.summarize_at) + " tokens"}. Later messages add earlier messages and tool results; tool groups loaded on demand add their definitions.` }));
  }
  ctxDefaultTable();
}
async function openCtxDialog() {
  if (!S.chat) return;
  const body = $("#ctxBody");
  body.replaceChildren(h("p", { class: "muted", text: "Loading…" }));
  show($("#ctxDialog"), true);
  let r;
  try { r = await api("GET", `/api/chats/${S.chat.id}/context`); } catch (e) { body.replaceChildren(h("p", { class: "err-text", text: e.message })); return; }
  renderCtxDialog(r);
}
function renderCtxDialog(r) {
  const body = $("#ctxBody"), pv = r.preview;
  const form = ctxForm(r.ctx || {}, true, pv && pv.groups);
  const notes = h("textarea", { rows: 5, dir: "auto", placeholder: "Nothing yet. In lean mode the model adds 1–2 lines after each reply." });
  notes.value = r.keynotes || "";
  const msg = h("span", { class: "muted small" });
  const est = pv ? h("div", { class: "ctx-est" },
    h("div", { class: "hi-row" }, h("span", { text: "Next message will send about" }), h("b", { dir: "ltr", text: fmtN(pv.total) + " tokens" + (pv.total && S.fxRate ? "" : "") })),
    h("div", { class: "muted small", dir: "ltr", text: `Effective: tools ${pv.prefs.tools}, memories ${pv.prefs.memories}, history ${pv.prefs.history}${pv.prefs.history === "lean" ? " (last " + pv.prefs.lean_keep + ")" : ""}, budget ${fmtN(pv.budget)} tokens, summarize at ${pv.prefs.summarize_at < 0 ? "never" : fmtN(pv.prefs.summarize_at)}, tool results ${fmtN(pv.prefs.tool_output_max)} chars, page snapshots kept ${pv.prefs.keep_snapshots}` }),
    partsBar(pv.parts), ...pv.parts.map(p => partBlock(p))) : h("p", { class: "err-text", text: r.preview_error || "" });
  const loaded = (r.ctx && r.ctx.loaded) || [];
  body.replaceChildren(...[
    est,
    h("h3", { text: "What to send in this chat" }), form,
    loaded.length ? h("div", { class: "row" }, h("span", { class: "muted small", text: "Loaded on demand so far: " + loaded.join(", ") }),
      h("button", { type: "button", class: "ghost", text: "Unload", onclick: () => saveCtx({ reset_loaded: true }) })) : null,
    h("h3", { text: `Key notes (${(r.keynotes || "").split("\n").filter(Boolean).length}/${r.max_keynotes})` }),
    h("p", { class: "muted small", text: "Short notes the model keeps about this chat in lean mode. They replace older messages. Edit or clear them freely; one note per line." }),
    notes,
    h("div", { class: "row" }, h("button", { class: "primary", type: "button", text: "Save", onclick: () => saveCtx({ ctx: form.read(), keynotes: notes.value }) }), msg)].filter(Boolean));
  async function saveCtx(b) {
    try { const nr = await api("PUT", `/api/chats/${S.chat.id}/context`, b); renderCtxDialog(nr); const m = $$("#ctxBody > .row > span.muted").pop(); if (m) m.textContent = "Saved. The estimate above is updated."; }
    catch (err) { msg.textContent = err.message; }
  }
}
$("#btnChatContext").addEventListener("click", openCtxDialog);
$("#btnCtxClose").addEventListener("click", () => show($("#ctxDialog"), false));
$("#ctxDialog").addEventListener("click", e => { if (e.target.id === "ctxDialog") show($("#ctxDialog"), false); });
