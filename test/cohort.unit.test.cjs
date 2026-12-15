"use strict";
const {test} = require("node:test");
const assert = require("node:assert/strict");
const {sample, load, review, junit, maxPlan} = require("../web/cohort.js");

function change(fn) {
  const source = sample().map(x => JSON.parse(x));
  const spans = i => source[i].resourceSpans[0].scopeSpans[0].spans;
  fn(source[2], spans(0), spans(1));
  return source.map(x => JSON.stringify(x));
}
function run(fn) { return review(load(...change(fn))); }

test("aggregate gains never cancel a lost critical case, even with successful spans", () => {
  const r = review(load(...sample()));
  assert.equal(r.baseline.errors + r.candidate.errors, 0);
  assert.equal(r.baseline.passed, 9);
  assert.equal(r.candidate.passed, 11);
  assert.equal(r.baseline.p95, 1550);
  assert.equal(r.candidate.p95, 980);
  assert.deepEqual(r.allPass, [2,3]);
  assert.equal(r.inconsistent, 1);
  assert.equal(r.paired, 12);
  assert.equal(r.flagged, 1);
  assert.equal(r.decision, "review");
  assert.deepEqual(r.cases[1].reasons, ["critical","lost","floor"]);
  assert.match(junit(r), /tests="5" failures="2"/);
});

test("tuning is reversible, keeps the original plan, and cannot hide a paired loss", () => {
  const source = load(...sample());
  const previous = review(source);
  const tuned = review(source, {...source.rules, minimumPassPercent:0});
  assert.deepEqual(tuned.cases[1].reasons, ["critical","lost"]);
  assert.equal(tuned.modified, true);
  assert.deepEqual(review(source), previous);
  for (const key of ["minimumPassPercent","wallPercent","tokenPercent"]) {
    for (const v of [-1, 1001, null, "0", 1.5, NaN]) {
      assert.throws(() => review(source,{...source.rules,[key]:v}), /plan/);
    }
  }
});

test("ordinal mapping survives shuffled spans and never includes IDs, names, or raw test inputs", () => {
  const [a,b,c] = change((_,x,y) => {
    x.reverse();
    y[1].name = "needle_private";
    y[1].status.message = "needle_private";
    y[1].attributes.push({key:"gen_ai.input.messages",value:{stringValue:"needle_private"}});
  });
  const raw = load(a,b,c);
  assert.deepEqual(review(raw), review(load(...sample())));
  assert.doesNotMatch(JSON.stringify(raw) + JSON.stringify(review(raw)) + junit(review(raw)), /needle_private|0000000000000001|traceId|1760000000000/);
});

test("incomplete pairs, not scored, threshold fail and extras are different findings", () => {
  const r = run(plan => {
    const c = plan.cases[0].trials;
    c[0].b = "ab".repeat(16);
    c[1].after = null;
  });
  assert.equal(r.paired, 11);
  assert.equal(r.candidate.unscored, 2);
  assert.equal(r.candidate.missing, 1);
  assert.equal(r.candidate.p95, null);
  assert.equal(r.candidate.tokens, null);
  assert.deepEqual(r.unassigned,[0,1]);
  assert.deepEqual(r.cases[0].reasons,["missing","unscored"]);
  assert.match(junit(r), /name="coverage"/);
  const extra = run(plan => {
    plan.cases[1].trials.pop();
  });
  assert.deepEqual(extra.unassigned,[1,1]);
  assert.equal(extra.flagged,0);
  assert.equal(extra.decision, "review");
});

test("matching by ordinal or reusing a trace across trials or versions is not permitted", () => {
  assert.throws(() => run(plan => {
    const pair = plan.cases[0].trials;
    pair[1].a = pair[0].a.toUpperCase();
  }), /reuse/);
  const [a,,c] = sample();
  assert.throws(() => load(a,a,c),/reuse/);
  assert.throws(() => run(plan => {plan.cases[0].trials[0].a=null;}),/plan/);
});

test("missing and malformed policy/outcome/case data must not activate defaults", () => {
  for (const fn of [p => {delete p.synthetic;},p => {p.cases[0].critical = 1;},
    p => {p.cases[0].trials = [];}, p => {p.cases[0].trials[1].before = "true";},
    p => {p.cases[0].trials[1].after = 0;}, p => {p.policy.minPassPercent=80;},
    p => {delete p.policy.wallPercent;}, p => {p.cases[0].trials[0].a="0".repeat(32);},
    p => {p.cases[0].trials[0].after = {private:"test"};}]) assert.throws(() => run(fn),/plan/);
  assert.throws(() => load("","","字".repeat(maxPlan / 2)), /limit/);
});

