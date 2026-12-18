"use strict";
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const { spawnSync } = require("node:child_process");
const { parse, compare, maxBytes } = require("../web/run-engine.js");

const time = ms => String(1750000000000000000n + BigInt(ms) * 1000000n);
const id = n => n.toString(16).padStart(16, "0");
const span = (i, p, op, start, end, count, status = 0) => ({
  traceId: "ab".repeat(16), spanId: id(i), parentSpanId: p ? id(p) : "",
  name: "PRIVATE", startTimeUnixNano: time(start), endTimeUnixNano: time(end),
  status: { code: status, message: "PRIVATE" },
  attributes: [
    { key: "gen_ai.operation.name", value: { stringValue: op } },
    { key: "gen_ai.input.messages", value: { stringValue: "PRIVATE" } },
    ...(count || []).map((v, j) => ({ key: "gen_ai.usage." + ["input", "output"][j] + "_tokens", value: { intValue: v } })),
  ],
});
const pack = (...spans) => JSON.stringify({ resourceSpans: [{ scopeSpans: [{ spans }] }] });
const base = span(1, null, "invoke_agent", 0, 100, [490, 510]);
const child = span(2, 1, "chat", 2, 32, ["100", "0"]);
const clean = parse(pack(base, child))[0];
const receipt = (status, result) => JSON.stringify({
  schema: "agent-matrix.task-receipt.v1", created_at: 42, captured_at: 62, task_id: "PRIVATE",
  assignments: [{ assignment_id: "PRIVATE", agent_id: "PRIVATE", round: 1,
    status, created_at: 43, pull_recorded_at: 44, result_reported_at: result }],
});

test("wall time excludes overlap; nanoseconds and parent numbers survive shuffled input", () => {
  const x = { ...child, endTimeUnixNano: String(BigInt(time(32)) + 1n) };
  const [r] = parse(pack(x, span(3, 1, "execute_tool", 0, 99), base));
  assert.equal(r.wallMs, 100);
  assert.equal(r.rows[2].parent, 1);
  assert.equal(r.rows[2].depth, 1);
  assert.equal(r.rows[2].endMs, 32.000001);
  assert.equal(r.tokens, 100);
  assert.equal(r.rows[0].input, null);
});

test("an error is the earliest completion, not necessarily the first start", () => {
  const [r] = parse(pack(base, span(2, 1, "execute_tool", 0, 99, null, 2), span(3, 1, "chat", 3, 9, [5,6], 2)));
  assert.equal(r.errors, 2);
  assert.equal(r.firstError, 3);
  assert.deepEqual(compare(clean, r, 20).reasons, ["errors"]);
  assert.equal(r.rows[0].state, "unset");
});

test("missing token values never mean zero; malformed counters fail closed", () => {
  const [other] = parse(pack(base, child, span(4, 1, "chat", 40, 99, [0])));
  assert.equal(other.tokens, null);
  assert.equal(other.measured, 1);
  assert.deepEqual(compare(clean, other, 10).reasons, ["coverage"]);
  for (const value of [-1, "2.5", "NaN", 1e14, false, {}, null]) {
    assert.throws(() => parse(pack(span(1, null, "chat", 1, 9, [value, 0]))));
  }
});

test("files combine split traces but never merge different trace IDs or disclose free text", () => {
  const other = { ...base, traceId: "ca".repeat(16), attributes: [{ key: "gen_ai.operation.name", value: { stringValue: "PRIVATE" } }] };
  const runs = parse(pack(base) + "\n" + pack(other, child));
  assert.equal(runs.length, 2);
  assert.equal(runs[0].steps, 2);
  assert.equal(runs[1].rows[0].op, "other");
  assert.doesNotMatch(JSON.stringify(compare(...runs, 20)), /PRIVATE|abababab|cacacaca|1750000/);
});

test("cycle, duplicate, malformed ID, invalid status, backwards and oversized files are rejected", () => {
  assert.throws(() => parse(pack({ ...base, parentSpanId: child.spanId }, child)), /cycle/);
  assert.throws(() => parse(pack(base, base)), /duplicate/);
  assert.throws(() => parse(pack({ ...base, traceId: "0".repeat(32) })));
  assert.throws(() => parse(pack({ ...base, status: { code: 9 } })));
  assert.throws(() => parse(pack({ ...base, endTimeUnixNano: time(-1) })), /time/);
  assert.throws(() => parse(" ".repeat(maxBytes+1)), /limit/);
  assert.throws(() => parse("字".repeat(maxBytes/2)), /limit/);
  assert.throws(() => parse(pack(...Array.from({ length: 129 }, (_, i) => ({ ...base, traceId: id(i + 1).repeat(2) })))), /limit/);
});

