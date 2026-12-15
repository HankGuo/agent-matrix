// Synthetic throughput sample only; not an end-to-end browser or production SLA.
"use strict";
const { parse, compare } = require("../web/run-engine.js");
const assert = require("node:assert/strict");
const repeat = 30;
for (const count of [128, 4096]) {
  const spans = Array.from({ length: count }, (_, i) => ({
    traceId: "ab".repeat(16),
    spanId: (i + 1).toString(16).padStart(16, "0"),
    parentSpanId: i ? "0000000000000001" : "",
    name: "synthetic",
    startTimeUnixNano: String(1000000 * (i + 1)),
    endTimeUnixNano: String(1000000 * (i ? i + 2 : count + 1)),
    attributes: [
      { key: "gen_ai.operation.name", value: { stringValue: i ? "chat" : "invoke_agent" } },
      { key: "gen_ai.usage.input_tokens", value: { intValue: "850" } },
      { key: "gen_ai.usage.output_tokens", value: { intValue: "150" } },
    ],
  }));
  const file = JSON.stringify({ resourceSpans: [{ scopeSpans: [{ spans }] }] });
  const samples = [];
  for (let i = -3; i < repeat; ++i) {
    const start = performance.now();
    const diff = compare(parse(file)[0], parse(file)[0], 20);
    const dt = performance.now() - start;
    assert.equal(diff.baseline.tokens, (count - 1) * 1000);
    assert.equal(diff.reasons.length, 0);
    if (i >= 0) samples.push(dt);
  }
  samples.sort((a,b) => a-b);
  const ms = fraction => +samples[Math.ceil(fraction * repeat) - 1].toFixed(2);
  console.log({ node: process.version, spansPerSide: count, bytesPerSide: Buffer.byteLength(file),
    pairs: repeat, p50_ms: ms(.5), p95_ms: ms(.95) });
}
