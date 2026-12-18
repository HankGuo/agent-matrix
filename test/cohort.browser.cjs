"use strict";
// Invoked in the logged-in, temporary real dashboard by browser-receipt.cjs.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const engine = require("../web/cohort.js");
const gate = require("../web/release-gate.js");
const {fixture} = require("./locked-fixture.cjs");

module.exports = async function cohortBrowser(page, base) {
  await page.setViewportSize({width:1440, height:1040});
  const outbound = [];
  const probe = r => {
    if (r.method() !== "GET" || new URL(r.url()).origin !== base ||
        !["/cohort-worker.js","/cohort.js","/run-engine.js","/release-gate.js"].includes(new URL(r.url()).pathname)) {
      outbound.push(r.method() + ":" + new URL(r.url()).pathname);
    }
  };
  page.on("request", probe);
  const click = name => page.getByRole("button",{name,exact:true}).click();
  const download = async name => {
    const [file] = await Promise.all([page.waitForEvent("download"),click(name)]);
    return fs.readFile(await file.path(), "utf8");
  };
  await click("批量验收");
  await page.waitForURL(base + "/#/cohort");
  const hub = page.locator(".cohort");
  await click("体验一次关键退步");
  await hub.getByText("需复核 · 1/4 项预警").waitFor();
  assert.equal(await hub.locator(".cg-lost").count(),1);
  if (process.env.COHORT_SCREENSHOT) {
    await page.waitForFunction(() => getComputedStyle(document.querySelector(".toast")).opacity === "0");
    await page.screenshot({path:process.env.COHORT_SCREENSHOT,fullPage:true});
  }
  await hub.getByLabel("仅预警").check();
  assert.equal(await hub.locator(".cg-task").count(),1);
  await hub.locator(".cg-lost button").click();
  await hub.getByText(/任务 2 · 第 3 次/).waitFor();
  assert.equal(await hub.locator(".rl-line").count(),2);
  const example = JSON.parse(await download("导出对比 JSON"));
  assert.equal(example.synthetic,true);
  assert.equal(example.candidate.wallMs,980);
  await click("← 返回批量验收");
  await page.setViewportSize({width:360,height:780});
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await hub.getByLabel("各题通过率下限").selectOption({label:"50%"});
  assert.ok(await hub.getByRole("button",{name:"JUnit XML"}).isDisabled());
  const scenario = JSON.parse(await download("下载摘要 JSON"));
  assert.equal(scenario.modified,true);
  assert.deepEqual(scenario.cases[1].reasons,["critical","lost"]);
  await click("还原验收规则");
  const data = [];
  for (const label of ["A","B","C"]) data.push(await download("下载示例 "+label));
  assert.deepEqual(data,engine.sample());
  await click("重置");
  const files = ["基线 OTLP","候选 OTLP","配对与验收 JSON"];
  const change = (i, text) => hub.getByLabel(files[i],{exact:true}).setInputFiles({
    name:"OTLP-PRIVATE.json", mimeType:"application/json", buffer:Buffer.from(text),
  });
  data[0] = data[0].replace(/invoke_agent/g,"OTLP-PRIVATE");
  const plan = JSON.parse(data[2]);
  plan.synthetic = false;
  plan.cases[1].trials[2].after = true;
  data[2] = JSON.stringify(plan);
  for (let i=0;i<data.length;i++) await change(i,data[i]);
  await click("本地验收");
  await hub.getByText("已观测指标达标 · 0/4 项预警").waitFor();
  const report = engine.review(engine.load(...data));
  const json = await download("下载摘要 JSON");
  assert.doesNotMatch(json + await hub.innerText(), /OTLP-PRIVATE|00000000000000001|traceId/);
  assert.deepEqual(JSON.parse(json),report);
  assert.equal(await download("JUnit XML"), engine.junit(report));
  // A valid but incomplete export is different from a malformed replacement.
  const candidate = JSON.parse(data[1]);
  const scope = candidate.resourceSpans[0].scopeSpans[0];
  const missing = plan.cases[1].trials[2].b;
  scope.spans = scope.spans.filter(span => span.traceId !== missing);
  await change(1,JSON.stringify(candidate));
  await click("本地验收");
  await hub.getByText("需复核 · 1/4 项预警").waitFor();
  const incomplete = JSON.parse(await download("下载摘要 JSON"));
  assert.equal(incomplete.candidate.missing,1);
  assert.ok(incomplete.cases[1].reasons.includes("missing"));
  await change(2,"OTLP-PRIVATE-missing");
  assert.equal(await hub.getByRole("button",{name:"下载摘要 JSON"}).count(),0);
  await click("本地验收");
  await hub.getByRole("alert").waitFor();
  await click("重置");
  assert.equal(await hub.getByRole("alert").count(),0);
  const locked = hub.getByLabel("锁定证据门禁");
  await locked.locator("summary").click();
  const pinInput = locked.getByLabel("锁定套件 SHA-256", {exact:true});
  const load = async options => {
    const {pin,files} = fixture(options);
    await pinInput.fill(pin);
    const labels = ["套件锁","基线 OTLP 原件","基线观察清单","候选 OTLP 原件","候选观察清单"];
    for (let i=0;i<files.length;i++) {
      await locked.getByLabel(labels[i], {exact:true}).setInputFiles({
        name:"OTLP-PRIVATE.json", mimeType:"application/json", buffer:files[i],
      });
    }
    await click("验证锁定证据");
    return gate.review(files,pin);
  };
  for (const [status, options] of [["PASS",{openInference:true}],["REGRESSION",{regression:true,openInference:true}],["INCONCLUSIVE",{omit:true}]]) {
    const expected = await load(options);
    await locked.getByText("锁定门禁 · " + status, {exact:true}).waitFor();
    const raw = await download("下载锁定门禁报告");
    assert.deepEqual(JSON.parse(raw),expected);
    assert.doesNotMatch(raw + await locked.innerText(), /OTLP-PRIVATE|example-private|traceId/);
  }
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await pinInput.fill("0".repeat(64));
  assert.equal(await locked.getByRole("button",{name:"下载锁定门禁报告"}).count(),0);
  await click("验证锁定证据");
  await locked.getByText("套件锁字节不吻合", {exact:true}).waitFor();
  assert.deepEqual(outbound,[]);
  page.off("request",probe);
  console.log("PASS: release review → shuffled OTLP, missed critical result, trace drill-down, offline inputs → CLI-identical JSON/JUnit, mobile, missing trace and invalid input reset (no uploads)");
};
