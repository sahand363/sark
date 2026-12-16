// sark extension service worker.
//
// One WebSocket to the sark panel (/api/devices/ws). The server sends
// requests ("tabs.new", "cdp", "page.call", ...); this worker answers them by
// driving tabs through chrome.debugger, but only tabs inside the orange
// "sark" tab group, only http(s) pages, never a blocked site, and only the
// DevTools methods in policy.js. docs/device-protocol.md has the format.
"use strict";
importScripts("policy.js", "page-fns.js", "snapshot.js");

const VERSION = chrome.runtime.getManifest().version;
const GROUP_TITLE = "sark";
const GROUP_COLOR = "orange";
const PING_MS = 20000;          // WebSocket traffic keeps the worker alive (Chrome 116+)
const MAX_BACKOFF_MS = 60000;
const PROMPT_TIMEOUT_MS = 120000;
const CMD_TIMEOUT_MS = 20000;   // one DevTools command; a hung one errors instead of hanging the call
const AX_TIMEOUT_MS = 40000;    // Accessibility.getFullAXTree on a heavy page
const OUTBOX_MS = 30000;        // replies kept while the socket is down, resent after reconnect

let ws = null;
let backoff = 1000;
let reconnectTimer = null;
let pingTimer = null;
let noReconnect = false;        // set by "bye" reasons that need the user
let stoppedAt = 0;              // last Stop press: in-flight calls fail as "stopped"
let pairWaiter = null;          // resolves the popup's pair request
const attached = new Set();     // tab ids with our debugger attached
const prompts = new Map();      // prompt id -> { resolve, timer, chatTitle }
let outbox = [];                // [{ reply, until }] answers the socket could not take

// ---------- storage ----------

const DEFAULTS = { panelUrl: "", token: "", deviceId: 0, deviceName: "", enabled: true, deny: [], status: "unpaired", lastError: "", lastConnected: 0 };

function getCfg() { return chrome.storage.local.get(DEFAULTS); }
function setCfg(v) { return chrome.storage.local.set(v); }

async function setStatus(status, lastError) {
  const v = { status };
  if (lastError !== undefined) v.lastError = lastError;
  if (status === "connected") { v.lastConnected = Date.now(); v.lastError = ""; }
  await setCfg(v);
  updateBadge();
}

async function updateBadge() {
  const c = await getCfg();
  let text = "", color = "#888888";
  if (prompts.size > 0) { text = "?"; color = "#e8710a"; }
  else if (attached.size > 0) { text = "ON"; color = "#e8710a"; }
  else if (c.status === "connected") { text = c.enabled ? "" : "off"; color = "#1e8e3e"; }
  else if (c.token && c.status !== "connected") { text = "!"; color = "#d93025"; }
  try {
    await chrome.action.setBadgeText({ text });
    await chrome.action.setBadgeBackgroundColor({ color });
  } catch (e) { /* ignore */ }
}

// ---------- connection ----------

function wsUrl(panel) {
  const u = new URL(panel);
  if (u.protocol !== "http:" && u.protocol !== "https:") throw new Error("the panel address must start with http:// or https://");
  u.protocol = u.protocol === "https:" ? "wss:" : "ws:";
  u.pathname = u.pathname.replace(/\/+$/, "") + "/api/devices/ws";
  u.search = ""; u.hash = "";
  return u.toString();
}

function send(obj) {
  if (ws && ws.readyState === WebSocket.OPEN) { ws.send(JSON.stringify(obj)); return true; }
  return false;
}

// sendReply sends an answer, or keeps it for OUTBOX_MS and resends it with
// the same call id once connected again (the server takes it if the call
// still waits, else drops it).
function sendReply(reply) {
  if (send(reply)) return;
  outbox.push({ reply, until: Date.now() + OUTBOX_MS });
}

function flushOutbox() {
  const now = Date.now(), keep = [];
  for (const o of outbox) {
    if (o.until < now) continue;
    if (!send(o.reply)) keep.push(o);
  }
  outbox = keep;
}

function emit(event, data) { send({ type: "event", event, data: data || {} }); }

