#!/usr/bin/env node
// Local CI adapter. The caller, not the telemetry, selects two comparable runs.
"use strict";

const fs = require("node:fs");
const engine = require("./web/run-engine.js");

function read(path, ordinal) {
  const fd = fs.openSync(path, "r");
  try {
    const stat = fs.fstatSync(fd);
    if (!stat.isFile() || stat.size > engine.maxBytes) throw new Error();
    const buffer = Buffer.alloc(stat.size);
    let read = 0;
    while (read < buffer.length) {
      const n = fs.readSync(fd, buffer, read, buffer.length - read, null);
      if (!n) throw new Error();
      read += n;
    }
    const runs = engine.parse(buffer.toString("utf8"));
    if (ordinal == null && runs.length !== 1) throw new Error();
    if (ordinal != null && !/^[1-9]\d{0,2}$/.test(ordinal)) throw new Error();
    return runs[(ordinal ?? 1) - 1];
  } finally { fs.closeSync(fd); }
}

try {
  const [a, b, threshold = "20", left, right] = process.argv.slice(2);
  if (process.argv.length > 7 || !/^\d{1,4}$/.test(threshold)) throw new Error();
  const comparison = engine.compare(read(a, left), read(b, right), Number(threshold));
  process.stdout.write(JSON.stringify(comparison) + "\n");
  if (comparison.reasons.length) process.exitCode = 2;
} catch {
  console.error("Expected two comparable OTLP JSON/JSONL files or v1 receipts (≤4 MiB each).");
  console.error("node compare-runs.cjs BASE CANDIDATE [LIMIT_PERCENT [BASE_INDEX CANDIDATE_INDEX]]");
  console.error("Specify one-based trace indexes for multi-trace exports. Check bounds, IDs and time order.");
  process.exitCode = 1;
}
