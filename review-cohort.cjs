#!/usr/bin/env node
// No external requests. No execution of test, prompt, or agent code.
"use strict";
const fs = require("node:fs");
const {maxBytes} = require("./web/run-engine.js");
const review = require("./web/cohort.js");
function read(path, max) {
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
    return new TextDecoder("utf-8", {fatal:true}).decode(raw);
  } finally { fs.closeSync(fd); }
}
function main(args) {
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
try { main(process.argv.slice(2)); } catch (err) {
  const codes = ["plan","limit","otlp","reuse","cycle","duplicate","time"];
  console.error("Invalid release inputs: " + (codes.includes(err.message) ? err.message : "format"));
  console.error("node review-cohort.cjs BASE.json CANDIDATE.json PLAN.json [--junit]\nOr: node review-cohort.cjs --demo [--junit]");
  process.exitCode = 1;
}
