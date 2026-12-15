/* Dashboard adapter. Raw trace files go straight into short-lived local workers. */
"use strict";

function exampleRun(candidate) {
  const ts = ms => String(1750000000000000000n + BigInt(ms) * 1000000n);
  const id = n => String(n).padStart(16, "0");
  function span(n, parent, op, start, end, tokens, failed) {
    const attributes = [{ key: "gen_ai.operation.name", value: { stringValue: op } }];
    if (tokens) ["input", "output"].forEach((k, i) => attributes.push({
      key: "gen_ai.usage." + k + "_tokens", value: { intValue: String(tokens[i]) },
    }));
    return { traceId: id(candidate ? 2 : 1).repeat(2), spanId: id(n),
      parentSpanId: parent ? id(parent) : "", name: op, startTimeUnixNano: ts(start),
      endTimeUnixNano: ts(end), status: { code: failed ? 2 : 1 }, attributes };
  }
  const spans = [
    span(1, null, "invoke_workflow", 0, candidate ? 4800 : 3100),
    span(2, 1, "invoke_agent", 120, candidate ? 3400 : 1920),
    span(3, 2, "chat", 190, 810, [420, 140]),
    span(4, 2, "execute_tool", 820, candidate ? 2160 : 1090, null, candidate),
    span(5, 1, "invoke_agent", 220, 1540),
    span(6, 5, "chat", 330, 1480, [340, 110]),
    span(7, 1, "chat", candidate ? 3600 : 2080, candidate ? 4620 : 2870, [530, 160]),
  ];
  if (candidate) spans.push(span(8, 2, "execute_tool", 2190, 2470), span(9, 2, "chat", 2480, 3330, [720, 230]));
  return new Blob([JSON.stringify({ resourceSpans: [{ scopeSpans: [{ spans }] }] })]);
}