test("non-gating tails cannot hide per-case budget regression or missing model coverage", () => {
  const r = run((plan, x, y) => {
    const ids = plan.cases.map(c => c.trials[0].b);
    y.filter(s => s.traceId === ids[0] && s.name === "chat")[0].attributes.pop();
    y.filter(s => s.traceId === ids[1] && s.name === "chat")[0].attributes[1].value.intValue = "2000";
    const far = y.find(s => s.traceId === ids[2] && !s.parentSpanId);
    far.endTimeUnixNano = String(BigInt(far.startTimeUnixNano) + 2000000000n);
    const broken = y.find(s => s.traceId === ids[3] && s.name === "chat");
    broken.status.code = 2;
    broken.parentSpanId = "ad".repeat(8);
  });
  assert.equal(r.candidate.tokens, null);
  assert.deepEqual(r.cases[0].reasons, ["coverage"]);
  assert.ok(r.cases[1].reasons.includes("tokens"));
  assert.deepEqual(r.cases[2].reasons, ["wall"]);
  assert.deepEqual(r.cases[3].reasons, ["partial","errors"]);
});

test("supports 128 independently identified paired observations with different repeat counts", () => {
  const a = [], b = [], cases = [];
  let n = 0;
  for (const k of [1,2,5,20,100]) {
    const trials = [];
    for (let i=0;i<k;i++) {
      const row = {before:true,after:true};
      for (const [name,target] of [["a",a],["b",b]]) {
        const traceId = (++n).toString(16).padStart(32,"0");
        row[name] = traceId;
        target.push({traceId,spanId:"ff".repeat(8),startTimeUnixNano:"1",
          endTimeUnixNano:String(1 + (i+1)*(name==="a"?1000000:1200000))});
      }
      trials.push(row);
    }
    cases.push({critical:false,trials});
  }
  const pack = spans => JSON.stringify({resourceSpans:[{scopeSpans:[{spans}]}]});
  const plan = {...JSON.parse(sample()[2]), cases, synthetic:false};
  const r = review(load(pack(a),pack(b),JSON.stringify(plan)));
  assert.equal(r.decision,"within_observed_limits");
  assert.equal(r.repeated,4);
  assert.equal(r.paired,128);
  assert.equal(r.cases.at(-1).a.p95,95);
  assert.equal(r.cases.at(-1).b.p95,114);
  assert.equal(r.candidate.tokens,null);
  cases.push(cases[0]);
  assert.throws(() => load(pack(a),pack(b),JSON.stringify(plan)),/limit/);
});

test("inclusive nanosecond and large integer token limits never drift at the exact boundary", () => {
  const engine = require("../web/run-engine.js");
  for (const [base,limit] of [[2000000080n,2400000096n], [7505999378950820n,9007199254740984n]]) {
    const mark = (id, ns) => JSON.stringify({resourceSpans:[{scopeSpans:[{spans:[{
      traceId:id.repeat(32),spanId:"1".repeat(16),startTimeUnixNano:"1000",endTimeUnixNano:String(1000n+ns),
    }]}]}]});
    const manifest = {...JSON.parse(sample()[2]),synthetic:false,cases:[{critical:true,trials:[
      {a:"a".repeat(32),b:"b".repeat(32),before:true,after:true},
    ]}]};
    const first = mark("a",base);
    for (const delta of [0n,1n]) {
      const second = mark("b",limit+delta);
      const r = review(load(first,second,JSON.stringify(manifest)));
      const expected = delta ? ["wall"] : [];
      assert.deepEqual(r.cases[0].reasons,expected);
      assert.equal(r.cases[0].b.p95Ns,Number(limit+delta));
      const single=engine.compare(engine.parse(first)[0],engine.parse(second)[0],20);
      assert.deepEqual(single.reasons,delta ? ["time"] : []);
    }
  }
  assert.equal(engine.over(60000000000000,72000000000000,20),false);
  assert.equal(engine.over(60000000000000,72000000000001,20),true);
});
