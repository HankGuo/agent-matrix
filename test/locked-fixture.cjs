"use strict";
const {createHash} = require("node:crypto");
const {sample} = require("../web/cohort.js");
const encode = value => Buffer.from(JSON.stringify(value), "utf-8");
const hash = value => createHash("sha256").update(value).digest("hex");

function fixture({regression = false, omit = false, mode = "enforce", unidentified = false,
  unscored = false, openInference = false, dualConflict = false} = {}) {
  const [a, b, plan] = sample().map(JSON.parse);
  const cases = plan.cases.map((row, i) => ({
    id: "example-private-" + i, critical: row.critical, repeats: row.trials.length, minModelCalls: 1,
  }));
  const suite = encode({
    schema: "agent-matrix.suite-lock.v1", mode, rubricSha256: hash("deterministic arithmetic v1"),
    baseline: {revision: "1".repeat(40), configSha256: hash("baseline-config")},
    candidate: {revision: "2".repeat(40), configSha256: hash("candidate-config")},
    policy: plan.policy, cases,
  });
  const pin = hash(suite), options = JSON.parse(suite);
  function side(side, input, key) {
    const observations = plan.cases.flatMap((block, i) => block.trials.map((row, j) => ({
      case: cases[i].id, repeat: j + 1, traceId: row[key],
      passed: key === "b" && i === 1 && j === 2 ? (unscored ? null : !regression) : true,
    })));
    const scope = input.resourceSpans[0].scopeSpans[0];
    if (omit) {
      const take = observations.findIndex(row => row.case === cases[1].id && row.repeat === 3);
      const [removed] = observations.splice(take, 1);
      scope.spans = scope.spans.filter(s => s.traceId !== removed.traceId);
    }
    if (unidentified) {
      for (const s of scope.spans) s.attributes = s.attributes.filter(a => !a.key.startsWith("gen_ai.operation"));
    }
    if (openInference && side === "candidate") {
      for (const span of scope.spans) {
        const attrs = span.attributes, op = attrs.find(a => a.key === "gen_ai.operation.name");
        if (op?.value.stringValue !== "chat") continue;
        const aliases = {"gen_ai.usage.input_tokens":"llm.token_count.prompt",
          "gen_ai.usage.output_tokens":"llm.token_count.completion"};
        span.attributes = attrs.filter(a => aliases[a.key]).map(a => ({...a, key:aliases[a.key]}));
        span.attributes.push({key:"openinference.span.kind",value:{stringValue:"LLM"}});
        if (dualConflict) span.attributes.push(...attrs.map(a => a.key === "gen_ai.usage.input_tokens" ?
          {...a,value:{intValue:"1"}} : a));
      }
    }
    // Prove ordering is independent of arrival order.
    observations.reverse();
    const bytes = encode(input);
    return [bytes, encode({
      schema: "agent-matrix.observations.v1", side, suiteSha256: pin, rubricSha256: options.rubricSha256,
      ...options[side], otlpSha256: hash(bytes), observations,
    })];
  }
  return {pin, files: [suite, ...side("baseline", a, "a"), ...side("candidate", b, "b")]};
}
module.exports = {fixture, encode, hash};
