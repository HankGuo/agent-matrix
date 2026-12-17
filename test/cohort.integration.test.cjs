"use strict";
const {test} = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs"), os = require("node:os"), path = require("node:path");
const {spawnSync} = require("node:child_process");
const engine = require("../web/cohort.js");

function suite(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "cohort-"));
  t.after(() => fs.rmSync(dir, {recursive:true,force:true}));
  return (data, xml = false) => {
    const paths = data.map((text,i) => {
      const file = path.join(dir,"private-"+i);
      fs.writeFileSync(file, text);
      return file;
    });
    if (xml) paths.push("--junit");
    return spawnSync(process.execPath,[path.resolve(__dirname,"../review-cohort.cjs"),...paths],{cwd:dir,encoding:"utf8"});
  };
}

test("CLI gate reads split OTLP records, a local plan; returns deterministic JSON/JUnit", t => {
  const run = suite(t);
  const data = engine.sample();
  const spans = JSON.parse(data[1]).resourceSpans[0].scopeSpans[0].spans;
  data[1] = spans.map(span => JSON.stringify({resourceSpans:[{scopeSpans:[{spans:[span]}]}]})).join("\n");
  const expected = engine.review(engine.load(...data));
  const result = run(data);
  assert.equal(result.status,2);
  assert.equal(result.stderr,"");
  assert.deepEqual(JSON.parse(result.stdout),expected);
  assert.equal(run(data,true).stdout,engine.junit(expected));
  const p = JSON.parse(data[2]);
  p.synthetic = false;
  p.cases[1].trials[2].after = true;
  data[2] = JSON.stringify(p);
  assert.equal(run(data).status,0);
  assert.match(run(data,true).stdout,/tests="4" failures="0"/);
  p.synthetic = true;
  data[2] = JSON.stringify(p);
  assert.equal(run(data).status,2);
  assert.match(run(data,true).stdout,/name="real-inputs"/);
});

test("CLI errors fail closed without raw input, parser detail or local paths", t => {
  const run = suite(t);
  for (const invalid of [["private!",...engine.sample().slice(1)], engine.sample().slice(1),
    ...["private!", "x".repeat(engine.maxPlan+1)].map(s => [...engine.sample().slice(0,2),s])]) {
    const result = run(invalid,true);
    assert.equal(result.status,1);
    assert.equal(result.stdout,"");
    assert.doesNotMatch(result.stderr,/private|SyntaxError|tmp\/|traceId/);
  }
});

test("a real CLI review blocks a missing trace in an otherwise passing candidate", t => {
  const run = suite(t);
  const data = engine.sample();
  const plan = JSON.parse(data[2]);
  plan.synthetic = false;
  const pair = plan.cases[1].trials[2];
  pair.after = true;
  data[2] = JSON.stringify(plan);
  const candidate = JSON.parse(data[1]);
  const scope = candidate.resourceSpans[0].scopeSpans[0];
  scope.spans = scope.spans.filter(span => span.traceId !== pair.b);
  data[1] = JSON.stringify(candidate);
  const result = run(data);
  assert.equal(result.status, 2);
  const report = JSON.parse(result.stdout);
  assert.equal(report.decision, "review");
  assert.equal(report.candidate.missing, 1);
  assert.ok(report.cases[1].reasons.includes("missing"));
  const junit = run(data, true);
  assert.equal(junit.status, 2);
  assert.match(junit.stdout, /missing/);
});
