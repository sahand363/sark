"use strict";
const $ = s => document.querySelector(s);
const show = (el, on) => el.classList.toggle("hidden", !on);
const ask = msg => chrome.runtime.sendMessage(msg);

async function defaultName() {
  const p = await chrome.runtime.getPlatformInfo().catch(() => ({ os: "" }));
  return { win: "Windows PC", mac: "Mac", linux: "Linux PC", cros: "Chromebook" }[p.os] || "My PC";
}

function setError(t) { $("#err").textContent = t || ""; show($("#err"), !!t); }

async function render() {
  const s = await ask({ type: "status" });
  $("#ver").textContent = "v" + s.version;
  const dot = $("#dot");
  dot.className = "dot " + (s.connected ? "on" : s.paired ? (s.status === "connecting" ? "wait" : "err") : "");
  const st = {
    connected: "Connected" + (s.enabled ? "" : " — but switched off on this PC"),
    connecting: "Connecting…", offline: "Not connected — retrying in the background", error: "Connection problem",
    unpaired: "Not paired yet",
  };
  $("#status").textContent = s.paired ? (st[s.status] || s.status) : "Not paired yet";
  setError(s.lastError);
  show($("#pairForm"), !s.paired);
  show($("#paired"), s.paired);
  if (!s.paired) {
    const f = $("#pairForm");
    if (!f.panel.value) f.panel.value = s.panelUrl || "";
    if (!f.name.value) f.name.value = s.deviceName || await defaultName();
  } else {
    $("#devName").textContent = s.deviceName || "?";
    $("#panel").textContent = s.panelUrl;
    $("#panel").title = s.panelUrl;
    show($("#plain"), s.panelUrl.startsWith("http:") && !/^http:\/\/(127\.0\.0\.1|localhost)[:/]/.test(s.panelUrl + "/"));
    $("#enabled").checked = !!s.enabled;
    $("#stop").disabled = !s.controlling;
    $("#share").disabled = !s.enabled;
    const diag = [];
    if (s.lastCall) diag.push(`Last call: ${s.lastCall} ${(s.lastCallMs / 1000).toFixed(1)} s, ${new Date(s.lastCallAt).toLocaleTimeString()}`);
    if (s.lastCallError) diag.push("Last error: " + s.lastCallError);
    if (s.queued) diag.push(`${s.queued} answer(s) waiting to be resent`);
    $("#diag").textContent = diag.join(" · ");
    show($("#diag"), diag.length > 0);
    $("#controlling").textContent = s.controlling ? `sark is controlling ${s.controlling} tab${s.controlling > 1 ? "s" : ""} right now.` : "sark is not controlling any tab right now.";
  }
  const box = $("#prompts");
  box.replaceChildren();
  for (const p of s.prompts || []) {
    const div = document.createElement("div");
    div.className = "prompt";
    const t = document.createElement("div");
    t.textContent = `sark wants to use this Chrome for the chat “${p.chatTitle}”.`;
    const btns = document.createElement("div");
    btns.className = "buttons";
    for (const [label, allowed, cls] of [["Allow", true, "primary"], ["Deny", false, ""]]) {
      const b = document.createElement("button");
      b.textContent = label; if (cls) b.className = cls;
      b.dataset.answer = allowed ? "allow" : "deny";
      b.addEventListener("click", async () => { await ask({ type: "answer", id: p.id, allowed }); render(); });
      btns.append(b);
    }
    div.append(t, btns);
    box.append(div);
  }
  show(box, (s.prompts || []).length > 0);
}

$("#pairForm").addEventListener("submit", async e => {
  e.preventDefault();
  const f = e.target, btn = f.querySelector("button");
  btn.disabled = true; btn.textContent = "Pairing…"; setError("");
  const r = await ask({ type: "pair", panelUrl: f.panel.value, code: f.code.value, name: f.name.value });
  btn.disabled = false; btn.textContent = "Pair";
  if (!r.ok) setError(r.error); else f.code.value = "";
  setTimeout(render, 300);
});
$("#enabled").addEventListener("change", async e => { await ask({ type: "setEnabled", enabled: e.target.checked }); render(); });
$("#stop").addEventListener("click", async () => { await ask({ type: "stop" }); render(); });
$("#share").addEventListener("click", async () => {
  const r = await ask({ type: "shareTab" });
  if (!r.ok) setError(r.error); else $("#controlling").textContent = `“${r.title}” is now in the sark group.`;
});
$("#reconnect").addEventListener("click", async () => { await ask({ type: "reconnect" }); setTimeout(render, 800); });
$("#unpair").addEventListener("click", async () => {
  if (!confirm("Unpair this PC? sark will not be able to use this Chrome until you pair it again.")) return;
  await ask({ type: "unpair" }); render();
});
chrome.storage.onChanged.addListener(() => render());
render();
