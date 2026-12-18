// node web/costline_test.js — tests the reply cost line (run by go test too).
const assert = require("assert");
const { costLine } = require("./static/costline.js");
const eq = (a, b) => assert.strictEqual(a, b);
eq(costLine({ input_tokens: 1234, output_tokens: 210, cost: 0.0004 }, { rate: 295000 }), "in 1,234 · out 210 · $0.0004 · 118 Toman");
eq(costLine({ input_tokens: 1234, output_tokens: 210, cost: 0.0004 }, { rate: 0 }), "in 1,234 · out 210 · $0.0004");
eq(costLine({ input_tokens: 27000, output_tokens: 12, cost: 0 }, { rate: 295000, priced: false }), "in 27,000 · out 12");
eq(costLine({ input_tokens: 900, output_tokens: 40, cost: 0.0123 }, { rate: 100000 }), "in 900 · out 40 · $0.0123 · 1,230 Toman");
eq(costLine({ input_tokens: 5, output_tokens: 1, cost: 0.000001 }, { rate: 100000 }), "in 5 · out 1 · $0.000001 · 0.1 Toman");
eq(costLine({ input_tokens: 1e6, output_tokens: 1e5, cost: 3.5 }, { rate: 100000 }), "in 1,000,000 · out 100,000 · $3.50 · 350,000 Toman");
console.log("costline ok");
