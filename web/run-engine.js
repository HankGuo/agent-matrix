/* One dependency-free projection shared by the browser worker and the CI CLI.
 * No free text is returned, including arbitrary span names, IDs or error messages. */
"use strict";

const RunEngine = (() => {
  const maxBytes = 4 * 1024 * 1024;
  const maxSteps = 4096;
  const operations = new Set([
    "invoke_agent", "invoke_workflow", "chat", "generate_content", "text_completion",
    "execute_tool", "retrieval", "embeddings", "create_agent",
  ]);
  const models = new Set(["chat", "generate_content", "text_completion"]);
  // OpenInference is an alternate LLM semantic convention on the same OTLP spans.
  const nativeOp = "gen_ai.operation.name";
  const nativeInput = "gen_ai.usage.input_tokens", nativeOutput = "gen_ai.usage.output_tokens";
  const inferenceKind = "openinference.span.kind";
  const inferenceInput = "llm.token_count.prompt", inferenceOutput = "llm.token_count.completion";
  const relevant = new Set([nativeOp, nativeInput, nativeOutput, inferenceKind, inferenceInput, inferenceOutput]);
  function check(ok, code = "format") {
    if (!ok) throw new Error(code);
  }
  function whole(n, cap) {
    if (typeof n === "string" && /^\d{1,16}$/.test(n)) n = Number(n);
    check(Number.isSafeInteger(n) && n >= 0 && n <= cap);
    return n;
  }
  function epoch(v) {
    check(typeof v === "string" && /^\d{1,20}$/.test(v));
    const n = BigInt(v);
    check(n > 0n && n <= 18446744073709551615n);
    return n;
  }
  function hex(v, len) {
    check(typeof v === "string" && v.length === len && /^[a-f\d]+$/i.test(v) && /[^0]/.test(v));
    return v.toLowerCase();
  }
  function attributes(span) {
    const values = new Map();
    check(span.attributes === undefined || Array.isArray(span.attributes));
    for (const a of span.attributes || []) {
      if (relevant.has(a?.key)) {
        check(!values.has(a.key));
        values.set(a.key, a.value);
      }
    }
    const name = values.get(nativeOp)?.stringValue;
    const isInference = values.get(inferenceKind)?.stringValue === "LLM";
    const nativeModel = models.has(name);
    // A known native non-model operation is not interchangeable with an LLM call.
    check(!isInference || !operations.has(name) || nativeModel);
    const op = operations.has(name) ? name : isInference ? "generate_content" : "other";
    // Do not count token-like attributes on a workflow wrapper; detail/total
    // counters are not additional tokens. Dual-labelled spans are counted once.
    const get = key => values.has(key) ? whole(values.get(key)?.intValue, 1e10) : null;
    function pick(native, inference) {
      const a = nativeModel ? get(native) : null;
      const b = isInference ? get(inference) : null;
      check(a == null || b == null || a === b);
      return a ?? b;
    }
    return { op, input: pick(nativeInput, inferenceInput), output: pick(nativeOutput, inferenceOutput) };
  }

  function otlp(records, index) {
    const traces = new Map();
    let count = 0;
    for (const rec of records) {
      check(Array.isArray(rec?.resourceSpans));
      for (const res of rec.resourceSpans) {
        check(Array.isArray(res?.scopeSpans));
        for (const scope of res.scopeSpans) {
          check(Array.isArray(scope?.spans));
          for (const span of scope.spans) {
            check(++count <= maxSteps, "limit");
            const trace = hex(span?.traceId, 32);
            if (!traces.has(trace)) traces.set(trace, new Map());
            check(traces.size <= 128, "limit");
            const byId = traces.get(trace);
            const id = hex(span.spanId, 16);
            check(!byId.has(id), "duplicate");
            const parent = span.parentSpanId == null || span.parentSpanId === ""
              ? null : hex(span.parentSpanId, 16);
            const start = epoch(span.startTimeUnixNano), end = epoch(span.endTimeUnixNano);
            check(end >= start, "time");
            const status = span.status?.code ?? 0;
            check([0, 1, 2].includes(status));
            byId.set(id, { start, end, parent, state: ["unset", "ok", "error"][status], ...attributes(span) });
          }
        }
      }
    }
    check(count);
    // An explicit index is private to the importer. Never attach IDs to projected runs.
    if (index) for (const key of traces.keys()) index.set(key, index.size);
    return Array.from(traces.values(), byId => {
      // Iterative depth assignment, bounded by the number of rows even on a long chain.
      let broken = false, roots = 0;
      for (const row of byId.values()) {
        if (!row.parent) roots++;
        if (row.parent && !byId.has(row.parent)) broken = true;
        const todo = [];
        let cursor = row;
        while (cursor && cursor.depth == null) {
          check(!cursor.visited, "cycle");
          cursor.visited = true;
          todo.push(cursor);
          cursor = byId.get(cursor.parent);
        }
        let depth = cursor ? cursor.depth + 1 : 0;
        while (todo.length) todo.pop().depth = depth++;
      }
      const rows = Array.from(byId.values()).sort((a, b) =>
        a.start === b.start ? a.depth - b.depth : a.start < b.start ? -1 : 1);
      rows.forEach((row, index) => { row.number = index + 1; });
      const start = rows[0].start;
      const run = project("otlp", broken || roots !== 1, rows.map(r => ({
        op: r.op, depth: r.depth, parent: byId.get(r.parent)?.number ?? null,
        startMs: ms(r.start - start), endMs: ms(r.end - start), state: r.state,
        input: r.input, output: r.output,
      })));
      // Rows already passed ms()'s safe-integer guard. Keep the exact duration
      // for budget tests; using the displayed decimal milliseconds loses bits.
      run.wallNs = Number(rows.reduce((end, row) => row.end > end ? row.end : end, start) - start);
      return run;
    });
  }

  function ms(ns) {
    check(ns <= BigInt(Number.MAX_SAFE_INTEGER), "time");
    return Number(ns) / 1e6;
  }
  function receipt(data) {
    const list = data.assignments;
    check(Array.isArray(list) && list.length);
    check(list.length <= maxSteps, "limit");
    const cap = 1e11;
    const start = whole(data.created_at, cap);
    const captured = whole(data.captured_at, cap);
    const seen = new Set();
    const rows = list.map(a => {
      check(typeof a?.assignment_id === "string" && a.assignment_id && !seen.has(a.assignment_id), "duplicate");
      seen.add(a.assignment_id);
      const begin = whole(a.created_at, cap);
      const pull = a.pull_recorded_at == null ? null : whole(a.pull_recorded_at, cap);
      const result = a.result_reported_at == null ? null : whole(a.result_reported_at, cap);
      const state = new Map([
        ["done", "ok"], ["failed", "error"], ["canceled", "canceled"],
        ["pending", "pending"], ["delivered", "unconfirmed"],
      ]).get(a.status);
      check(state && (result != null) === (state === "ok" || state === "error"));
      if (state === "unconfirmed" || result != null) check(pull != null);
      const end = result ?? (state === "canceled" && data.canceled_at != null
        ? whole(data.canceled_at, cap) : captured);
      check(begin >= start && end >= begin && end <= captured &&
        (pull == null || (pull >= begin && pull <= end)), "time");
      return { op: "assignment", depth: 0, parent: null, state,
        startMs: (begin - start) * 1000, endMs: (end - start) * 1000,
        pullMs: pull == null ? null : (pull - start) * 1000,
        round: whole(a.round, 1e7), input: null, output: null };
    });
    rows.sort((a, b) => a.startMs - b.startMs);
    return [project("receipt", rows.some(r => !["ok", "error"].includes(r.state)), rows)];
  }

  function project(source, partial, rows) {
    let wallMs = 0, firstError = null, errors = 0, calls = 0, measured = 0, tokens = 0;
    rows.forEach((row, i) => {
      row.number = i + 1;
      wallMs = Math.max(wallMs, row.endMs);
      if (row.state === "error") {
        errors++;
        if (!firstError || row.endMs < firstError.endMs) firstError = row;
      }
      if (models.has(row.op)) {
        calls++;
        if (row.input != null && row.output != null) {
          measured++;
          tokens += row.input + row.output;
        }
      }
    });
    return {
      source, partial, wallMs, steps: rows.length, errors, firstError: firstError?.number ?? null,
      calls, measured, tokens: measured && measured === calls ? tokens : null, rows,
    };
  }
  function parse(text, index) {
    check(typeof text === "string");
    check(text.length <= maxBytes && new TextEncoder().encode(text).length <= maxBytes, "limit");
    let doc;
    try { doc = JSON.parse(text); } catch {
      const lines = text.split(/\r?\n/).filter(line => line.trim());
      check(lines.length > 1 && lines.length <= 256);
      return otlp(lines.map(line => JSON.parse(line)), index);
    }
    return doc?.schema === "agent-matrix.task-receipt.v1" ? receipt(doc) : otlp([doc], index);
  }
  function breakdown(a, b) {
    // Inclusive operation time, NOT wall time: parent and parallel durations can overlap.
    const buckets = new Map();
    for (const [side, run] of [["baseline", a], ["candidate", b]]) {
      for (const step of run.rows) {
        const zero = () => ({ count: 0, errors: 0, durationMs: 0, tokens: models.has(step.op) ? 0 : null });
        if (!buckets.has(step.op)) buckets.set(step.op, { op: step.op, baseline: zero(), candidate: zero() });
        const stats = buckets.get(step.op)[side];
        stats.count++;
        stats.errors += Number(step.state === "error");
        stats.durationMs += step.endMs - step.startMs;
        if (stats.tokens != null) {
          stats.tokens = step.input == null || step.output == null ? null : stats.tokens + step.input + step.output;
        }
      }
    }
    return Array.from(buckets.values()).sort((x, y) =>
      (y.candidate.errors - y.baseline.errors) - (x.candidate.errors - x.baseline.errors) ||
      (y.candidate.durationMs - y.baseline.durationMs) - (x.candidate.durationMs - x.baseline.durationMs));
  }
  function over(before, after, percent) {
    return BigInt(after) * 100n > BigInt(before) * BigInt(100 + percent);
  }
  function compare(a, b, threshold) {
    check(a && b && a.source === b.source, "mixed");
    check(Number.isSafeInteger(threshold) && threshold >= 0 && threshold <= 1000, "threshold");
    const reasons = [];
    if (a.partial || b.partial) reasons.push("incomplete");
    if (b.errors > a.errors) reasons.push("errors");
    if (over(a.wallNs ?? a.wallMs, b.wallNs ?? b.wallMs, threshold)) reasons.push("time");
    if (a.tokens != null && b.tokens != null) {
      if (over(a.tokens, b.tokens, threshold)) reasons.push("tokens");
    } else if (a.source === "otlp" && (a.calls || b.calls)) reasons.push("coverage");
    return { schema: "agent-matrix.run-comparison.v1", thresholdPercent: threshold,
      decision: reasons.length ? "review" : "within_observed_limits", reasons, operations: breakdown(a, b), baseline: a, candidate: b };
  }
  return { parse, compare, maxBytes, over };
})();

if (typeof module !== "undefined") module.exports = RunEngine;
if (typeof WorkerGlobalScope !== "undefined" && self instanceof WorkerGlobalScope) {
  self.onmessage = async ({ data }) => {
    try {
      if (data.size > RunEngine.maxBytes) throw new Error("limit");
      self.postMessage({ runs: RunEngine.parse(await data.text()) });
    } catch (err) {
      const code = ["limit", "duplicate", "cycle", "time"].includes(err.message) ? err.message : "format";
      self.postMessage({ code });
    }
  };
}