function scheduleReconnect() {
  if (reconnectTimer || noReconnect) return;
  const wait = Math.min(backoff, MAX_BACKOFF_MS) * (0.75 + Math.random() * 0.5);
  backoff = Math.min(backoff * 2, MAX_BACKOFF_MS);
  reconnectTimer = setTimeout(() => { reconnectTimer = null; connect(); }, wait);
}

// connect opens the socket. With pair = {code, name} it pairs first.
async function connect(pair) {
  const c = await getCfg();
  if (!c.panelUrl || (!c.token && !pair)) { await setStatus(c.token ? "error" : "unpaired"); return; }
  if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING) && !pair) return;
  if (ws) { try { ws.onclose = null; ws.close(); } catch (e) { /* ignore */ } ws = null; }
  let url;
  try { url = wsUrl(c.panelUrl); } catch (e) { await setStatus("error", e.message); return; }
  noReconnect = false;
  await setStatus("connecting");
  const sock = new WebSocket(url);
  ws = sock;
  sock.onopen = async () => {
    const platform = await chrome.runtime.getPlatformInfo().catch(() => ({ os: "" }));
    const base = { kind: "chrome", version: VERSION, capabilities: ["browser"], state: { enabled: c.enabled, os: platform.os } };
    if (pair) sock.send(JSON.stringify({ type: "pair", code: pair.code, name: pair.name, ...base }));
    else sock.send(JSON.stringify({ type: "hello", token: c.token, name: c.deviceName, ...base }));
    clearInterval(pingTimer);
    pingTimer = setInterval(() => send({ type: "ping" }), PING_MS);
  };
  sock.onmessage = ev => { onMessage(sock, ev.data).catch(e => console.warn("sark:", e)); };
  sock.onerror = () => { /* onclose follows */ };
  sock.onclose = async () => {
    if (ws !== sock) return;
    ws = null;
    clearInterval(pingTimer);
    if (pairWaiter) { pairWaiter({ ok: false, error: "could not reach the panel at " + c.panelUrl }); pairWaiter = null; }
    const cur = await getCfg();
    if (cur.status === "connected" || cur.status === "connecting") await setStatus("offline", cur.status === "connecting" ? "could not reach " + cur.panelUrl : "");
    if (cur.token) scheduleReconnect();
  };
}

async function onMessage(sock, raw) {
  let m;
  try { m = JSON.parse(raw); } catch (e) { return; }
  switch (m.type) {
    case "paired":
      await setCfg({ token: m.token, deviceId: m.device_id, deviceName: m.name || "" });
      if (pairWaiter) { pairWaiter({ ok: true, name: m.name }); pairWaiter = null; }
      break;
    case "welcome":
      backoff = 1000;
      await setCfg({ deviceId: m.device_id, deviceName: m.name || "", deny: (m.config && m.config.deny) || [] });
      await setStatus("connected");
      flushOutbox();
      emit("state", await stateNow());
      break;
    case "bye": {
      if (sock !== ws) break; // a stale socket's goodbye ("replaced") is not about the live one
      const msg = (m.error && m.error.message) || m.reason || "disconnected";
      if (m.reason === "revoked") {
        noReconnect = true;
        await detachAll("revoked");
        await setCfg({ token: "", deviceId: 0 });
        await setStatus("unpaired", "This PC was removed in the panel. Pair it again to use it.");
      } else if (m.reason === "bad_code" || m.reason === "locked") {
        noReconnect = true;
        await setStatus("unpaired", msg);
      } else if (m.reason === "replaced") {
        noReconnect = true; // a newer connection of this same device took over
      } else {
        await setStatus("error", msg);
      }
      if (pairWaiter) { pairWaiter({ ok: false, error: msg }); pairWaiter = null; }
      break;
    }
    case "ping": send({ type: "pong" }); break;
    case "pong": break;
    case "event":
      if (m.event === "config" && m.data) await setCfg({ deny: m.data.deny || [] });
      break;
    case "req": {
      let reply;
      const t0 = Date.now();
      const what = m.method === "cdp" && m.params ? "cdp " + m.params.method : m.method;
      try {
        const result = await handle(m.method, m.params || {});
        reply = { type: "res", id: m.id, result: result === undefined ? {} : result };
      } catch (e) {
        let code = e.code || "failed";
        if (Date.now() - stoppedAt < 3000) code = "stopped";
        reply = { type: "res", id: m.id, error: { code, message: String(e.message || e) } };
      }
      sendReply(reply); // on whichever socket is live now
      const diag = { lastCall: what, lastCallMs: Date.now() - t0, lastCallAt: Date.now() };
      if (reply.error) diag.lastCallError = what + ": " + reply.error.message;
      chrome.storage.session.set(diag).catch(() => {});
      break;
    }
  }
}

