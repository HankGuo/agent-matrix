# Release review / 多次运行验收

For protected releases, use the [locked release gate](locked-release-gate.md) with a suite digest from an independent trusted source. This page describes exploratory cohort review.

**先看结果有没有退步，再看快了多少。** 这里是一台本地审阅器，不运行 Agent、不读取模型回答，也不推断交付质量。验收来自你已有的单元测试、业务规则或人工复核。没有验收数据时用[单次对比](run-diff.md)。

## 亲手复现

1. 启动当前分支的 Go 服务，打开 **运行对比 → 批量验收 → 体验一次关键退步**。也可在登录后访问 [本机入口](http://127.0.0.1:26817/#/cohort)。
2. **合成示例**：两版各 12 次运行，运行通过数 9 → 11，P95 从 1,550 ms 降到 980 ms，Token 从 5,160 降到 3,240。但任务 2 从 3/3 退为 2/3。在第 3 次点「查时间线」，两边调用均未报错，候选的外部验收却失败。先复测这条，而不是因为整体提升而放行。
3. 将各题通过率下限调为 50%。关键失败和由过转错仍在。只能导出标明模拟的摘要，不会改写计划。还原后可导出 JUnit。
4. 下载 A、B、C，查看两份 OTLP 文件与显式配对清单。换成自己的数据，选三份文件，点「本地验收」。切换页面或重置会清空输入。

## Data contract

Use two nonempty, disjoint OTLP JSON/JSONL files, one per workflow version, and a separate JSON manifest. Use the [same OTLP subset](run-diff.md#data-contract) as Run Diff. Per version: ≤4 MiB, 128 traces and 4,096 spans. The manifest must be UTF-8 JSON ≤128 KiB with 1–128 tasks and ≤128 total pairs. **No automatic pairing by file position, time or span name.** One task may need one attempt; another may need ten.

Here is the full schema by example. The IDs below are illustrative. Use the actual IDs recorded by your external test harness. Freeze the case order, number of trials, acceptance rubric and thresholds before generating the two exports.

```json
{
  "schema": "agent-matrix.cohort.v1",
  "synthetic": true,
  "policy": {"wallPercent": 20, "tokenPercent": 20, "minimumPassPercent": 80},
  "cases": [
    {
      "critical": true,
      "trials": [
        {"a": "11111111111111111111111111111111", "b": "22222222222222222222222222222222", "before": true, "after": false},
        {"a": "33333333333333333333333333333333", "b": null, "before": true, "after": null}
      ]
    }
  ]
}
```

- Each trial matches the **same test input**, versioned rubric and repeat slot, not necessarily the same random response. An entirely empty side is an input error (exit 1), not a set of missing pairs. Use a distinct 32-hex-digit nonzero trace ID for each side of each trial. Set an unavailable ID and its outcome to null. Score with true, false or null (unscored). Null is not a pass. Extra fields are rejected. Case and trial numbers are one-based positions in this plan; keep a private lookup table for human-readable titles.
- Set synthetic to false only for your own non-demo run. Labels, input equivalence, export completeness and authenticity are your responsibility. Omitting the same task from both exports **and** the plan cannot be detected. Do not publish raw inputs. A Trace ID is not a signature.
- Review each task independently. A critical task with any candidate failure, any pass-to-fail pair (including non-critical tasks), an increase in error spans, or a candidate pass rate below minimumPassPercent calls for review. Only use a lower floor if tolerated failures are intentional. A noncritical failure present in both versions may be within this policy.
- Missing/unscored evidence, incomplete parent trees, missing token coverage on a recognized generation call, or generation calls seen on only one side of a pair also require review. Unassigned traces are counted separately and block a clean result. Operations not in the allowlist can be invisible to token accounting. No recognized calls on either side means tokens unavailable, not zero; this alone does not block non-model work.
- Per task, compare nearest-rank P95 wall time and summed measured generation tokens with relative increase limits (whole 0–1000 percent; equal to limit is allowed). Minimum pass rate is an integer 0–100. Wall budgets compare exact integer nanoseconds by cross multiplication; the UI renders rounded milliseconds. P95 is often the maximum for small cohorts. All-attempt success counts observed tasks, not an estimator for a future run. Overall attempt counts weight repeated tasks more heavily; the all-pass count weights each task once. Avoid comparing suites with different repeat schedules.
- The worker discards IDs, filenames, text and original clocks. The JSON review includes ordinal results, errors, counts, timings and policy. These may still be confidential. Dashboard sync is independent. No external collector, charge, hosted dataset, deployment action or network judge is added.

## CI with Node 22+

```sh
# Synthetic example: deliberate exit 2, with a lost critical task.
node review-cohort.cjs --demo > review.json
# Bring your own acceptance evidence:
node review-cohort.cjs A.jsonl B.jsonl plan.json > review.json
node review-cohort.cjs A.jsonl B.jsonl plan.json --junit > release.xml
```

Status **0** means a non-demo suite within observed limits, **1** means invalid inputs (no report), **2** means review or synthetic. Summaries do not certify the deployment. JUnit contains one testcase per task plus markers for unmatched records or synthetic evidence. CLI and dashboard share the reducer. Keep raw artifacts private and capture nonzero status in CI, even when using a test report parser.

Illustrative GitLab CI job, assuming your prior job provides the three local files and Node 22+:

```yaml
review:
  script:
    - node review-cohort.cjs A.jsonl B.jsonl plan.json --junit > release.xml
  artifacts:
    when: always
    reports:
      junit: release.xml
```

## Why this shape

- [Langfuse comparisons](https://langfuse.com/docs/evaluation/experiments/compare-experiments) support dataset runs, annotations and trace inspection. A [user explicitly asked for comparisons outside managed datasets](https://github.com/langfuse/langfuse/issues/3259). This much narrower path reviews locally exported data and ordinal outcomes instead. No managed datasets, judge, shared review or labeling UI.
- [Promptfoo users](https://github.com/promptfoo/promptfoo/issues/9700) requested different repeat counts per case. [τ-bench](https://arxiv.org/abs/2406.12045) studies consistency over multiple trials. Here we show literal observed successes and mixed outcomes, not the benchmark's statistical estimator.
- [OpenTelemetry's agent harness](https://opentelemetry.io/blog/2026/agent-harness-genai-instrumentation/) describes GenAI instrumentation. [GitLab's JUnit docs](https://docs.gitlab.com/ci/testing/unit_test_reports/) explain artifact display and unique names. This is not a vendor integration or a claim of independent certification.

## Verification

```sh
npm ci --ignore-scripts
npm test
npm run test:otel
go test -race -count=1 ./...
go vet ./...
go build -o /tmp/agent-matrix-review .
npx --no-install playwright install chromium
# Optional: PLAYWRIGHT_MODULE and CHROMIUM_PATH for existing local installations.
AGENT_MATRIX_BIN=/tmp/agent-matrix-review npm run test:browser
```

Tests include shuffled batches, duplicate IDs, out-of-plan traces, missing evidence, mixed repeat counts up to the 128-pair boundary, strict numeric limits, privacy checks, CLI exit statuses, and Chromium through the real embedded dashboard. The browser checks local files against CLI output, attempts a damaged replacement and observes no uploads for the local flow. They do not test external model quality or a real hosted CI provider.

### Generate the three inputs from a real JS SDK

[This runnable harness](../examples/paired-otel.cjs) instruments a local arithmetic fixture with an in-memory OpenTelemetry JS exporter. It intentionally gets one answer wrong despite successful execution. No inference, network exporter, or production traffic. In your own harness, freeze case and repeat slots ahead of time and record each trace ID together with its independent assertion; do not match by export order.

```sh
npm ci --ignore-scripts
D=$(mktemp -d)
node examples/paired-otel.cjs "$D/exports"
node review-cohort.cjs "$D/exports/A.json" "$D/exports/B.json" "$D/exports/plan.json" --junit
# Deliberate exit 2. Do not commit these local exports.
```

GitHub Actions now runs the JavaScript unit suite, CLI integration suite, the SDK example, and the real embedded dashboard in Chromium alongside the existing Go checks. Passing these checks verifies the release-review implementation, not external agent quality.
