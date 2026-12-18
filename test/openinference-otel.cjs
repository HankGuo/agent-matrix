"use strict";
// Real SDK serialization; deterministic synthetic arithmetic, no model or network.
const {SimpleSpanProcessor, InMemorySpanExporter, TracerProvider} = require("@opentelemetry/sdk-trace");
const {JsonTraceSerializer} = require("@opentelemetry/otlp-transformer");
const assert = require("node:assert/strict");
const {encode, hash} = require("./locked-fixture.cjs");
const gate = require("../web/release-gate.js");

async function exportSide(side, suite, pin) {
  const exporter = new InMemorySpanExporter();
  const sdk = new TracerProvider({spanProcessors:[new SimpleSpanProcessor({exporter})]});
  const tracer = sdk.getTracer("offline-evaluation");
  const candidate = side === "candidate";
  try {
    const startTime = 1750000000000;
    const span = tracer.startSpan("synthetic-model", {startTime, attributes:candidate ? {
      "openinference.span.kind":"LLM", "llm.token_count.prompt":12, "llm.token_count.completion":4,
    } : {
      "gen_ai.operation.name":"chat", "gen_ai.usage.input_tokens":12, "gen_ai.usage.output_tokens":4,
    }});
    const traceId = span.spanContext().traceId;
    span.setStatus({code:1});
    span.end(startTime + (candidate ? 10 : 20));
    await sdk.forceFlush();
    const bytes = Buffer.from(JsonTraceSerializer.serializeRequest(exporter.getFinishedSpans()));
    const evidence = encode({
      schema:"agent-matrix.observations.v1", side, suiteSha256:pin, rubricSha256:suite.rubricSha256,
      ...suite[side], otlpSha256:hash(bytes), observations:[{case:"receipt",repeat:1,traceId,passed:true}],
    });
    return [bytes,evidence];
  } finally { await sdk.shutdown(); }
}

async function main() {
  const suite = {
    schema:"agent-matrix.suite-lock.v1", mode:"demo", rubricSha256:hash("test fixture contract"),
    baseline:{revision:"1".repeat(40),configSha256:hash("native")},
    candidate:{revision:"2".repeat(40),configSha256:hash("openinference")},
    policy:{wallPercent:0,tokenPercent:0,minimumPassPercent:100},
    cases:[{id:"receipt",critical:true,repeats:1,minModelCalls:1}],
  };
  const lock = encode(suite), pin = hash(lock);
  const a = await exportSide("baseline",suite,pin), b = await exportSide("candidate",suite,pin);
  const result = await gate.review([lock,...a,...b],pin);
  assert.equal(result.status,"INCONCLUSIVE");
  assert.deepEqual(result.issues,["demo"]);
  assert.equal(result.comparison.paired,1);
  assert.equal(result.comparison.baseline.tokens,16);
  assert.equal(result.comparison.candidate.tokens,16);
  assert.equal(result.comparison.candidate.p95,10);
  console.log("PASS: real OTLP serializer, GenAI/OpenInference pair meets coverage and token parity; synthetic never releases.");
}
main().catch(err => { console.error(err); process.exitCode = 1; });
