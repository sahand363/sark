// sark extension policy: what the server may ask this Chrome to do.
// Pure functions (no chrome.* calls) so they can be tested with node.
// ALLOWED_METHODS must match internal/browser/policy.go (a Go test checks).
(function (root) {
  const ALLOWED_METHODS = [
    "Accessibility.enable", "Accessibility.getFullAXTree",
    "DOM.enable", "DOM.getDocument", "DOM.querySelectorAll", "DOM.describeNode",
    "DOM.getBoxModel", "DOM.getContentQuads", "DOM.scrollIntoViewIfNeeded", "DOM.focus",
    "DOM.resolveNode", "Runtime.releaseObject",
    "Input.dispatchMouseEvent", "Input.dispatchKeyEvent", "Input.insertText",
    "Page.enable", "Page.navigate", "Page.reload", "Page.stopLoading",
    "Page.getNavigationHistory", "Page.navigateToHistoryEntry", "Page.captureScreenshot",
    "Page.getLayoutMetrics", "Page.bringToFront", "Page.handleJavaScriptDialog"
  ];
  const allowed = new Set(ALLOWED_METHODS);

  // hostOf returns the lowercase ASCII (punycode) host of a URL, or "".
  function hostOf(url) {
    try { return new URL(url).hostname.toLowerCase().replace(/\.$/, ""); } catch (e) { return ""; }
  }

  // normDomain turns a deny-list entry ("*.Example.com", "ایران") into ASCII.
  function normDomain(d) {
    d = String(d || "").trim().toLowerCase().replace(/^\*\./, "").replace(/^\.+|\.+$/g, "");
    if (!d || /[\s\/:\\"'@]/.test(d)) return "";
    try { return new URL("http://" + d + "/").hostname.replace(/\.$/, ""); } catch (e) { return ""; }
  }

  function denied(host, deny) {
    host = String(host || "").toLowerCase().replace(/^\[|\]$/g, "").replace(/\.+$/, "");
    if (!host) return false;
    for (const d of deny || []) {
      const n = normDomain(d);
      if (n && (host === n || host.endsWith("." + n))) return true;
    }
    return false;
  }

  // checkUrl returns null when sark may be on url, else the reason.
  function checkUrl(url, deny) {
    url = String(url || "").trim();
    if (url === "" || url === "about:blank") return null;
    let u;
    try { u = new URL(url); } catch (e) { return "bad URL"; }
    if (u.protocol !== "http:" && u.protocol !== "https:") return "sark may only use http:// and https:// pages (not " + u.protocol + ")";
    if (denied(u.hostname, deny)) return u.hostname + " is on the blocked sites list";
    return null;
  }

  root.SARK_POLICY = { ALLOWED_METHODS, methodAllowed: m => allowed.has(m), hostOf, normDomain, denied, checkUrl };
})(typeof self !== "undefined" ? self : globalThis);
