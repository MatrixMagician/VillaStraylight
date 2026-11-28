// Run by TestRailJS via `node --test`; skipped when node is absent.
const test = require("node:test");
const assert = require("node:assert");
const { rowView, readyLabel } = require("../assets/rail.js");

const GiB = 1 << 30;
const row = (o) => Object.assign({
  model: "m", unit: "villa-llama.service", primary: false, state: "active",
  ready: true, ready_known: true, available: true, generating: false, activity_known: true,
  gen_tokens_per_sec: 0, prompt_tokens_per_sec: 0, active_slots: 0, slots_known: true,
  footprint_bytes: 9 * GiB, footprint_known: true,
}, o);

test("a generating row shows its live rate", () => {
  const v = rowView(row({ generating: true, gen_tokens_per_sec: 52.25, active_slots: 1 }));
  assert.strictEqual(v.dot, "ready");
  assert.strictEqual(v.status, "generating");
  assert.strictEqual(v.rate, "52.3 tok/s");
});

test("an idle row has no rate, so the stale gauge never reads as live", () => {
  const v = rowView(row({ gen_tokens_per_sec: 31 }));
  assert.strictEqual(v.status, "idle");
  assert.strictEqual(v.rate, "");
});

test("an unreachable row is Unknown, never 0 tok/s", () => {
  const v = rowView(row({
    ready: false, ready_known: false, available: false, activity_known: false, slots_known: false,
    footprint_bytes: 0, footprint_known: false,
  }));
  assert.strictEqual(v.dot, "unknown");
  assert.strictEqual(v.status, "Unknown");
  assert.strictEqual(v.rate, "Unknown");
  assert.strictEqual(v.footprint, "Unknown");
  assert.ok(!/0(\.0)? tok\/s/.test(JSON.stringify(v)), "no zero rate anywhere in the view");
});

test("a footprint that could not be sized is Unknown, not 0 GiB", () => {
  assert.strictEqual(rowView(row({ footprint_known: false, footprint_bytes: 0 })).footprint, "Unknown");
  assert.strictEqual(rowView(row()).footprint, "9.0 GiB");
});

test("a unit that answered 503 is loading, a stopped one is down", () => {
  const loading = rowView(row({ ready: false, available: false, activity_known: false }));
  assert.strictEqual(loading.dot, "warn");
  assert.strictEqual(loading.status, "loading");
  const stopped = rowView(row({ state: "inactive", ready: false, ready_known: false, available: false, activity_known: false }));
  assert.strictEqual(stopped.dot, "down");
  assert.strictEqual(stopped.status, "inactive");
});

test("ready but activity unreadable says so instead of claiming idle", () => {
  const v = rowView(row({ activity_known: false, slots_known: false }));
  assert.strictEqual(v.status, "activity unknown");
  assert.strictEqual(v.rate, "");
});

test("the heading counts ready rows and leaves an unknown one unready", () => {
  const models = [row({}), row({ generating: true }), row({ ready: false, ready_known: false })];
  assert.strictEqual(readyLabel(models), "2 / 3 ready");
  assert.strictEqual(readyLabel([]), "");
  assert.strictEqual(readyLabel(undefined), "");
});

const { admitView, changeText } = require("../assets/rail.js");

test("a model Admit would accept can be added and shows the room it leaves", () => {
  const v = admitView({ admit: { verdict: "fits", left_bytes: 12.34 * GiB } });
  assert.strictEqual(v.canAdd, true);
  assert.strictEqual(v.button, "Add");
  assert.strictEqual(v.note, "Fits beside the resident set, 12.3 GiB left");
});

test("a refused model cannot be added and says why, remediation first", () => {
  const v = admitView({ admit: { verdict: "refused", reason: "exceeds_envelope", remediation: "pick a smaller quant" } });
  assert.strictEqual(v.canAdd, false);
  assert.strictEqual(v.button, "Won't fit");
  assert.strictEqual(v.note, "pick a smaller quant");
  assert.strictEqual(admitView({ admit: { verdict: "refused", reason: "exceeds_envelope" } }).note, "exceeds_envelope");
});

test("an unsized model or an old server without admit is never claimed to fit", () => {
  for (const m of [{}, { admit: { verdict: "unknown" } }, { admit: null }]) {
    const v = admitView(m);
    assert.strictEqual(v.canAdd, false);
    assert.strictEqual(v.note, "Fit unknown");
    assert.ok(!/fits/i.test(v.note));
  }
});

test("a resident model has no add control", () => {
  const v = admitView({ admit: { verdict: "resident" } });
  assert.strictEqual(v.canAdd, false);
  assert.strictEqual(v.button, "Resident");
});

test("a change result reads as its outcome, with the reason on a refusal", () => {
  assert.strictEqual(changeText({ outcome: "added", model: "m", port: 8081 }), "Added m on port 8081");
  assert.strictEqual(changeText({ outcome: "removed", model: "m" }), "Removed m");
  assert.strictEqual(changeText({ outcome: "no_op", model: "m" }), "m is already resident");
  assert.strictEqual(changeText({ outcome: "refused", model: "m", reason: "refused m (x) — y" }), "refused m (x) — y");
  assert.strictEqual(changeText({ outcome: "added", model: "m", port: 8082, notes: "warning: lagging" }),
    "Added m on port 8082. warning: lagging");
  assert.strictEqual(changeText(null), "The dashboard did not answer; nothing is known to have changed.");
  assert.strictEqual(changeText({ outcome: "failed" }), "The change failed.");
});

test("mid-stream with no completed window yet is measuring, never 0.0 tok/s", () => {
  // llama.cpp's predicted_tokens_seconds gauge stays 0 until a request completes,
  // so a generating unit reading 0 has no rate yet, not a zero rate.
  const v = rowView(row({ generating: true, gen_tokens_per_sec: 0, active_slots: 1 }));
  assert.strictEqual(v.status, "generating");
  assert.strictEqual(v.rate, "measuring");
});

test("a known draft acceptance reads as a percentage, idle or generating", () => {
  const idle = rowView(row({ draft_acceptance: 0.17590822179732313, draft_acceptance_known: true }));
  assert.strictEqual(idle.draft, "draft 17.6%");
  const live = rowView(row({ generating: true, gen_tokens_per_sec: 40, draft_acceptance: 0.8, draft_acceptance_known: true }));
  assert.strictEqual(live.draft, "draft 80.0%");
});

test("an unknown draft acceptance is Unknown, never 0%", () => {
  // Speculation off, nothing drafted yet, or an unread unit: the number is not a reading.
  const v = rowView(row({ draft_acceptance: 0, draft_acceptance_known: false }));
  assert.strictEqual(v.draft, "draft Unknown");
  assert.ok(!/0(\.0)?%/.test(v.draft));
  const unreachable = rowView(row({ ready: false, ready_known: false, available: false, activity_known: false }));
  assert.strictEqual(unreachable.draft, "draft Unknown");
});

test("a measured 0% stays a 0%, distinct from Unknown", () => {
  assert.strictEqual(rowView(row({ draft_acceptance: 0, draft_acceptance_known: true })).draft, "draft 0.0%");
});

test("a stopped or still-loading unit claims no draft figure", () => {
  assert.strictEqual(rowView(row({ state: "inactive", ready: false, ready_known: false })).draft, "");
  assert.strictEqual(rowView(row({ ready: false })).draft, "");
});