test("a 4096-deep chain needs no recursion; missing parents require review", () => {
  const chain = Array.from({ length: 4096 }, (_, i) => ({ ...base, spanId: id(i+1), parentSpanId: i ? id(i) : "" })).reverse();
  assert.equal(parse(pack(...chain))[0].rows[4095].depth, 4095);
  assert.throws(() => parse(pack(...chain, child)), /limit/);
  assert.ok(compare(clean, parse(pack(child))[0], 20).reasons.includes("incomplete"));
});

test("threshold is inclusive; breakdown preserves repeated model calls", () => {
  const make = n => parse(pack({ ...base, endTimeUnixNano: time(n) }, child,
    span(3, 1, "chat", 32, 70, [n-100, 0])))[0];
  assert.equal(compare(clean, make(120), 20).decision, "within_observed_limits");
  const diff = compare(clean, make(121), 20);
  assert.deepEqual(diff.reasons, ["time", "tokens"]);
  assert.equal(diff.operations.find(o => o.op === "chat").candidate.count, 2);
  assert.throws(() => compare(clean, make(110), -1));
});

test("live receipts and exported snapshots stay separate from model performance", () => {
  const [a] = parse(receipt("delivered", null));
  const [b] = parse(receipt("done", 45));
  assert.equal(a.rows[0].state, "unconfirmed");
  assert.equal(a.partial, true);
  assert.equal(b.wallMs, 3000);
  assert.equal(b.tokens, null);
  assert.equal(b.rows[0].pullMs, 2000);
  assert.deepEqual(compare(a, b, 20).reasons, ["incomplete"]);
  assert.doesNotMatch(JSON.stringify(compare(a, b, 20)), /PRIVATE/);
  assert.throws(() => compare(clean, b, 20), /mixed/);
  assert.throws(() => parse(receipt("done", 42)));
  assert.throws(() => parse(receipt("delivered", 46)));
});

test("CLI: clean, review, multi-trace, invalid and no raw values on stderr", t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "matrix-cli-"));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const run = (...args) => spawnSync(process.execPath, [path.resolve(__dirname, "../compare-runs.cjs"), ...args], { cwd: dir, encoding: "utf8" });
  fs.writeFileSync(path.join(dir, "a"), pack(base, child));
  fs.writeFileSync(path.join(dir, "b"), pack(base, { ...child, status: { code: 2 } }));
  fs.writeFileSync(path.join(dir, "multi"), pack(base, { ...base, traceId: "dd".repeat(16) }));
  fs.writeFileSync(path.join(dir, "bad"), "PRIVATE");
  assert.equal(run("a","a").status, 0);
  const result = run("a","b");
  assert.equal(result.status, 2);
  assert.deepEqual(JSON.parse(result.stdout).reasons, ["errors"]);
  assert.doesNotMatch(result.stdout, /PRIVATE/);
  assert.equal(run("multi","multi").status, 1);
  assert.equal(run("multi","multi","20","1","2").status, 0);
  const bad = run("a","bad");
  assert.equal(bad.status, 1);
  assert.doesNotMatch(bad.stderr, /PRIVATE/);
  assert.equal(bad.stdout, "");
});

test("OpenInference alias on the same span is counted once, not as a duplicate call", () => {
  const {sample} = require("../web/cohort.js");
  const engine = require("../web/run-engine.js");
  const [raw] = sample(), exportValue = JSON.parse(raw);
  const spans = exportValue.resourceSpans[0].scopeSpans[0].spans;
  const model = spans.find(s => s.attributes.some(a => a.value.stringValue === "chat"));
  const original = engine.parse(raw)[0];
  model.attributes.push(
    {key:"openinference.span.kind", value:{stringValue:"LLM"}},
    {key:"llm.token_count.prompt", value:{intValue:"380"}},
    {key:"llm.token_count.completion", value:{intValue:"50"}},
    {key:"llm.token_count.total", value:{intValue:"430"}},
  );
  const dual = engine.parse(JSON.stringify(exportValue))[0];
  assert.equal(dual.calls, original.calls);
  assert.equal(dual.tokens, original.tokens);
  model.attributes.find(a=>a.key==="gen_ai.operation.name").value.stringValue = "execute_tool";
  assert.throws(() => engine.parse(JSON.stringify(exportValue)));
});
