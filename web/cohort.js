/*
 * Deterministic, offline comparison of two OTLP exports. Outcomes come from
 * the caller's acceptance tests, not from transport status or an LLM judge.
 * Indexes and free text stay inside the importer. The CLI and UI use this file.
 */
"use strict";
const Cohort = (function (engine) {
  const maxPlan = 128 * 1024;
  const planSchema = "agent-matrix.cohort.v1";
  const fields = ["wallPercent", "tokenPercent", "minimumPassPercent"];

  function expect(ok, code = "plan") {
    if (!ok) throw new Error(code);
  }
  function shape(obj, required) {
    expect(obj && typeof obj === "object" && !Array.isArray(obj) &&
      Object.keys(obj).length === required.length && required.every(k => Object.hasOwn(obj, k)));
  }
  function policy(value) {
    shape(value, fields);
    fields.forEach(key => {
      const x = value[key];
      expect(Number.isInteger(x) && x >= 0 && x <= (key === "minimumPassPercent" ? 100 : 1000));
    });
    return { wallPercent: value.wallPercent, tokenPercent: value.tokenPercent, minimumPassPercent: value.minimumPassPercent };
  }

  // OTLP files may be shuffled, split across records, or missing a run.
  // Pair solely by the explicit plan. Reject reuse even across files.
  function load(left, right, text) {
    expect(typeof text === "string" && text.length <= maxPlan && new TextEncoder().encode(text).length <= maxPlan, "limit");
    let plan;
    try { plan = JSON.parse(text); } catch { throw new Error("plan"); }
    shape(plan, ["schema", "policy", "cases", "synthetic"]);
    expect(plan.schema === planSchema && typeof plan.synthetic === "boolean");
    const rules = policy(plan.policy);
    expect(Array.isArray(plan.cases) && plan.cases.length && plan.cases.length <= 128);
    const files = [left, right].map(text => {
      const index = new Map(), runs = engine.parse(text, index);
      expect(index.size === runs.length, "otlp");
      return { index, runs };
    });
    const used = new Set();
    for (const id of files[0].index.keys()) expect(!files[1].index.has(id), "reuse");
    let count = 0;
    function bind(side, id, pass) {
      expect(pass === true || pass === false || pass === null);
      if (id === null) {
        expect(pass === null);
        return { run: null, pass: null };
      }
      expect(typeof id === "string" && /^[a-f\d]{32}$/i.test(id) && /[^0]/.test(id));
      id = id.toLowerCase();
      expect(!used.has(id), "reuse");
      used.add(id);
      const file = files[side];
      const ordinal = file.index.get(id);
      file.index.delete(id);
      return { run: file.runs[ordinal] || null, pass };
    }
    const cases = plan.cases.map((entry, index) => {
      shape(entry, ["critical", "trials"]);
      expect(typeof entry.critical === "boolean" && Array.isArray(entry.trials) && entry.trials.length);
      count += entry.trials.length;
      expect(count <= 128, "limit");
      const trials = entry.trials.map(pair => {
        shape(pair, ["a", "b", "before", "after"]);
        return [bind(0, pair.a, pair.before), bind(1, pair.b, pair.after)];
      });
      return { number: index + 1, critical: entry.critical, trials };
    });
    return { cases, rules, synthetic: plan.synthetic, unassigned: files.map(f => f.index.size) };
  }

  function percentile95(items) {
    if (!items.length) return null;
    return items.sort((a, b) => a - b)[Math.ceil(items.length * 0.95) - 1];
  }
  function stats(items) {
    const included = items.filter(({run}) => run);
    const passed = included.filter(item => item.pass === true).length;
    const failed = included.filter(item => item.pass === false).length;
    const unscored = items.length - passed - failed;
    const partial = included.filter(({run}) => run.partial).length;
    const sum = key => included.reduce((n, {run}) => n + run[key], 0);
    const missing = items.length - included.length;
    const calls = sum("calls");
    const p95Ns = missing ? null : percentile95(included.map(({run}) => run.wallNs));
    const tokens = !missing && calls && calls === sum("measured") ? sum("tokens") : null;
    return {
      attempts: items.length, passed, failed, unscored, missing, partial,
      errors: sum("errors"), calls, tokens,
      p95Ns, p95: p95Ns == null ? null : p95Ns / 1e6,
      allPass: unscored ? null : passed === items.length,
      inconsistent: passed > 0 && failed > 0,
    };
  }
  function evaluate(entry, rules) {
    const [a, b] = [0,1].map(i => stats(entry.trials.map(t => t[i])));
    const reasons = [];
    const examples = entry.trials.map(([x,y], i) => ({
      trial: i + 1,
      before: x.run ? x.pass : null, after: y.run ? y.pass : null,
      absent: [!x.run, !y.run],
      elapsedMs: [x.run?.wallMs ?? null, y.run?.wallMs ?? null],
      errors: [x.run?.errors ?? null, y.run?.errors ?? null],
    }));
    if (a.missing || b.missing) reasons.push("missing");
    if (a.unscored > a.missing || b.unscored > b.missing) reasons.push("unscored");
    if (a.partial || b.partial) reasons.push("partial");
    if (entry.critical && b.failed) reasons.push("critical");
    if (examples.some(t => t.before === true && t.after === false)) reasons.push("lost");
    if (!b.unscored && b.passed * 100 < rules.minimumPassPercent * b.attempts) reasons.push("floor");
    if (!a.missing && !b.missing) {
      if (b.errors > a.errors) reasons.push("errors");
      if (engine.over(a.p95Ns, b.p95Ns, rules.wallPercent)) reasons.push("wall");
      if (a.calls || b.calls) {
        if (a.tokens == null || b.tokens == null ||
            entry.trials.some(([x,y]) => Boolean(x.run.calls) !== Boolean(y.run.calls))) reasons.push("coverage");
        else if (engine.over(a.tokens, b.tokens, rules.tokenPercent)) reasons.push("tokens");
      }
    }
    return { number: entry.number, critical: entry.critical, a, b, reasons, examples };
  }

  function review(input, thresholds = input.rules) {
    const rules = policy(thresholds);
    const cases = input.cases.map(group => evaluate(group, rules));
    const trials = input.cases.flatMap(g => g.trials);
    const pairs = trials.filter(([a,b]) => a.run && b.run);
    const [baseline, candidate] = [0,1].map(i => stats(trials.map(t => t[i])));
    const total = cases.length;
    const tally = key => cases.filter(row => row[key].allPass === true).length;
    const flagged = cases.filter(c => c.reasons.length).length;
    const modified = fields.some(key => rules[key] !== input.rules[key]);
    const unassigned = input.unassigned;
    const blocked = !!flagged || unassigned.some(Boolean);
    return {
      schema: "agent-matrix.release-review.v1", synthetic: input.synthetic,
      decision: blocked ? "review" : "within_observed_limits", modified,
      rules, originalRules: input.rules, unassigned, total, flagged,
      allPass: [tally("a"), tally("b")],
      repeated: cases.filter(c => c.examples.length > 1).length,
      inconsistent: cases.filter(c => c.b.inconsistent).length,
      paired: pairs.length, baseline, candidate, cases,
    };
  }

  function junit(report) {
    // Only fixed vocabulary and numeric ordinals; no external strings in XML.
    const lines = report.cases.map(c => {
      const failed = c.reasons.length ? '<failure message="' + c.reasons.join(",") + '"/>' : "";
      return '<testcase classname="Cohort" name="case-' + c.number + '">' + failed + '</testcase>';
    });
    const extras = report.unassigned.some(Boolean);
    if (extras) lines.push('<testcase classname="Cohort" name="coverage"><failure message="unassigned"/></testcase>');
    if (report.synthetic) lines.push('<testcase classname="Cohort" name="real-inputs"><failure message="synthetic"/></testcase>');
    const title = report.synthetic ? "Agent Matrix synthetic" : "Agent Matrix";
    return ['<?xml version="1.0" encoding="UTF-8"?>',
      '<testsuite name="' + title + '" tests="' + lines.length + '" failures="' + (report.flagged + Number(extras) + Number(report.synthetic)) + '">',
      ...lines, '</testsuite>', ''].join("\n");
  }

  // A faster candidate with a better aggregate score still loses a critical case.
  function sample() {
    const exports = [[], []];
    const hex = n => n.toString(16).padStart(32, "0");
    let count = 0;
    function record(side, duration, tokens) {
      const traceId = hex(++count);
      const t = ms => String(1760000000000000000n + BigInt(ms) * 1000000n);
      const root = "1000000000000001";
      const spans = [0,1].map(i => ({
        traceId, spanId: i ? "1000000000000002" : root, parentSpanId: i ? root : "",
        name: i ? "chat" : "invoke_agent",
        startTimeUnixNano: t(i * 25), endTimeUnixNano: t(duration - i * 50),
        status: {code: 1},
        attributes: [
          {key:"gen_ai.operation.name", value:{stringValue: i ? "chat" : "invoke_agent"}},
          ...(i ? ["input","output"].map((key,j) => ({
            key:"gen_ai.usage." + key + "_tokens", value:{intValue:String(j ? 50 : tokens)},
          })) : []),
        ],
      }));
      exports[side].push(...spans);
      return traceId;
    }
    const cases = [[3,3],[3,2],[1,3],[2,3]].map(([x,y], n) => ({
      critical: n === 1,
      trials: [0,1,2].map(i => ({
        a: record(0, 1500 + i * 25, 380),
        b: record(1, 920 + i * 30, 220),
        before: i < x, after: i < y,
      })),
    }));
    const raw = exports.map((spans, i) => JSON.stringify({resourceSpans:[{scopeSpans:[{spans:i ? spans.reverse() : spans}]}]}));
    const plan = JSON.stringify({schema:planSchema, synthetic:true, cases,
      policy:{wallPercent:20, tokenPercent:20, minimumPassPercent:80}}, null, 2);
    return [...raw, plan];
  }
  return { maxPlan, load, review, junit, sample };
})(typeof module !== "undefined" ? require("./run-engine.js") : RunEngine);
if (typeof module !== "undefined") module.exports = Cohort;
