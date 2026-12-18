# Run Diff · 运行对比

**适合谁：** 想在切换模型、提示词或工作流版本前后，复核开销和错误的自托管团队。它不是评分器，也不采集正在执行的任务。

1. 登录后打开 **运行对比 → 试用示例**。示例 A 为 3.1 秒，B 为 4.8 秒。展开「对比各类操作」看工具错误从 0 到 1、模型调用从 3 到 4；点「只看错误」定位候选的第 6 步。一次报错不代表最终交付失败。
2. 换成真实数据：两侧各选一份 OTLP JSON / JSONL，或各选一项站内任务。第一次选择真实数据会清空两侧示例。多条链路按文件中首次出现的顺序编号，请自己确认是同一项工作、相同采集口径；勾选确认后才计算差异。两边各选同一份 [示例文件](../test/paired-runs.json)，分别用第 1、2 条，也能复现上一步。
3. 选择耗时和 Token 的增幅上限，查看红色「需复核」的原因；导出 JSON 供同事复查。没有完整链路或用量时请先核查采集。回执只能区分任务指派、服务端记录拉取、结果回写，不含内部模型调用。回执与 OTLP 不能混比。
4. 清空或离开页面即可释放对比记录。对外分享前仍应审查时序、拓扑和用量是否敏感。

## Offline CLI / CI

Node 22+ is only for the optional CLI, tests and benchmark, not for the Go service. No npm install, collector, account or model credential is needed for the comparison command. Use the checked-out source, not a downloaded binary.

```sh
# Exit 0: repeat the same synthetic baseline.
node compare-runs.cjs test/paired-runs.json test/paired-runs.json 20 1 1 > control.json
# Exit 2: synthetic candidate has extra errors, wall time and tokens.
node compare-runs.cjs test/paired-runs.json test/paired-runs.json 20 1 2 > review.json
# Real exports: a single run per file, 10% tolerance.
node compare-runs.cjs baseline.json candidate.json 10 > diff.json
```

Arguments: baseline, candidate, optional whole percentage (default 20; 0–1000), and optional **one-based** baseline and candidate trace indexes. Set both indexes for multi-trace files. The operator is responsible for matching the workload and capture scope. Output uses `agent-matrix.run-comparison.v1`; reports are for review, not raw input files. Exit 1 means invalid or incomparable input, not regression. Exit 2 means **review**, not an automatic deployment decision. Exit 0 does not mean delivery passed.

## Data contract

- **OTLP JSON subset.** One JSON export object or up to 256 nonblank JSONL records, each with `resourceSpans[].scopeSpans[].spans[]`. No protobuf, compression, streaming collector, native vendor transcripts or arbitrary logs. Use hex trace/span IDs (32/16 characters), optional hex parent, decimal-string nanosecond timestamps and numeric status codes (0/unset, 1/OK, 2/error). Across records, spans are grouped by trace ID in first-seen trace order. Per input: 4 MiB, 128 traces, 4,096 spans total, observed interval at most 2^53−1 ns per trace. Duplicate span IDs within a trace, cycles and reversed intervals are rejected. Missing parents or more than one root flag an incomplete trace. Sampling gaps cannot always be detected.
- **Metrics.** Observation time is last end minus first start, not the sum of parallel work. Per-operation totals include nested and overlapping durations; do not add them to get wall time. A step's number is its position after chronological sorting. The first error is the earliest recorded error completion, not a root cause. An unset status is not interpreted as OK. Inspect operations marked `other` carefully: only a small allowlist of `gen_ai.operation.name` values is recognized.
- **Token coverage.** Only `chat`, `generate_content`, and `text_completion` calls contribute their `gen_ai.usage.input_tokens` plus `gen_ai.usage.output_tokens` (nonnegative integer counters ≤10¹⁰ per field). Missing either counter on any recognized generation call makes the total unknown. No calls also gives no total. Agent and workflow wrapper counters are excluded. If multiple instrumentation layers record the same model request as separate inference spans, deduplicate upstream. Token counts are not currency, billing records or quality scores.
- **Matrix snapshots.** One [v1 receipt](task-receipt.md) with at least one assignment, up to 4,096. Duration runs from task creation through the latest reported result, or through the snapshot/cancellation for unfinished work, at one-second precision. Cancellation or a missing result requires review. The vertical tick marks a recorded pull, not proof of execution. No inferred internal spans or token usage. Existing agent protocols and SQLite schema are unchanged.
- **Decision.** Review if either side is incomplete, reported errors increase, observed time or known generation tokens exceed the selected relative increase, or recognized generation calls lack comparable token totals. A rise from zero is an increase at any tolerance. Step counts are descriptive. Use repeat measurements and human output checks before approving a workflow change. Uninstrumented activity remains invisible.
- **Local processing.** Files are read in short-lived same-origin browser workers. Choosing an existing task fetches its authenticated receipt; dashboard synchronization continues independently. Run Diff does not post the imported files or retain them in browser storage. The engine projects only operation classes, relative timings, numeric metadata and fixed status labels. IDs, absolute dates, prompts, tools' arguments, names and file paths are not in exported JSON. This is not a general-purpose anonymizer or a signed audit trail. The UI uses an explicit synthetic flag for its built-in demo; the CLI cannot tell whether a user-supplied file is real.

## Verify

```sh
node --test test/run-engine.test.cjs
node test/run-engine-bench.cjs
go test -race -count=1 ./...
go vet ./...
go build -o /tmp/agent-matrix-pilot .
# Requires local Playwright + Chromium; see task-receipt.md for overrides.
AGENT_MATRIX_BIN=/tmp/agent-matrix-pilot node test/browser-receipt.cjs
```

The browser test uses the real Go binary, temporary SQLite, a synthetic inert agent, both receipt paths, an imported OTLP file, a threshold change, an invalid replacement and a downloaded report. During local file comparison it rejects network requests other than loading the worker script. The benchmark times two parses and one comparison on synthetic one-trace exports after three warmups, 30 trials per size. It excludes browser rendering, disk I/O and production capture latency.

## Design evidence

- An [operator on Hacker News](https://news.ycombinator.com/item?id=47602986) described tailing logs for parallel agents and asked how nested agents are tracked. [GitLab's Duo observability request](https://gitlab.com/gitlab-org/modelops/applied-ml/code-suggestions/ai-assist/-/work_items/2405) names step time, failure rates and token usage. These are workflow signals, not purchase orders.
- [OTLP](https://opentelemetry.io/docs/specs/otlp/) and the [GenAI registry](https://github.com/open-telemetry/semantic-conventions-genai/blob/main/docs/registry/attributes/gen-ai.md) define the wire shape and attribute names. These conventions evolve. Run Diff deliberately supports a subset.
- [Langfuse's comparison workflow](https://github.com/langfuse/langfuse-docs/blob/main/content/resources/engineering/golden-dataset-evaluation.mdx), [Hugging Face's trace viewer](https://huggingface.co/docs/hub/agent-traces) and [telemetry.dev on Product Hunt](https://www.producthunt.com/products/telemetry-dev) illustrate adjacent products. Here the narrower tradeoff is a private, no-upload diff instead of a hosted transcript viewer.
- [TraceElephant](https://arxiv.org/abs/2604.22708) studies failure attribution using full execution evidence. This tool intentionally lacks many of those signals, so it never labels the first error as the cause.

### OpenInference inputs

OTLP may use the OpenInference LLM convention. See [the compatibility rules](locked-release-gate.md#openinference-otlp-compatibility) for model counters, precedence and limitations.
