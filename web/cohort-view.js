"use strict";
const CohortView = {
  template: "#cohort-template",
  components: {"run-lab":RunLab},
  data() {
    return {
      sources: [null, null, null], input: null, rules: {}, worker: null, message: "",
      focus: 0, onlyAlerts: false, pair: null,
      gateFiles: [null,null,null,null,null], gatePin: "", gateWorker: null, gateResult: null, gateError: "",
      gateNames: ["套件锁", "基线 OTLP 原件", "基线观察清单", "候选 OTLP 原件", "候选观察清单"],
      gateReasons: {
        "suite-pin":"缺独立校验值", "suite-digest":"套件锁字节不吻合", "suite-format":"套件锁格式无效",
        "same-version":"两侧版本和配置相同", "suite-policy":"政策门槛格式无效", "evidence-format":"观察清单格式无效",
        "evidence-binding":"清单未绑定到本次比较", "evidence-unexpected-slot":"重复或未计划的试验",
        "export-digest":"OTLP 原件与观察清单不符", "otlp-unusable":"OTLP 不可用或链路重复",
        "unassigned-trace":"存在未登记链路", "incomplete-observations":"观察数据不完整",
        "required-model-spans-missing":"必需的模型调用未被观测", "demo":"演示不可放行",
        "input-limit":"文件缺失或超出上限", "input-unavailable":"无法验证文件",
      },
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
    reset() {
      this.invalidate();
      this.sources = [null,null,null];
      this.invalidateGate();
      this.gateFiles = [null,null,null,null,null];
      this.gatePin = "";
    },
    invalidateGate() {
      this.gateWorker?.terminate();
      this.gateWorker = this.gateResult = null;
      this.gateError = "";
    },
    chooseGate(i, el) {
      const file = el.files[0];
      el.value = "";
      if (!file) return;
      this.invalidateGate();
      this.gateFiles[i] = file;
    },
    async verifyGate() {
      this.invalidateGate();
      const finish = ({locked, error}) => {
        this.gateWorker?.terminate();
        this.gateWorker = null;
        this.gateResult = locked || null;
        this.gateError = error ? "本地验证不可用；请使用本机或受信任 HTTPS 下的新版浏览器，或运行 CLI。" : "";
      };
      try {
        const worker = this.gateWorker = Vue.markRaw(new Worker("/cohort-worker.js"));
        worker.onmessage = e => { if (worker === this.gateWorker) finish(e.data); };
        worker.onerror = () => { if (worker === this.gateWorker) finish({error:"worker"}); };
        worker.postMessage({mode:"locked", pin:this.gatePin, files:Vue.toRaw(this.gateFiles)});
      } catch { finish({error:"worker"}); }
    },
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
