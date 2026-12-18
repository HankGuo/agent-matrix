"use strict";
const {test} = require("node:test");
const assert = require("node:assert/strict");
const gate = require("../web/release-gate.js");
const {fixture, encode} = require("./locked-fixture.cjs");

const decide = options => {
  const {files, pin} = fixture(options);
  return gate.review(files, pin);
};
test("verified PASS does not reveal case IDs, registry revisions or trace IDs", async () => {
  const report = await decide({});
  assert.equal(report.status, "PASS");
  assert.deepEqual(report.issues, []);
  assert.equal(report.comparison.paired, 12);
  assert.doesNotMatch(JSON.stringify(report), /example-private|traceId|revision/);
});
test("a faster candidate still regresses on an independently graded critical try", async () => {
  const report = await decide({regression:true});
  assert.equal(report.status, "REGRESSION");
  assert.ok(report.comparison.cases[1].reasons.includes("lost"));
  assert.ok(report.comparison.candidate.p95 < report.comparison.baseline.p95);
});
test("removing a case slot from both exports and both statements cannot pass", async () => {
  const report = await decide({omit:true});
  assert.equal(report.status, "INCONCLUSIVE");
  assert.deepEqual(report.issues, ["incomplete-observations","required-model-spans-missing"]);
  assert.equal(report.comparison.paired, 11);
});
test("no recognized generation spans on either side cannot pass a model-required suite", async () => {
  const report = await decide({unidentified:true});
  assert.equal(report.status, "INCONCLUSIVE");
  assert.ok(report.issues.includes("required-model-spans-missing"));
  assert.equal(report.comparison.candidate.tokens, null);
});
test("unscored and demo evidence do not pass", async () => {
  assert.equal((await decide({unscored:true})).status, "INCONCLUSIVE");
  assert.deepEqual((await decide({mode:"demo"})).issues, ["demo"]);
});
test("trust pin is independent; policy edits and same-version comparisons do not pass", async () => {
  const {pin, files} = fixture();
  const lock = JSON.parse(files[0]);
  lock.policy.minimumPassPercent = 0;
  files[0] = encode(lock);
  assert.deepEqual((await gate.review(files,pin)).issues, ["suite-digest"]);
  lock.candidate = lock.baseline;
  files[0] = encode(lock);
  assert.deepEqual((await gate.review(files,await gate.hash(files[0]))).issues, ["same-version"]);
});
test("previous revision, wrong rubric, opposite-side statements and edited exports are rejected", async () => {
  let {pin, files} = fixture();
  for (const field of ["revision", "configSha256", "rubricSha256", "suiteSha256", "side"]) {
    ({pin, files} = fixture());
    const claim = JSON.parse(files[4]);
    claim[field] = "old";
    files[4] = encode(claim);
    assert.deepEqual((await gate.review(files,pin)).issues, ["evidence-binding"]);
  }
  ({pin, files} = fixture());
  files[3] = Buffer.concat([files[3],Buffer.from("\n")]);
  assert.deepEqual((await gate.review(files,pin)).issues, ["export-digest"]);
});
test("duplicate slot and undeclared slot are not silently ignored", async () => {
  const {pin, files} = fixture();
  const observation = JSON.parse(files[4]);
  observation.observations[1] = observation.observations[0];
  files[4] = encode(observation);
  assert.deepEqual((await gate.review(files,pin)).issues, ["evidence-unexpected-slot"]);
  observation.observations[1] = {...observation.observations[0],repeat:99};
  files[4] = encode(observation);
  assert.deepEqual((await gate.review(files,pin)).issues, ["evidence-unexpected-slot"]);
});

test("OpenInference candidate LLM spans are comparable to native GenAI without relaxing coverage", async () => {
  const native = await decide({});
  const mixed = await decide({openInference:true});
  assert.equal(mixed.status, "PASS");
  assert.deepEqual(mixed.comparison, native.comparison);
});
test("disagreement within a dual-labelled span is inconclusive rather than guessed", async () => {
  const conflict = await decide({openInference:true,dualConflict:true});
  assert.equal(conflict.status, "INCONCLUSIVE");
  assert.deepEqual(conflict.issues, ["otlp-unusable"]);
});