async function stateNow() {
  const c = await getCfg();
  return { enabled: c.enabled, controlling: attached.size > 0 };
}

// ---------- errors ----------

function fail(code, message) { const e = new Error(message); e.code = code; return e; }

// ---------- tab group ----------

async function groupId() {
  const s = await chrome.storage.session.get({ groupId: -1 });
  if (s.groupId >= 0) {
    try { await chrome.tabGroups.get(s.groupId); return s.groupId; } catch (e) { /* gone */ }
  }
  const found = await chrome.tabGroups.query({ title: GROUP_TITLE });
  if (found.length) { await chrome.storage.session.set({ groupId: found[0].id }); return found[0].id; }
  return -1;
}

async function addToGroup(tabId) {
  let g = await groupId();
  if (g >= 0) {
    try { await chrome.tabs.group({ tabIds: [tabId], groupId: g }); return g; } catch (e) { /* other window: new group */ }
  }
  g = await chrome.tabs.group({ tabIds: [tabId] });
  await chrome.tabGroups.update(g, { title: GROUP_TITLE, color: GROUP_COLOR, collapsed: false });
  await chrome.storage.session.set({ groupId: g });
  return g;
}

async function controlledTab(id) {
  const tabId = parseInt(id, 10);
  if (!Number.isInteger(tabId)) throw fail("bad_request", "bad tab id");
  let tab;
  try { tab = await chrome.tabs.get(tabId); } catch (e) { throw fail("not_found", "tab " + id + " is closed"); }
  const g = await groupId();
  if (g < 0 || tab.groupId !== g) throw fail("not_found", "tab " + id + " is not in the sark tab group, so sark may not use it");
  return tab;
}

async function sarkTabs() {
  const g = await groupId();
  if (g < 0) return [];
  return chrome.tabs.query({ groupId: g });
}

// ---------- debugger ----------

// withTimeout fails with a clear error if p does not settle in ms.
function withTimeout(p, ms, what) {
  let timer;
  const t = new Promise((_, reject) => {
    timer = setTimeout(() => reject(fail("failed", "Chrome did not finish " + what + " within " + Math.round(ms / 1000) + " s (the page may be frozen or very heavy)")), ms);
  });
  return Promise.race([p, t]).finally(() => clearTimeout(timer));
}

// dbg is chrome.debugger.sendCommand with a time limit: a command Chrome
// never answers (busy page, worker restarted mid-command) used to hang the
// call until the server gave up.
function dbg(tabId, method, params, ms) {
  if (!ms) ms = method === "Accessibility.getFullAXTree" ? AX_TIMEOUT_MS : CMD_TIMEOUT_MS;
  return withTimeout(chrome.debugger.sendCommand({ tabId }, method, params || {}), ms, method);
}

// The attached tab ids also live in storage.session: Chrome keeps the
// debugger attached when it restarts this worker, but memory is lost.
function saveAttached() { chrome.storage.session.set({ attached: [...attached] }).catch(() => {}); }
function markAttached(tabId) { attached.add(tabId); saveAttached(); }
function markDetached(tabId) { const had = attached.delete(tabId); if (had) saveAttached(); return had; }

