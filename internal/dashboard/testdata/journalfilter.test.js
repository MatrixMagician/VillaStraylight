// Run by TestJournalFilterJS via `node --test`; skipped when node is absent.
const test = require("node:test");
const assert = require("node:assert");
const { filterLines, unitsOf } = require("../assets/journalfilter.js");

const view = { available: true, lines: [
  { at: "10:00:00", unit: "villa-llama", message: "model loaded", priority: 6 },
  { at: "10:00:01", unit: "villa-openwebui", message: "GET /sw.js 404", priority: 4 },
  { at: "10:00:02", unit: "villa-llama", message: "CUDA Error out of memory", priority: 3 },
  { at: "10:00:03", unit: "villa-searxng", message: "no priority recorded", priority: -1 },
]};
const msgs = (f) => filterLines(view.lines, f).map((l) => l.message);

test("no criteria keeps every line", () => {
  assert.strictEqual(msgs({}).length, 4);
  assert.strictEqual(msgs(undefined).length, 4);
});
test("unit keeps only that unit", () => {
  assert.deepStrictEqual(msgs({ unit: "villa-llama" }), ["model loaded", "CUDA Error out of memory"]);
});
test("priority keeps the level and worse; unknown priority drops under a narrowed level", () => {
  assert.deepStrictEqual(msgs({ maxPriority: 4 }), ["GET /sw.js 404", "CUDA Error out of memory"]);
  assert.deepStrictEqual(msgs({ maxPriority: 3 }), ["CUDA Error out of memory"]);
  assert.strictEqual(msgs({ maxPriority: 7 }).length, 4);
});
test("text is a case-insensitive substring of message or unit", () => {
  assert.deepStrictEqual(msgs({ text: "cuda" }), ["CUDA Error out of memory"]);
  assert.deepStrictEqual(msgs({ text: "SEARXNG" }), ["no priority recorded"]);
  assert.strictEqual(msgs({ text: "  " }).length, 4);
});
test("criteria combine with AND", () => {
  assert.deepStrictEqual(msgs({ unit: "villa-llama", maxPriority: 3, text: "memory" }), ["CUDA Error out of memory"]);
  assert.deepStrictEqual(msgs({ unit: "villa-openwebui", maxPriority: 3 }), []);
});
test("unitsOf is distinct and sorted", () => {
  assert.deepStrictEqual(unitsOf(view.lines), ["villa-llama", "villa-openwebui", "villa-searxng"]);
});
