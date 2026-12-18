// node web/costline_test.js — tests the reply cost line (run by go test too).
const assert = require("assert");
const { costLine, money } = require("./static/costline.js");
const eq = (a, b) => assert.strictEqual(a, b);
const both = { display: "both" };
eq(costLine({ input_tokens: 1234, output_tokens: 210, cost: 0.0004 }, { rate: 295000, ...both }), "in 1,234 · out 210 · $0.0004 · 118 Toman");
eq(costLine({ input_tokens: 1234, output_tokens: 210, cost: 0.0004 }, { rate: 295000 }), "in 1,234 · out 210 · 118 Toman"); // default: Toman only
eq(costLine({ input_tokens: 1234, output_tokens: 210, cost: 0.0004 }, { rate: 0 }), "in 1,234 · out 210 · $0.0004"); // no rate: USD
eq(costLine({ input_tokens: 1234, output_tokens: 210, cost: 0.0004 }, { rate: 295000, display: "usd" }), "in 1,234 · out 210 · $0.0004");
eq(costLine({ input_tokens: 1234, output_tokens: 210, cost: 0.0004 }, { rate: 295000, display: "tokens" }), "in 1,234 · out 210");
eq(costLine({ input_tokens: 27000, output_tokens: 12, cost: 0 }, { rate: 295000, priced: false }), "in 27,000 · out 12");
eq(costLine({ input_tokens: 900, output_tokens: 40, cost: 0.0123 }, { rate: 100000, ...both }), "in 900 · out 40 · $0.0123 · 1,230 Toman");
eq(costLine({ input_tokens: 5, output_tokens: 1, cost: 0.000001 }, { rate: 100000, ...both }), "in 5 · out 1 · $0.000001 · 0.1 Toman");
eq(costLine({ input_tokens: 1e6, output_tokens: 1e5, cost: 3.5 }, { rate: 100000, ...both }), "in 1,000,000 · out 100,000 · $3.50 · 350,000 Toman");
// a turn: the line is the sum of every request
eq(costLine({ input_tokens: 10, output_tokens: 1, cost: 0, turn_usage: { requests: 3, input: 3500, output: 110, cached: 0, cost: 0.002 } }, { rate: 100000 }), "3 requests · in 3,500 · out 110 · 200 Toman");
eq(money(0.0092, { rate: 100000, display: "both" }), "$0.0092 · 920 Toman");
eq(money(0.0092, { display: "tokens" }), "");
console.log("costline ok");
