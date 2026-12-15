'use strict';

const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const net = require('node:net');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const { spawn } = require('node:child_process');
const { once } = require('node:events');
const { setTimeout: sleep } = require('node:timers/promises');

async function main() {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'agent-matrix-browser-'));
  let browser, child;
  try {
    const slot = net.createServer();
    slot.listen(0, '127.0.0.1');
    await once(slot, 'listening');
    const addr = '127.0.0.1:' + slot.address().port;
    await new Promise((resolve) => slot.close(resolve));
    const base = 'http://' + addr;
    const bin = path.resolve(process.env.AGENT_MATRIX_BIN || './agent-matrix');
    child = spawn(bin, [], { cwd: tmp, stdio: 'inherit', env: {
      ...process.env, AGENT_MATRIX_ADDR: addr, AGENT_MATRIX_DB: path.join(tmp, 'db.sqlite'),
      AGENT_MATRIX_ATTACH_DIR: path.join(tmp, 'attachments'), AGENT_MATRIX_BASE_URL: base,
    } });
    const starting = performance.now();
    while (!(await fetch(base + '/healthz').then((r) => r.ok).catch(() => false))) {
      if (performance.now() - starting > 8000) throw new Error('Server failed to start');
      await sleep(100);
    }
    browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
    const page = await browser.newPage({ viewport: { width: 1450, height: 1050 }, acceptDownloads: true });
    page.setDefaultTimeout(9000);
    await page.route('**/*', (route) => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    const pageErrors = [], leaks = [];
    page.on('pageerror', err => pageErrors.push(err.message));
    page.on('request', r => {
      if ((r.url() + (r.postData() || '')).includes('OTLP-PRIVATE')) leaks.push('trace in request');
    });
    await page.goto(base);
    await page.locator('input[autocomplete="username"]').fill('fixture');
    const pwd = crypto.randomBytes(12).toString('hex');
    for (let i = 0; i < 2; ++i) await page.locator('input[type="password"]').nth(i).fill(pwd);
    await page.locator('button[type="submit"]').click();
    await page.locator('.topbar-right').waitFor();
    const enrollment = await (await page.request.post(base + '/api/enrollments', { data: { label: 'fixture' } })).json();
    const agent = await (await page.request.post(base + '/api/register', { data: {
      token: enrollment.token, name: 'PRIVATE-AGENT',
    } })).json();
    const headers = { Authorization: 'Bearer ' + agent.heartbeat_token };
    await page.reload();
    await page.getByRole('button', { name: '新建任务' }).first().click();
    const sheet = page.locator('aside[aria-label="新建任务"]');
    await sheet.locator('input[placeholder="一句话概括任务"]').fill('PRIVATE-TITLE');
    await sheet.locator('textarea').fill('PRIVATE-INSTRUCTION');
    await sheet.locator('label.pick').click();
    await sheet.locator('button.btn.primary.full').click();
    await page.locator('.trow').click();
    const detail = page.locator('aside[aria-label="任务详情"]');
    await detail.getByText('待拉取', { exact: true }).waitFor();
    const { tasks } = await (await page.request.get(base + '/api/agent/tasks', { headers })).json();
    assert.equal(tasks.length, 1); // Inert fixture, no agent commands are executed.
    await detail.getByText('投递未确认', { exact: true }).waitFor();

    async function downloadReceipt() {
      const [file] = await Promise.all([
        page.waitForEvent('download'), detail.getByRole('link', { name: '下载任务回执' }).click(),
      ]);
      assert.match(file.suggestedFilename(), /^tsk_[\w]+-receipt\.json$/);
      const content = fs.readFileSync(await file.path(), 'utf8');
      assert.doesNotMatch(content, /PRIVATE-/);
      assert.ok(!content.includes(agent.heartbeat_token));
      return JSON.parse(content);
    }

    const pending = await downloadReceipt();
    assert.equal(pending.status, 'awaiting_result');
    assert.equal(pending.assignments[0].delivery_evidence, 'delivery_unconfirmed');
    const report = await page.request.post(base + '/api/agent/tasks/' + tasks[0].assignment_id + '/result', {
      headers, data: { status: 'done', result: 'PRIVATE-RESULT' },
    });
    assert.equal(report.status(), 200);
    await detail.getByText('已完成', { exact: true }).waitFor();
    const done = await downloadReceipt();
    assert.equal(done.task_id, pending.task_id);
    assert.equal(done.status, 'done');
    assert.equal(done.assignments[0].delivery_evidence, 'result_reported');
    assert.ok(done.assignments[0].result_reported_at >= done.assignments[0].pull_recorded_at);
    await page.goto(base + '/#/compare');
    const lab = page.locator('.runlab');
    await lab.getByRole('button', { name: '试用示例' }).click();
    await lab.getByText(/需复核.*错误增多/).waitFor();
    await lab.getByText(/最早报告错误/).waitFor();
    assert.equal(await lab.locator('.rl-line').count(), 9);
    if (process.env.RUN_DIFF_SCREENSHOT) {
      await page.locator('.toast.show').waitFor({ state: 'detached' });
      await page.waitForFunction(() => getComputedStyle(document.querySelector('.toast')).opacity === '0');
      await page.screenshot({ path: process.env.RUN_DIFF_SCREENSHOT, fullPage: true });
    }
    await lab.locator('summary').click();
    assert.match(await lab.locator('.rl-op').first().innerText(), /execute_tool/);
    assert.match(await lab.locator('.rl-op').first().innerText(), /错误 0 → 1/);
    await page.setViewportSize({ width: 375, height: 812 });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= 375));
    await lab.getByLabel('只看错误').check();
    assert.equal(await lab.locator('.rl-line').count(), 1);
    await lab.getByRole('button', { name: 'A 基线' }).click();
    assert.equal(await lab.locator('.rl-line').count(), 7);

    async function local(label, text) {
      await lab.getByLabel(label + '文件').setInputFiles({
        name: 'OTLP-PRIVATE.json', mimeType: 'application/json', buffer: Buffer.from(text),
      });
    }
    async function downloadComparison() {
      const [download] = await Promise.all([
        page.waitForEvent('download'), lab.getByRole('button', { name: '导出对比 JSON' }).click(),
      ]);
      const text = fs.readFileSync(await download.path(), 'utf8');
      assert.doesNotMatch(text, /PRIVATE|tsk_|asg_|amh_|traceId|assignment_id|agent_id/);
      return JSON.parse(text);
    }

    // Downloaded receipt and live receipt represent two different moments of the same task.
    await local('基线', JSON.stringify(pending));
    await lab.getByText('投递未确认', { exact: true }).waitFor();
    assert.equal(await lab.getByText(/合成示例/).count(), 0);
    await lab.getByLabel('候选任务').selectOption(done.task_id);
    await lab.getByLabel(/确认两次运行/).check();
    const snapshots = await downloadComparison();
    assert.ok(snapshots.reasons.includes('incomplete'));
    assert.equal(snapshots.candidate.rows[0].state, 'ok');
    assert.equal(snapshots.synthetic, false);

    // Local files must not produce any outgoing data. Only a same-origin worker GET is expected.
    const remote = [];
    const observe = r => {
      if (r.method() !== 'GET' || r.url() !== base + '/run-engine.js') remote.push(r.method() + ':' + new URL(r.url()).pathname);
    };
    page.on('request', observe);
    // Real workers, multitrace selection and a content-bearing raw file.
    const span = (trace, ms) => ({ resourceSpans: [{ scopeSpans: [{ spans: [{
      name: 'OTLP-PRIVATE', traceId: trace.repeat(32), spanId: '1'.repeat(16),
      startTimeUnixNano: '1000000', endTimeUnixNano: String((ms + 1) * 1000000),
      attributes: [{ key: 'gen_ai.input.messages', value: { stringValue: 'OTLP-PRIVATE' } }],
    }] }] }] });
    await local('基线', JSON.stringify(span('a', 50)));
    await lab.getByText(/数据类型不同/).waitFor();
    await local('候选', [span('a', 50), span('b', 65)].map(x => JSON.stringify(x)).join('\n'));
    await lab.getByLabel('候选记录').selectOption({ index: 1 });
    await lab.getByLabel(/确认两次运行/).check();
    await lab.getByText(/需复核.*耗时增加/).waitFor();
    await lab.getByLabel('增幅上限').selectOption({ label: '30%' });
    await lab.getByText('已观测指标未超限').waitFor();
    const diff = await downloadComparison();
    assert.equal(diff.candidate.wallMs, 65);
    assert.equal(diff.thresholdPercent, 30);
    assert.ok(!(await lab.innerText()).includes('OTLP-PRIVATE'));
    await local('候选', 'malformed');
    await lab.getByRole('alert').waitFor();
    assert.ok(await lab.getByRole('button', { name: '导出对比 JSON' }).isDisabled());
    await lab.getByRole('button', { name: '清空' }).click();
    assert.equal(await lab.locator('.rl-line').count(), 0);
    assert.deepEqual(pageErrors, []);
    page.off('request', observe);
    assert.deepEqual(remote, []);
    assert.deepEqual(leaks, []);
    await require("./cohort.browser.cjs")(page,base);
    assert.deepEqual(pageErrors,[]);
    assert.deepEqual(leaks,[]);
    console.log('PASS: Run Diff desktop/mobile -> sample, live receipt, local OTLP, thresholds, sanitized download');
    console.log('PASS: real Chromium -> admin task -> inert pull/report -> two payload-free receipt downloads');
  } finally {
    await browser?.close();
    if (child && child.exitCode === null && child.signalCode === null) {
      const stop = once(child, 'exit'); child.kill('SIGTERM'); await stop;
    }
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

main().catch((err) => { console.error(err); process.exitCode = 1; });
