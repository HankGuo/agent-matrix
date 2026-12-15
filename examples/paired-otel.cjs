"use strict";
// Optional runnable integration. Actual OpenTelemetry JS SDK/serializer,
// deterministic local fixture (no model calls, network exporter or credentials).
// See docs/cohort.md for the exact SDK version.
const {SimpleSpanProcessor, InMemorySpanExporter, TracerProvider} = require("@opentelemetry/sdk-trace");
const {JsonTraceSerializer} = require("@opentelemetry/otlp-transformer");
const {strict:assert} = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const cohort = require("../web/cohort.js");

async function build() {
  const tasks = [
    {critical:true, repeats:3, source:[5,6], expected:11},
    {critical:false, repeats:1, source:[3,2], expected:5},
  ];
  const plan = {
    schema:"agent-matrix.cohort.v1", synthetic:true,
    policy:{wallPercent:20, tokenPercent:10, minimumPassPercent:80},
    cases:tasks.map(task => ({critical:task.critical, trials:Array.from({length:task.repeats},()=>({}))})),
  };
  const files = [];
  for (const side of ["a","b"]) {
    const exporter = new InMemorySpanExporter();
    const sdk = new TracerProvider({spanProcessors:[new SimpleSpanProcessor({exporter})]});
    const tracer = sdk.getTracer("cohort-example");
    try {
      tasks.forEach(({source,expected}, i) => {
        plan.cases[i].trials.forEach((pair, j) => {
          const startTime = 1750000000000 + j*1000 + i*10000;
          const span = tracer.startSpan("example private span", {startTime, attributes:{
            "gen_ai.operation.name":"execute_tool",
          }});
          // In your harness, record the trace ID and your real assertion here.
          pair[side] = span.spanContext().traceId;
          const answer = side === "b" && j === 1 ? source[0] : source[0] + source[1];
          pair[side === "a" ? "before":"after"] = answer === expected;
          span.setStatus({code:1}); // execution succeeded, even if the answer is wrong
          span.end(startTime + (side === "a" ? 20 : 10));
        });
      });
      await sdk.forceFlush();
      const spans = exporter.getFinishedSpans();
      files.push(Buffer.from(JsonTraceSerializer.serializeRequest(spans)).toString("utf8"));
    } finally { await sdk.shutdown(); }
  }
  files.push(JSON.stringify(plan,null,2));
  const result = cohort.review(cohort.load(...files));
  assert.equal(result.paired,4);
  assert.equal(result.flagged,1);
  assert.deepEqual(result.cases[0].reasons,["critical","lost","floor"]);
  assert.equal(result.baseline.p95,20);
  assert.equal(result.candidate.p95,10);
  assert.doesNotMatch(JSON.stringify(result),/private|traceId/);
  if (process.argv[2]) {
    fs.mkdirSync(process.argv[2], {mode:0o700});
    files.forEach((raw,i) => fs.writeFileSync(path.join(process.argv[2], ["A.json","B.json","plan.json"][i]),
      raw,{flag:"wx",mode:0o600}));
  }
  console.log("PASS: SDK export → 4 paired trials → 1 critical regression. Synthetic data only.");
}
build().catch(err => { console.error(err); process.exitCode = 1; });