// restoreAttached runs at worker start: tabs Chrome still has our debugger
// on (and that are ours: remembered, or in the sark group) go back into
// attached after a cheap command proves the session works.
async function restoreAttached() {
  try {
    const s = await chrome.storage.session.get({ attached: [] });
    const known = new Set(s.attached || []);
    const g = await groupId();
    const targets = await chrome.debugger.getTargets();
    for (const t of targets) {
      if (!t.attached || !t.tabId || attached.has(t.tabId)) continue;
      let ours = known.has(t.tabId);
      if (!ours && g >= 0) { try { ours = (await chrome.tabs.get(t.tabId)).groupId === g; } catch (e) { /* closed */ } }
      if (!ours) continue;
      try { await dbg(t.tabId, "Runtime.evaluate", { expression: "1", returnByValue: true }, 5000); attached.add(t.tabId); } catch (e) { /* not ours, or dead */ }
    }
  } catch (e) { console.warn("sark: restore", e); }
  saveAttached();
  updateBadge();
}
const restored = restoreAttached();

async function attach(tabId) {
  await restored;
  if (attached.has(tabId)) return;
  try {
    await withTimeout(chrome.debugger.attach({ tabId }, "1.3"), CMD_TIMEOUT_MS, "attaching to the tab");
  } catch (e) {
    const msg = String(e.message || e);
    if (/already attached/i.test(msg)) {
      // after a worker restart we may still be attached: check it is ours
      try { await dbg(tabId, "Runtime.evaluate", { expression: "1", returnByValue: true }, 5000); markAttached(tabId); updateBadge(); return; } catch (e2) { /* someone else */ }
      throw fail("failed", "another debugger (DevTools?) is attached to that tab; close DevTools there");
    }
    throw fail("failed", "could not control the tab: " + msg);
  }
  markAttached(tabId);
  updateBadge();
  emit("state", await stateNow());
}

async function detach(tabId) {
  if (!markDetached(tabId)) return;
  try { await chrome.debugger.detach({ tabId }); } catch (e) { /* already gone */ }
  updateBadge();
}

async function detachAll(why) {
  for (const id of [...attached]) await detach(id);
  for (const [id, p] of prompts) { clearTimeout(p.timer); p.resolve(false); prompts.delete(id); chrome.notifications.clear(id); }
  if (why) emit("control.stopped", { reason: why });
  emit("state", await stateNow());
  updateBadge();
}

async function cmd(tabId, method, params) {
  await attach(tabId);
  try {
    return await dbg(tabId, method, params);
  } catch (e) {
    if (e.code) throw e;
    throw fail("failed", String(e.message || e));
  }
}

// ---------- request handlers ----------

async function ensureEnabled() {
  const c = await getCfg();
  if (!c.enabled) throw fail("disabled", "sark is switched off on this PC (the switch in the sark extension)");
  return c;
}

function tabInfo(t) { return { id: String(t.id), title: t.title || "", url: t.url || t.pendingUrl || "", active: !!t.active }; }