function newSlot() { return { runs: [], selected: 0, loading: false, error: "", origin: "" }; }
const RunLab = {
  template: "#run-lab-template",
  props: { tasks: Array, inspection: Object },
  created() {
    if (this.inspection) {
      this.slots = this.inspection.runs.map(run => ({...newSlot(), runs:[run]}));
      this.paired = true;
      this.demo = this.inspection.synthetic;
      this.active = 1;
    }
  },
  data() {
    return { slots: [newSlot(), newSlot()], workers: Vue.markRaw([null, null]),
      requests: Vue.markRaw([null, null]), demo: false, threshold: 20, paired: false,
      active: 0, page: 0, failures: false,
      metrics: [["wallMs", "观察时长"], ["tokens", "生成调用输入 + 输出"], ["errors", "错误步骤"], ["steps", "全部步骤"]],
      findings: { time: "耗时增加", tokens: "Token 增加", errors: "错误增多", coverage: "Token 记录不全", incomplete: "链路或结果不完整" },
      states: { ok: "已报告完成", error: "错误", unset: "未标状态", pending: "待拉取", unconfirmed: "投递未确认", canceled: "取消" },
    };
  },
  computed: {
    runs() { return this.slots.map(s => s.runs[s.selected]); },
    current() { return this.runs[this.active]; },
    both() { return this.runs.every(Boolean); },
    mixed() { return this.both && this.runs[0].source !== this.runs[1].source; },
    comparison() {
      return this.both && this.paired && !this.mixed
        ? RunEngine.compare(this.runs[0], this.runs[1], this.threshold) : null;
    },
    filtered() { return this.current?.rows.filter(row => !this.failures || row.state === "error") || []; },
    visible() { return this.filtered.slice(this.page * 16, (this.page + 1) * 16); },
    scale() { return Math.max(...this.runs.map(r => r?.wallMs ?? 0), 0.000001); },
  },
  beforeUnmount() { this.clear(); },
  methods: {
    clear() {
      this.demo = false;
      this.abort(0);
      this.abort(1);
      this.slots = [newSlot(), newSlot()];
      this.show(0);
      this.paired = false;
    },
    abort(i) {
      this.workers[i]?.terminate();
      this.requests[i]?.abort();
      this.workers[i] = this.requests[i] = null;
    },
    show(i) { this.active = i; this.page = 0; this.failures = false; },
    select(i) { this.paired = false; this.show(i); },
    num(n) { return n.toLocaleString("en-US", { maximumFractionDigits: 3 }); },
    duration(n) {
      if (n > 0 && n < 0.001) return "<0.001 ms";
      return n < 1000 ? this.num(n) + " ms" : this.num(n / 1000) + " s";
    },
    value(run, key) {
      if (!run || run[key] == null) return "—";
      return key === "wallMs" ? this.duration(run[key]) : this.num(run[key]);
    },
    pair(stat, key) {
      const render = value => value == null ? "—" : key === "durationMs" ? this.duration(value) : this.num(value);
      return render(stat.baseline[key]) + " → " + render(stat.candidate[key]);
    },
    delta(key) {
      const [a, b] = this.runs.map(r => r[key]);
      if (a == null || b == null) return "不可比";
      const change = b - a;
      if (change === 0) return "无变化";
      return (change > 0 ? "+" : "−") + (a ? this.num(Math.abs(change / a * 100)) + "%"
        : this.value({ [key]: Math.abs(change) }, key));
    },
    sample() {
      this.clear();
      this.demo = true;
      this.load(0, exampleRun(false), "演示");
      this.load(1, exampleRun(true), "演示");
      this.paired = true;
    },
    fromFile(i, input) {
      const file = input.files[0];
      input.value = "";
      if (!file) return;
      if (this.demo) this.clear();
      this.load(i, file, "本地文件");
    },
    async fromTask(i, input) {
      const id = input.value, ordinal = input.selectedIndex;
      input.value = "";
      if (!/^tsk_[a-f0-9]+$/.test(id)) return;
      if (this.demo) this.clear();
      this.abort(i);
      this.select(i);
      this.slots[i] = { ...newSlot(), loading: true };
      const controller = this.requests[i] = new AbortController();
      try {
        const r = await fetch("/api/tasks/" + id + "/receipt", { signal: controller.signal });
        if (!r.ok) throw new Error();
        const blob = await r.blob();
        if (!controller.signal.aborted) this.load(i, blob, "任务 #" + ordinal);
      } catch {
        if (!controller.signal.aborted) this.slots[i] = { ...newSlot(), error: "无法读取回执，请检查登录状态和任务是否存在。" };
      }
    },
    load(i, blob, origin) {
      this.abort(i);
      this.select(i);
      this.slots[i] = { ...newSlot(), loading: true };
      const finish = ({ runs, code }) => {
        this.abort(i);
        const errors = { limit: "超出大小或步骤限制。", duplicate: "步骤 ID 重复，请检查文件。", time: "时间戳不一致或区间过大。",
          cycle: "父子关系出现循环。", format: "无法识别，请使用 OTLP JSON 或任务回执。", worker: "无法启动本地分析，请刷新后重试。" };
        this.slots[i] = { ...newSlot(), origin, runs: runs || [], error: errors[code] || "" };
        if (!runs && !this.current && this.runs[1 - i]) this.show(1 - i);
        if (runs && !this.current && !this.slots[this.active].loading) this.show(i);
      };
      try {
        const worker = this.workers[i] = new Worker("/run-engine.js");
        worker.onmessage = e => { if (this.workers[i] === worker) finish(e.data); };
        worker.onerror = () => { if (this.workers[i] === worker) finish({ code: "worker" }); };
        worker.postMessage(blob);
      } catch { finish({ code: "worker" }); }
    },
    save() {
      if (!this.comparison) return;
      const data = { ...this.comparison, synthetic: this.demo };
      const link = document.createElement("a");
      link.href = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], { type: "application/json" }));
      link.download = "agent-matrix-" + (this.demo ? "demo-" : "") + "comparison.json";
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 1000);
    },
  },
};
