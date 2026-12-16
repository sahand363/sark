// node extension/test/policy.test.js
"use strict";
globalThis.self = globalThis;
require("../policy.js");
require("../page-fns.js");
require("../snapshot.js");
const assert = require("assert");
const P = self.SARK_POLICY;
const deny = ["mail.google.com", "bank.ir", "ایران", "*.Example.org"];
const cases = [
  ["https://example.com", null], ["about:blank", null], ["", null],
  ["chrome://settings", "x"], ["chrome-extension://abc/popup.html", "x"], ["file:///C:/x", "x"],
  ["javascript:alert(1)", "x"], ["data:text/html,hi", "x"], ["view-source:https://a.com", "x"],
  ["https://mail.google.com/mail", "x"], ["https://MAIL.GOOGLE.COM.", "x"], ["https://www.bank.ir/", "x"],
  ["https://notbank.ir", null], ["https://xn--mgba3a4f16a/", "x"], ["https://a.example.org", "x"], ["https://example.org", "x"],
];
for (const [u, want] of cases) {
  const got = P.checkUrl(u, deny);
  assert.strictEqual(got === null, want === null, u + " -> " + got);
}
assert(P.methodAllowed("DOM.focus"));
for (const m of ["Network.getCookies", "Network.getAllCookies", "Storage.getCookies", "Runtime.evaluate", "Runtime.callFunctionOn", "Page.setDownloadBehavior", "Target.createTarget", "Debugger.enable", "Fetch.enable"]) {
  assert(!P.methodAllowed(m), m + " must not be allowed");
}
for (const [name, src] of Object.entries(self.SARK_PAGE_FNS)) {
  assert.strictEqual(typeof new Function("return (" + src + ")")(), "function", name);
}
{
  const S = self.SARK_SNAPSHOT;
  const nodes = [
    { nodeId: "1", role: { value: "RootWebArea" }, childIds: ["2", "3"] },
    { nodeId: "2", parentId: "1", role: { value: "textbox" }, name: { value: "Pass", sources: [{ type: "x" }] }, value: { value: "hunter2" }, backendDOMNodeId: 9 },
    { nodeId: "3", parentId: "1", role: { value: "StaticText" }, name: { value: "hi" }, childIds: ["4"] },
    { nodeId: "4", parentId: "3", role: { value: "InlineTextBox" }, name: { value: "hi" } }
  ];
  const ct = S.compact(nodes, [9], 1);
  const js = JSON.stringify(ct);
  assert(!js.includes("hunter2") && !js.includes("sources"), "compact keeps secrets or sources: " + js);
  assert.strictEqual(ct.nodes.length, 3);
  assert.strictEqual(S.utf8Len("aé€😀"), 1 + 2 + 3 + 4);
}
console.log("policy ok:", cases.length, "urls,", P.ALLOWED_METHODS.length, "methods,", Object.keys(self.SARK_PAGE_FNS).length, "page functions");
