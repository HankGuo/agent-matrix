/* Shared offline verifier. Digests bind bytes to a chosen trust root, not people. */
"use strict";
const ReleaseGate = (function (engine, cohort) {
  const small = 128 * 1024;
  const limits = [small, engine.maxBytes, small, engine.maxBytes, small];
  const digest = /^[a-f0-9]{64}$/;
  const commit = /^(?:[a-f0-9]{40}|[a-f0-9]{64})$/;
  const name = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
  const trace = /^[a-f0-9]{32}$/;
  const incomplete = new Set(["coverage", "missing", "partial", "unscored"]);
  const decode = new TextDecoder("utf-8", {fatal: true});

  function ok(condition, code) {
    if (!condition) throw new Error(code);
  }
  function exact(obj, keys) {
    return obj !== null && typeof obj === "object" && !Array.isArray(obj) &&
      Object.keys(obj).length === keys.length && keys.every(k => Object.hasOwn(obj, k));
  }
  function matches(re, value) { return typeof value === "string" && re.test(value); }
  async function hash(bytes) {
    const value = await globalThis.crypto.subtle.digest("SHA-256", bytes);
    return Array.from(new Uint8Array(value), byte => byte.toString(16).padStart(2, "0")).join("");
  }
  function json(bytes, code) {
    try { return JSON.parse(decode.decode(bytes)); }
    catch { throw new Error(code); }
  }
  function validateSuite(suite) {
    ok(exact(suite, ["schema", "mode", "rubricSha256", "baseline", "candidate", "policy", "cases"]) &&
      suite.schema === "agent-matrix.suite-lock.v1" && ["enforce", "demo"].includes(suite.mode) &&
      matches(digest, suite.rubricSha256), "suite-format");
    for (const ref of [suite.baseline, suite.candidate]) {
      ok(exact(ref, ["revision", "configSha256"]) && matches(commit, ref.revision) &&
        matches(digest, ref.configSha256), "suite-format");
    }
    ok(suite.baseline.revision !== suite.candidate.revision ||
      suite.baseline.configSha256 !== suite.candidate.configSha256, "same-version");
    ok(exact(suite.policy, ["wallPercent", "tokenPercent", "minimumPassPercent"]) &&
      Object.entries(suite.policy).every(([key, n]) => Number.isInteger(n) &&
        n >= 0 && n <= (key === "minimumPassPercent" ? 100 : 1000)), "suite-policy");
    ok(Array.isArray(suite.cases) && suite.cases.length > 0 && suite.cases.length <= 128, "suite-format");
    const slots = new Set(), caseIds = new Set();
    for (const row of suite.cases) {
      ok(exact(row, ["id", "critical", "repeats", "minModelCalls"]) && matches(name, row.id) &&
        !caseIds.has(row.id) && typeof row.critical === "boolean" && Number.isInteger(row.repeats) &&
        row.repeats > 0 && row.repeats <= 128 && Number.isInteger(row.minModelCalls) &&
        row.minModelCalls >= 0 && row.minModelCalls <= 4096, "suite-format");
      caseIds.add(row.id);
      for (let i = 1; i <= row.repeats; i++) slots.add(slot(row.id, i));
      ok(slots.size <= 128, "suite-format");
    }
    return slots;
  }
  function slot(id, repeat) { return id + ":" + repeat; }
  async function indexEvidence(suite, pin, slots, side, bytes, statements) {
    const evidence = json(statements, "evidence-format");
    ok(exact(evidence, ["schema", "side", "suiteSha256", "rubricSha256", "revision", "configSha256",
      "otlpSha256", "observations"]) && evidence.schema === "agent-matrix.observations.v1", "evidence-format");
    ok(evidence.side === side && evidence.suiteSha256 === pin &&
      evidence.rubricSha256 === suite.rubricSha256 &&
      evidence.revision === suite[side].revision && evidence.configSha256 === suite[side].configSha256, "evidence-binding");
    ok(evidence.otlpSha256 === await hash(bytes), "export-digest");
    ok(Array.isArray(evidence.observations) && evidence.observations.length <= 128, "evidence-format");
    const results = new Map();
    for (const row of evidence.observations) {
      ok(exact(row, ["case", "repeat", "traceId", "passed"]) && matches(name, row.case) &&
        Number.isInteger(row.repeat) && row.repeat > 0 &&
        matches(trace, row.traceId) && /[^0]/.test(row.traceId) &&
        (row.passed === true || row.passed === false || row.passed === null), "evidence-format");
      const key = slot(row.case, row.repeat);
      ok(slots.has(key) && !results.has(key), "evidence-unexpected-slot");
      results.set(key, row);
    }
    return results;
  }
  async function review(files, pin) {
    const report = {schema: "agent-matrix.locked-release-report.v1", status: "INCONCLUSIVE",
      issues: [], suiteSha256: null, comparison: null};
    const fail = code => { report.issues.push(code); return report; };
    try {
      ok(Array.isArray(files) && files.length === limits.length && files.every((bytes, i) =>
        bytes instanceof Uint8Array && bytes.length <= limits[i]), "input-limit");
      ok(matches(digest, pin), "suite-pin");
      const [source, a, aClaims, b, bClaims] = files;
      const observedPin = await hash(source);
      ok(observedPin === pin, "suite-digest");
      report.suiteSha256 = pin;
      const suite = json(source, "suite-format"), slots = validateSuite(suite);
      const [aIndex, bIndex] = await Promise.all([
        indexEvidence(suite, pin, slots, "baseline", a, aClaims),
        indexEvidence(suite, pin, slots, "candidate", b, bClaims),
      ]);
      const plan = {
        schema: "agent-matrix.cohort.v1", synthetic: suite.mode !== "enforce", policy: suite.policy,
        cases: suite.cases.map(row => ({
          critical: row.critical,
          trials: Array.from({length: row.repeats}, (_, i) => {
            const key = slot(row.id, i + 1), before = aIndex.get(key), after = bIndex.get(key);
            return {a: before?.traceId ?? null, b: after?.traceId ?? null,
              before: before?.passed ?? null, after: after?.passed ?? null};
          }),
        })),
      };
      let data;
      try { data = cohort.load(decode.decode(a), decode.decode(b), JSON.stringify(plan)); }
      catch { return fail("otlp-unusable"); }
      const summary = cohort.review(data);
      report.comparison = summary;
      if (summary.unassigned.some(Boolean)) report.issues.push("unassigned-trace");
      if (summary.cases.some(c => c.reasons.some(r => incomplete.has(r)))) report.issues.push("incomplete-observations");
      const underCoverage = data.cases.some((row, i) => row.trials.some(pair =>
        pair.some(v => (v.run?.calls ?? 0) < suite.cases[i].minModelCalls)));
      if (underCoverage) report.issues.push("required-model-spans-missing");
      if (suite.mode === "demo") report.issues.push("demo");
      if (report.issues.length === 0) {
        report.status = summary.cases.some(c => c.reasons.length) ? "REGRESSION" : "PASS";
      }
      return report;
    } catch (err) {
      // All report values are fixed vocabulary, a SHA-256 or numeric aggregates.
      return fail(new Set(["input-limit","suite-pin","suite-digest","suite-format","suite-policy","same-version",
        "evidence-format","evidence-binding","evidence-unexpected-slot","export-digest"]).has(err.message) ?
        err.message : "input-unavailable");
    }
  }
  return { limits: Object.freeze(limits), hash, review };
})(typeof module !== "undefined" ? require("./run-engine.js") : RunEngine,
   typeof module !== "undefined" ? require("./cohort.js") : Cohort);
if (typeof module !== "undefined") module.exports = ReleaseGate;
