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
  // money shows a USD amount the way the user chose (Settings > General):
  // display "toman" (default; USD when the rate is unknown), "usd", "both",
  // or "tokens" (no cost at all → "").
  function money(v, o = {}) {
    const d = o.display || "toman";
    if (d === "tokens") return "";
    if (d === "usd" || !(o.rate > 0)) return usd(v);
    if (d === "both") return usd(v) + " · " + toman(v, o.rate);
    return toman(v, o.rate);
  }
  // sm: stored message {input_tokens, output_tokens, cost, turn_usage?};
  // o: {rate (Toman per $; 0 = unknown), priced (false = model price
  // unknown), display}. With turn_usage the line is the sum of every request
  // of the turn ("3 requests · in … · out …").
  function costLine(sm, o = {}) {
    const t = sm.turn_usage;
    const src = t ? { input_tokens: t.input, output_tokens: t.output, cost: t.cost } : sm;
    const parts = [];
    if (t && t.requests > 1) parts.push(`${t.requests} requests`);
    parts.push(`in ${n(src.input_tokens)}`, `out ${n(src.output_tokens)}`);
    if (t && t.cached) parts.push(`${n(t.cached)} cached`);
    const known = !!src.cost || o.priced !== false;
    if (known && (src.cost || 0) > 0) {
      const m = money(src.cost, o);
      if (m) parts.push(m);
    }
    return parts.join(" · ");
  }
  const api = { costLine, usd, toman, money };
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.sarkCost = api;
})(typeof window !== "undefined" ? window : globalThis);