async function handle(method, p) {
  const c = await ensureEnabled();
  switch (method) {
    case "control.request": return askPermission(p);
    case "tabs.list": return { tabs: (await sarkTabs()).map(tabInfo) };
    case "tabs.new": {
      const why = SARK_POLICY.checkUrl(p.url, c.deny);
      if (why) throw fail("denied", why);
      const g = await groupId();
      const props = { url: "about:blank", active: true };
      if (g >= 0) { try { props.windowId = (await chrome.tabGroups.get(g)).windowId; } catch (e) { /* gone */ } }
      let tab;
      try { tab = await chrome.tabs.create(props); } catch (e) {
        const w = await chrome.windows.create({ url: "about:blank", focused: true });
        tab = w.tabs[0];
      }
      await addToGroup(tab.id);
      await attach(tab.id);
      if (p.url && p.url !== "about:blank") await cmd(tab.id, "Page.navigate", { url: p.url });
      return tabInfo(await chrome.tabs.get(tab.id));
    }
    case "tabs.close": {
      const t = await controlledTab(p.tab);
      await detach(t.id);
      await chrome.tabs.remove(t.id);
      return {};
    }
    case "tabs.select": {
      const t = await controlledTab(p.tab);
      await chrome.tabs.update(t.id, { active: true });
      return {};
    }
    case "cdp": {
      if (!SARK_POLICY.methodAllowed(p.method)) throw fail("denied", "DevTools method " + p.method + " is not allowed by the sark extension");
      const t = await controlledTab(p.tab);
      const cur = SARK_POLICY.checkUrl(t.url || t.pendingUrl || "", c.deny);
      if (cur) { await detach(t.id); throw fail("denied", "the tab is on a page sark may not use: " + cur); }
      if (p.method === "Page.navigate") {
        const why = SARK_POLICY.checkUrl(p.params && p.params.url, c.deny);
        if (why) throw fail("denied", why);
      }
      return cmd(t.id, p.method, p.params);
    }
    case "page.call": {
      const src = self.SARK_PAGE_FNS[p.fn];
      if (!src) throw fail("not_found", "unknown page function " + p.fn);
      const t = await controlledTab(p.tab);
      const cur = SARK_POLICY.checkUrl(t.url || t.pendingUrl || "", c.deny);
      if (cur) { await detach(t.id); throw fail("denied", "the tab is on a page sark may not use: " + cur); }
      const args = Array.isArray(p.args) ? p.args : [];
      let r;
      if (p.object_id) {
        r = await cmd(t.id, "Runtime.callFunctionOn", { objectId: p.object_id, functionDeclaration: src, arguments: args.map(v => ({ value: v })), returnByValue: true, awaitPromise: true });
      } else {
        r = await cmd(t.id, "Runtime.evaluate", { expression: "(" + src + ").apply(null, " + JSON.stringify(args) + ")", returnByValue: true, awaitPromise: true });
      }
      if (r.exceptionDetails) throw fail("failed", "page script error: " + ((r.exceptionDetails.exception && r.exceptionDetails.exception.description) || r.exceptionDetails.text));
      return { value: r.result ? r.result.value : null };
    }
    case "snapshot": {
      const t = await controlledTab(p.tab);
      const cur = SARK_POLICY.checkUrl(t.url || t.pendingUrl || "", c.deny);
      if (cur) { await detach(t.id); throw fail("denied", "the tab is on a page sark may not use: " + cur); }
      return snapshot(t.id, !!p.gzip);
    }
    case "release": await detachAll(""); return {};
  }
  throw fail("unsupported", "unknown method " + method);
}

// ---------- compact snapshot ----------

// snapshot reads the accessibility tree here and sends only what the
// server's outline needs (snapshot.js), optionally gzipped. Shipping the raw
// tree of a heavy page (many MB) over a slow link timed out.
async function snapshot(tabId, gzip) {
  const t0 = Date.now();
  let page = { url: "", title: "", ready: "" };
  try {
    const r = await cmd(tabId, "Runtime.evaluate", { expression: "(" + self.SARK_PAGE_FNS.pageInfo + ").apply(null, [])", returnByValue: true });
    if (r && r.result && r.result.value) page = r.result.value;
  } catch (e) { /* the tree below still works */ }
  const tree = await cmd(tabId, "Accessibility.getFullAXTree", {});
  const t1 = Date.now();
  const pw = [];
  let doc = 0;
  try {
    const d = await cmd(tabId, "DOM.getDocument", { depth: 0 });
    doc = d.root.backendNodeId || 0;
    const q = await cmd(tabId, "DOM.querySelectorAll", { nodeId: d.root.nodeId, selector: "input[type=password]" });
    for (const id of (q.nodeIds || []).slice(0, SARK_SNAPSHOT.MAX_PW)) {
      try { const dn = await cmd(tabId, "DOM.describeNode", { nodeId: id }); pw.push(dn.node.backendNodeId); } catch (e) { /* gone */ }
    }
  } catch (e) { doc = 0; }
  const ct = SARK_SNAPSHOT.compact(tree.nodes || [], pw, doc);
  const json = JSON.stringify(ct);
  const stats = { raw_nodes: ct.total, nodes: ct.nodes.length, cut: !!ct.cut, json_chars: json.length, ax_ms: t1 - t0 };
  if (gzip && typeof CompressionStream === "function") {
    const data = await gzipBase64(json);
    stats.gzip_b64_chars = data.length;
    stats.ms = Date.now() - t0;
    return { page, enc: "gzip", data, stats };
  }
  stats.ms = Date.now() - t0;
  return { page, tree: ct, stats };
}

