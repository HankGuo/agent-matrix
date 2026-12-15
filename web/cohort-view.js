"use strict";
const CohortView = {
  template: "#cohort-template",
  components: {"run-lab":RunLab},
  data() {
    return {
      sources: [null, null, null], input: null, rules: {}, worker: null, message: "",
      focus: 0, onlyAlerts: false, pair: null,
      names: ["基线 OTLP", "候选 OTLP", "配对与验收 JSON"],
      reasons: { missing:"缺记录", unscored:"无验收", partial:"断链", critical:"关键任务失败", lost:"由过转错",
        floor:"低于及格线", errors:"错误增多", wall:"P95 超限", tokens:"Token 超限", coverage:"Token 不可比" },
      policies: [["minimumPassPercent","各题通过率下限"], ["wallPercent","P95 增幅上限"], ["tokenPercent","Token 增幅上限"]],
    };
  },
  computed: {
    report() { return this.input ? Cohort.review(this.input, this.rules) : null; },
    visible() { return this.report?.cases.filter(c => !this.onlyAlerts || c.reasons.length) || []; },
    current() { return this.visible.find(c => c.number === this.focus) || this.visible[0]; },
    allFiles() { return this.sources.every(Boolean); },
  },
  beforeUnmount() { this.reset(); },
  methods: {
    inspect(trial) {
      const pair = this.input.cases[this.current.number-1].trials[trial-1].map(item => item.run);
      if (!pair.every(Boolean)) return;
      this.pair = {runs: pair, title: "任务 " + this.current.number + " · 第 " + trial + " 次", synthetic:this.input.synthetic};
      this.$nextTick(() => this.$refs.timelines.scrollIntoView({block:"start"}));
    },
    back() {
      this.pair = null;
      this.$nextTick(() => this.$refs.details?.scrollIntoView({block:"nearest"}));
    },
    choose(i, el) {
      const file = el.files[0];
      el.value = "";
      if (!file) return;
      this.invalidate();
      this.sources[i] = file;
    },
    reset() { this.invalidate(); this.sources = [null,null,null]; },
    invalidate() {
      this.worker?.terminate();
      this.worker = this.input = this.pair = null;
      this.message = "";
      this.focus = 0;
      this.onlyAlerts = false;
    },
    load(sample) {
      if (sample) this.reset(); else this.invalidate();
      if (!sample && !this.allFiles) return;
      const files = sample ? Cohort.sample().map(raw => new Blob([raw])) : this.sources;
      const finish = ({projected, error}) => {
        this.worker?.terminate();
        this.worker = null;
        if (!projected) {
          this.message = ({
            otlp:"请使用两份 OTLP 导出，不要使用任务回执。", reuse:"同一条链路被复用，请按每次独立运行重新配对。",
            plan:"验收文件不符合 v1 格式，请下载示例并检查字段、类型与门槛。", worker:"无法启动本地分析，请刷新后重试。",
            limit:"文件、任务或运行数量超出上限。", duplicate:"记录内出现重复步骤。", cycle:"父子步骤出现循环。", time:"时间戳无效。",
          })[error] || "OTLP 文件不可用，请检查 JSON、标识和时间。";
          return;
        }
        this.rules = {...projected.rules};
        this.input = Vue.markRaw(projected);
        this.focus = this.report.cases.find(c => c.reasons.length)?.number || 1;
      };
      try {
        const w = this.worker = Vue.markRaw(new Worker("/cohort-worker.js"));
        w.onmessage = e => { if (w === this.worker) finish(e.data); };
        w.onerror = () => { if (w === this.worker) finish({error:"worker"}); };
        w.postMessage(Vue.toRaw(files));
      } catch { finish({error:"worker"}); }
    },
    display(n, unit = "") {
      return n == null ? "—" : n.toLocaleString("en-US",{maximumFractionDigits:3}) + unit;
    },
    rates(stat) { return stat.passed + "/" + stat.attempts; },
    cells(status, missing) { return missing ? "缺记录" : status == null ? "未判定" : status ? "通过" : "失败"; },
    save(data, file) {
      const link = document.createElement("a");
      link.href = URL.createObjectURL(new Blob([data], {type:file.endsWith(".xml") ? "application/xml" : "application/json"}));
      link.download = "matrix-" + file;
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 1000);
    },
    example(i) { this.save(Cohort.sample()[i], ["demo-A","demo-B","demo-plan"][i] + ".json"); },
    exportReport(xml) {
      const r = this.report;
      if (!r || (xml && r.modified)) return;
      this.save(xml ? Cohort.junit(r) : JSON.stringify(r, null, 2),
        (r.synthetic ? "demo-" : "") + (r.modified ? "scenario-" : "") + "review." + (xml ? "xml" : "json"));
    },
  },
};
