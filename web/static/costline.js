// The tokens/cost line under each assistant reply ("in 1,234 · out 210 ·
// $0.0004 · 118 Toman"). Shared by the panel and web/costline_test.js.
(function (root) {
  const n = v => Math.round(v || 0).toLocaleString("en-US");
  function usd(v) {
    if (!v) return "$0";
    if (v >= 1) return "$" + v.toFixed(2);
    if (v >= 0.01) return "$" + v.toFixed(4);
    return "$" + String(+v.toPrecision(2));
  }
  function toman(usdV, rate) {
    const t = usdV * rate;
    if (t >= 10) return n(t) + " Toman";
    return String(+t.toPrecision(2)) + " Toman";
  }
  // sm: stored message {input_tokens, output_tokens, cost}; o: {rate (Toman
  // per $; 0 = unknown), priced (false = model price unknown)}
  function costLine(sm, o = {}) {
    const parts = [`in ${n(sm.input_tokens)}`, `out ${n(sm.output_tokens)}`];
    const known = !!sm.cost || o.priced !== false;
    if (known && (sm.cost || 0) > 0) {
      parts.push(usd(sm.cost));
      if (o.rate > 0) parts.push(toman(sm.cost, o.rate));
    }
    return parts.join(" · ");
  }
  const api = { costLine, usd, toman };
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.sarkCost = api;
})(typeof window !== "undefined" ? window : globalThis);