async function gzipBase64(text) {
  const stream = new Blob([text]).stream().pipeThrough(new CompressionStream("gzip"));
  const buf = new Uint8Array(await new Response(stream).arrayBuffer());
  let bin = "";
  for (let i = 0; i < buf.length; i += 0x8000) bin += String.fromCharCode.apply(null, buf.subarray(i, i + 0x8000));
  return btoa(bin);
}

// ---------- permission prompt ----------

function askPermission(p) {
  return new Promise(resolve => {
    const id = "sark-ask-" + Date.now() + "-" + Math.floor(Math.random() * 1e6);
    const chatTitle = String(p.chat_title || "a chat").slice(0, 120);
    const ms = Math.min(Math.max((p.timeout_sec || 120) * 1000, 10000), PROMPT_TIMEOUT_MS);
    const done = allowed => {
      const pr = prompts.get(id);
      if (!pr) return;
      clearTimeout(pr.timer);
      prompts.delete(id);
      chrome.notifications.clear(id);
      chrome.storage.session.set({ prompts: [...prompts].map(([k, v]) => ({ id: k, chatTitle: v.chatTitle })) });
      updateBadge();
      resolve({ allowed });
    };
    prompts.set(id, { resolve: done, chatTitle, timer: setTimeout(() => done(false), ms) });
    chrome.storage.session.set({ prompts: [...prompts].map(([k, v]) => ({ id: k, chatTitle: v.chatTitle })) });
    updateBadge();
    chrome.notifications.create(id, {
      type: "basic", iconUrl: "icons/icon128.png", priority: 2, requireInteraction: true,
      title: "sark wants to use this Chrome",
      message: "Chat: " + chatTitle + "\nIt works only in its own orange \"sark\" tab group.",
      buttons: [{ title: "Allow" }, { title: "Deny" }]
    }, () => void chrome.runtime.lastError);
  });
}

function answerPrompt(id, allowed) {
  const p = prompts.get(id);
  if (p) p.resolve(allowed);
}

chrome.notifications.onButtonClicked.addListener((id, idx) => answerPrompt(id, idx === 0));
chrome.notifications.onClosed.addListener((id, byUser) => { if (byUser) answerPrompt(id, false); });

// ---------- browser events ----------

chrome.debugger.onDetach.addListener((src, reason) => {
  if (!src.tabId || !attached.has(src.tabId)) return;
  markDetached(src.tabId);
  updateBadge();
  if (reason === "canceled_by_user") { // the user closed Chrome's "sark is debugging" bar
    stoppedAt = Date.now();
    detachAll("canceled_by_user");
  }
});

chrome.debugger.onEvent.addListener((src, method, params) => {
  // A JavaScript dialog freezes the page: accept alerts, refuse confirm/prompt.
  if (method === "Page.javascriptDialogOpening" && attached.has(src.tabId)) {
    const accept = params.type === "alert" || params.type === "beforeunload";
    chrome.debugger.sendCommand(src, "Page.handleJavaScriptDialog", { accept }).catch(() => {});
    emit("dialog", { tab: String(src.tabId), type: params.type, message: String(params.message || "").slice(0, 300), accepted: accept });
  }
});

chrome.tabs.onRemoved.addListener(tabId => {
  if (!attached.has(tabId)) return; // other tabs are none of the server's business
  markDetached(tabId);
  emit("tab.closed", { tab: String(tabId) });
  updateBadge();
});

chrome.tabs.onUpdated.addListener(async (tabId, change, tab) => {
  if (!attached.has(tabId)) return;
  const c = await getCfg();
  if (change.url) {
    const why = SARK_POLICY.checkUrl(change.url, c.deny);
    if (why) { await detach(tabId); emit("tab.blocked", { tab: String(tabId), reason: why }); return; }
  }
  if (change.groupId !== undefined) {
    const g = await groupId();
    if (change.groupId !== g) { await detach(tabId); emit("tab.released", { tab: String(tabId) }); }
  }
});

