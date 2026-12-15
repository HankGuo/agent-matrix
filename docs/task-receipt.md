# Task receipts: single-team pilot

In the admin console, open **任务 → 任务详情 → 下载任务回执**. Share the downloaded JSON with the team's reviewer instead of sharing screenshots, instructions or results. No agent change or database migration is needed.

- Format: `agent-matrix.task-receipt.v1`; timestamps are Unix seconds. Each assignment includes a round number, opaque IDs, status and evidence. Treat identifiers as internal data.
- `awaiting_pull`: no pull was recorded. `delivery_unconfirmed`: the server recorded a pull, but cannot prove receipt or execution. `result_reported`: the result exists; this is not independent verification of its correctness. `unknown`: insufficient recorded evidence.
- The admin-only endpoint returns a point-in-time snapshot. This is **not** an append-only or tamper-evident audit log. It omits instruction/title, result contents, attachments and their paths, agent names/hosts, and credentials. It cannot reconstruct events no longer stored, such as an earlier pull cleared by a manual requeue. A task deleted before export has no downloadable receipt.
- Pilot with one self-hosted team: ask an operator to send one receipt to a reviewer for each of five unfamiliar runs. Measure time to distinguish a reported result from an unconfirmed delivery, and whether any content needs separate authorization. A sample of public requests is not evidence of willingness to pay.

## Why this first

- [Langfuse discussion #7520](https://github.com/orgs/langfuse/discussions/7520), 2025-06-26, with a 2026-03-26 follow-up: a self-hosted user needs an export to use outside the console.
- [Hermes Agent issue #67544](https://github.com/NousResearch/hermes-agent/issues/67544), 2026-07-19: an operator raised concerns about unmasked trace input/output. This motivates an allowlist instead of exporting payloads and trying to scrub them later.
- [Openbase Product Hunt discussion](https://www.producthunt.com/products/openbase-2): readers asked for auditability without trusting a vague success state. The receipt addresses state evidence, not permission changes or approval tracking.

## Verify locally

```bash
go test -count=1 -run 'TestTaskReceiptEmptyAndCanceled' ./...
go test -count=1 -run 'TestTaskReceiptHTTP' ./...
go test -race -count=1 ./...
go build -o /tmp/agent-matrix-pilot .
# Playwright and Chromium can be installed in a separate test workspace.
AGENT_MATRIX_BIN=/tmp/agent-matrix-pilot node test/browser-receipt.cjs
# Optional overrides: PLAYWRIGHT_MODULE=/path/to/playwright CHROMIUM_PATH=/path/to/chromium
```

The Chromium regression starts the real server with temporary SQLite, initializes the admin, creates a task through the UI, checks downloads before/after a fixture response, and checks that private content is absent. It does not start external agents.
