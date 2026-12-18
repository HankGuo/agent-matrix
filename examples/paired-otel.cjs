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
const gate = require("../web/release-gate.js");
const {createHash} = require("node:crypto");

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
  const args = process.argv.slice(2);
  if (args[0] === "--locked-demo" && args.length === 2) {
    const encode = value => Buffer.from(JSON.stringify(value, null, 2) + "\n");
    const sha = value => createHash("sha256").update(value).digest("hex");
    const suite = {
      schema: "agent-matrix.suite-lock.v1", mode: "demo", rubricSha256: sha("arithmetic-v1"),
      baseline: {revision:"1".repeat(40),configSha256:sha("example-baseline")},
      candidate: {revision:"2".repeat(40),configSha256:sha("example-candidate")},
      policy:plan.policy,
      cases: plan.cases.map((row,i) => ({id:"arithmetic-" + i, critical:row.critical,
        repeats:row.trials.length, minModelCalls:0})),
    };
    const lock = encode(suite), pin = sha(lock);
    const inputs = [lock];
    for (const [index,side] of ["baseline","candidate"].entries()) {
      const raw = Buffer.from(files[index], "utf8");
      const evidence = encode({
        schema:"agent-matrix.observations.v1", side, suiteSha256:pin, rubricSha256:suite.rubricSha256,
        ...suite[side], otlpSha256:sha(raw),
        observations:plan.cases.flatMap((row, i) => row.trials.map((trial, j) => ({
          case:suite.cases[i].id,repeat:j+1,traceId:index ? trial.b : trial.a,
          passed:index ? trial.after : trial.before,
        }))),
      });
      inputs.push(raw,evidence);
    }
    const locked = await gate.review(inputs,pin);
    assert.equal(locked.status,"INCONCLUSIVE");
    assert.deepEqual(locked.issues,["demo"]);
    assert.ok(locked.comparison.cases[0].reasons.includes("critical"));
    fs.mkdirSync(args[1], {mode:0o700});
    const names = ["suite.json","A.json","A.observations.json","B.json","B.observations.json"];
    inputs.forEach((raw,i) => fs.writeFileSync(path.join(args[1],names[i]),raw,{flag:"wx",mode:0o600}));
    fs.writeFileSync(path.join(args[1],"suite.sha256"),pin+"\n",{flag:"wx",mode:0o600});
  } else if (args.length === 1 && !args[0].startsWith("-")) {
    fs.mkdirSync(args[0], {mode:0o700});
    files.forEach((raw,i) => fs.writeFileSync(path.join(args[0], ["A.json","B.json","plan.json"][i]),
      raw,{flag:"wx",mode:0o600}));
  } else if (args.length) throw new Error("usage: paired-otel.cjs [directory | --locked-demo directory]");
  console.log("PASS: SDK export → 4 paired trials → 1 critical regression. Synthetic data only.");
}
build().catch(err => { console.error(err); process.exitCode = 1; });