chrome.tabs.onCreated.addListener(async tab => {
  // pages sark opens (target=_blank, window.open) stay in the sark group
  if (!tab.openerTabId || !attached.has(tab.openerTabId)) return;
  const g = await groupId();
  if (g >= 0 && tab.groupId !== g) { try { await chrome.tabs.group({ tabIds: [tab.id], groupId: g }); } catch (e) { /* other window */ } }
});

// ---------- popup messages ----------

chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  (async () => {
    switch (msg && msg.type) {
      case "pair": {
        let url;
        try { url = new URL(String(msg.panelUrl || "").trim()); } catch (e) { return { ok: false, error: "enter the panel address, e.g. https://sark.example.com:8686" }; }
        if (url.protocol !== "http:" && url.protocol !== "https:") return { ok: false, error: "the panel address must start with http:// or https://" };
        const panelUrl = url.origin + url.pathname.replace(/\/+$/, "");
        await detachAll("");
        await setCfg({ panelUrl, token: "", deviceId: 0, lastError: "" });
        const res = new Promise(resolve => { pairWaiter = resolve; setTimeout(() => { if (pairWaiter === resolve) { pairWaiter = null; resolve({ ok: false, error: "no answer from the panel" }); } }, 20000); });
        backoff = 1000;
        await connect({ code: String(msg.code || ""), name: String(msg.name || "").slice(0, 60) });
        return res;
      }
      case "unpair":
        noReconnect = true;
        await detachAll("unpaired");
        if (ws) { try { ws.close(); } catch (e) { /* ignore */ } }
        await setCfg({ token: "", deviceId: 0 });
        await setStatus("unpaired", "");
        return { ok: true };
      case "reconnect":
        noReconnect = false; backoff = 1000;
        await connect();
        return { ok: true };
      case "stop":
        stoppedAt = Date.now();
        await detachAll("stop_button");
        return { ok: true };
      case "setEnabled":
        await setCfg({ enabled: !!msg.enabled });
        if (!msg.enabled) { stoppedAt = Date.now(); await detachAll("disabled"); }
        emit("state", await stateNow());
        updateBadge();
        return { ok: true };
      case "shareTab": {
        const c = await getCfg();
        if (!c.enabled) return { ok: false, error: "turn on \"Allow sark on this PC\" first" };
        const [tab] = await chrome.tabs.query({ active: true, lastFocusedWindow: true });
        if (!tab) return { ok: false, error: "no active tab" };
        const why = SARK_POLICY.checkUrl(tab.url || "", c.deny);
        if (why) return { ok: false, error: why };
        await addToGroup(tab.id);
        emit("tab.shared", { tab: String(tab.id), url: tab.url, title: tab.title });
        return { ok: true, title: tab.title };
      }
      case "answer":
        answerPrompt(msg.id, !!msg.allowed);
        return { ok: true };
      case "status": {
        const c = await getCfg();
        await restored;
        const s = await chrome.storage.session.get({ prompts: [], lastCall: "", lastCallMs: 0, lastCallAt: 0, lastCallError: "" });
        return { ...c, token: undefined, paired: !!c.token, controlling: attached.size, prompts: s.prompts, version: VERSION,
          lastCall: s.lastCall, lastCallMs: s.lastCallMs, lastCallAt: s.lastCallAt, lastCallError: s.lastCallError, queued: outbox.length,
          connected: !!(ws && ws.readyState === WebSocket.OPEN) && c.status === "connected" };
      }
    }
    return { ok: false, error: "unknown message" };
  })().then(reply, e => reply({ ok: false, error: String(e.message || e) }));
  return true; // async reply
});

// ---------- start ----------

// Alarm fallback: if the socket dropped while the worker slept, reconnect.
chrome.alarms.create("sark-keepalive", { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener(async a => {
  if (a.name !== "sark-keepalive") return;
  const c = await getCfg();
  if (c.token && !noReconnect && (!ws || ws.readyState > WebSocket.OPEN)) connect();
});
chrome.runtime.onStartup.addListener(() => connect());
chrome.runtime.onInstalled.addListener(() => connect());
connect();
updateBadge();
