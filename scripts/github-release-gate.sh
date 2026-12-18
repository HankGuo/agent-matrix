#!/usr/bin/env bash
# Called by the composite action; all inputs are data via env, not shell fragments.
set -euo pipefail
case "${MATRIX_ENFORCE:-}" in
  true|false) ;;
  *) echo "enforce must be true or false" >&2; exit 1;;
esac
umask 077
report=$(mktemp "$RUNNER_TEMP/matrix-review.XXXXXX")
code=0
node "$GITHUB_ACTION_PATH/review-cohort.cjs" --locked "$MATRIX_PIN" "$MATRIX_SUITE" \
  "$MATRIX_BASELINE_OTLP" "$MATRIX_BASELINE_OBSERVATIONS" \
  "$MATRIX_CANDIDATE_OTLP" "$MATRIX_CANDIDATE_OBSERVATIONS" > "$report" || code=$?
case "$code" in
  0) status=PASS;;
  2) status=REGRESSION;;
  3) status=INCONCLUSIVE;;
  *) echo "Agent Matrix failed before issuing a gate decision" >&2; exit "$code";;
esac
printf 'status=%s\nreport=%s\n' "$status" "$report" >> "$GITHUB_OUTPUT"
printf 'Agent Matrix locked release gate: %s (enforce=%s)\n' "$status" "$MATRIX_ENFORCE"
if [[ "$MATRIX_ENFORCE" == true ]]; then exit "$code"; fi
