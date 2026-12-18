#!/usr/bin/env node
// No external requests. No execution of test, prompt, or agent code.
"use strict";
const fs = require("node:fs");
const {maxBytes} = require("./web/run-engine.js");
const review = require("./web/cohort.js");
const gate = require("./web/release-gate.js");
function readBytes(path, max) {
  const fd = fs.openSync(path, "r");
  try {
    const stat = fs.fstatSync(fd);
    if (!stat.isFile() || stat.size > max) throw new Error("limit");
    const raw = Buffer.alloc(stat.size);
    for (let pos = 0; pos < stat.size;) {
      const length = fs.readSync(fd, raw, pos, stat.size - pos, null);
      if (!length) throw new Error("input");
      pos += length;
    }
    return raw;
  } finally { fs.closeSync(fd); }
}
function read(path, max) {
  return new TextDecoder("utf-8", {fatal:true}).decode(readBytes(path, max));
}
async function main(args) {
  if (args[0] === "--locked") {
    if (args.length !== 7) throw new Error("usage");
    let files;
    try { files = args.slice(2).map((file, i) => readBytes(file, gate.limits[i])); }
    catch { files = null; } // Still emit a stable, redacted INCONCLUSIVE report.
    const report = await gate.review(files, args[1]);
    process.stdout.write(JSON.stringify(report) + "\n");
    process.exitCode = { PASS: 0, REGRESSION: 2, INCONCLUSIVE: 3 }[report.status];
    return;
  }
  let files;
  const xml = args.at(-1) === "--junit";
  if (xml) args.pop();
  if (args.length === 1 && args[0] === "--demo") files = review.sample();
  else if (args.length === 3) files = args.map((name,i) => read(name, i === 2 ? review.maxPlan : maxBytes));
  else throw new Error("usage");
  const report = review.review(review.load(...files));
  process.stdout.write(xml ? review.junit(report) : JSON.stringify(report) + "\n");
  if (report.decision !== "within_observed_limits" || report.synthetic) process.exitCode = 2;
}
main(process.argv.slice(2)).catch(err => {
  const codes = ["plan","limit","otlp","reuse","cycle","duplicate","time"];
  console.error("Invalid release inputs: " + (codes.includes(err.message) ? err.message : "format"));
  console.error("node review-cohort.cjs BASE.json CANDIDATE.json PLAN.json [--junit]\nOr: node review-cohort.cjs --demo [--junit]\nOr: node review-cohort.cjs --locked EXPECTED_SHA256 SUITE A_OTLP A_OBSERVATIONS B_OTLP B_OBSERVATIONS");
  process.exitCode = 1;
});
