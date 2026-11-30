#!/usr/bin/env bash
# Acceptance script: builds, tests and runs the demo scenarios from the task
# brief. Exits non-zero if any threshold is missed.
#
# Usage: ./acceptance.sh   (run from the repository root)
set -euo pipefail

fail() { echo "FAIL: $*" >&2; exit 1; }

pass_thresholds() {
  local out=$1
  local av loss p95 segs frame idx digest
  av=$(printf '%s\n' "$out" | sed -n 's/^av_sync_ms=//p')
  loss=$(printf '%s\n' "$out" | sed -n 's/^loss_recovery_rate=//p')
  p95=$(printf '%s\n' "$out" | sed -n 's/^latency_p95_ms=//p')
  segs=$(printf '%s\n' "$out" | sed -n 's/^aligned_segments=//p')
  frame=$(printf '%s\n' "$out" | sed -n 's/^frame_error_max=//p')
  idx=$(printf '%s\n' "$out" | sed -n 's/^index_reused=//p')
  digest=$(printf '%s\n' "$out" | sed -n 's/^manifest_sha256=//p')

  [[ -n "$av" ]] || fail "missing av_sync_ms"
  [[ -n "$loss" ]] || fail "missing loss_recovery_rate"
  [[ -n "$p95" ]] || fail "missing latency_p95_ms"
  [[ -n "$segs" ]] || fail "missing aligned_segments"
  [[ -n "$frame" ]] || fail "missing frame_error_max"
  [[ -n "$digest" ]] || fail "missing manifest_sha256"

  awk -v v="$av" 'BEGIN{exit !(v<=40)}' || fail "av_sync_ms=$av > 40"
  awk -v v="$loss" 'BEGIN{exit !(v>=0.95)}' || fail "loss_recovery_rate=$loss < 0.95"
  awk -v v="$p95" 'BEGIN{exit !(v<=100)}' || fail "latency_p95_ms=$p95 > 100"
  awk -v v="$frame" 'BEGIN{exit !(v<=1.0001)}' || fail "frame_error_max=$frame > 1 frame"
  [[ "$segs" -gt 0 ]] || fail "aligned_segments=$segs"
  grep -q '^corrupt_rejected=2/2$' <<<"$out" || fail "corrupt samples not rejected"
  # Diagnostics go to stderr so stdout carries only the digest.
  echo "  av_sync_ms=$av loss_recovery_rate=$loss latency_p95_ms=$p95 aligned_segments=$segs frame_error_max=$frame index_reused=$idx" >&2
  echo "  manifest_sha256=$digest" >&2
  printf '%s' "$digest"
}

echo "== build =="
go build ./...
echo "== test =="
go test ./...

echo "== demo: continuous =="
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
# Manifest digests include absolute input paths so a reviewer can locate the
# bytes. Every comparison below therefore uses one work directory: the
# continuous run is produced in the same directory after clearing only the
# job state, never a sibling directory.
CONT=$(go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --report stdout --work "$WORK/main" 2>/dev/null)
CONT_DIGEST=$(pass_thresholds "$CONT")
[[ "$CONT_DIGEST" != "" ]] || fail "no digest"

echo "== demo: corrupt input is rejected with source positions =="
CORR=$(go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --work "$WORK/corrupt" 2>&1 >/dev/null || true)
grep -q 'corrupt input: .*@[0-9]' <<<"$CORR" || fail "corrupt input did not print a source position"
echo "  $(grep -c 'corrupt input:' <<<"$CORR") located defects"

echo "== demo: stop after 2 chunks, then resume =="
D="$WORK/main"
rm -rf "$D/index" "$D/checkpoint"
STOP=$(go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --stop-after-chunks 2 --work "$D" 2>/dev/null)
grep -q '^status=stopped' <<<"$STOP" || fail "run did not stop"
RESUMED=$(go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --work "$D" 2>/dev/null)
RES_DIGEST=$(printf '%s\n' "$RESUMED" | sed -n 's/^manifest_sha256=//p')
[[ "$RES_DIGEST" == "$CONT_DIGEST" ]] || fail "resumed digest $RES_DIGEST != continuous $CONT_DIGEST"
grep -q '^index_reused=true$' <<<"$RESUMED" || fail "resume did not reuse the index"
echo "  resumed digest matches continuous run"

echo "== demo: same-path replacement invalidates the index =="
REPL=$(go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --work "$WORK/main" --stop-after-chunks 0 --replace-input 2>/dev/null)
CONT2="$CONT"
grep -q '^index_reused=false$' <<<"$REPL" || fail "replaced input reused the index"
NEW_DIGEST=$(printf '%s\n' "$REPL" | sed -n 's/^manifest_sha256=//p')
OLD_DIGEST=$(printf '%s\n' "$CONT2" | sed -n 's/^manifest_sha256=//p')
[[ "$NEW_DIGEST" != "$OLD_DIGEST" ]] || fail "replacement did not change the manifest digest"
echo "  index_reused=false, digest changed"

echo "== all acceptance checks passed =="
