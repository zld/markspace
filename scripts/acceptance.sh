#!/usr/bin/env bash
# Offline acceptance run for mediatrace. Builds the binary, exercises every
# built-in fixture and asserts the documented exit codes and output markers.
set -euo pipefail

cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local
export GOPROXY=off

echo "== go mod tidy =="
go mod tidy
echo "== go build ./... =="
go build ./...
echo "== go test ./... =="
go test ./...

BIN="$(mktemp -d)/trace"
go build -o "$BIN" ./cmd/trace

pass=0
fail=0

# run_case <name> <expected-exit> <grep-pattern> -- <args...>
run_case() {
  local name="$1" want="$2" pattern="$3"; shift 3
  shift # --
  local out rc
  out="$("$BIN" "$@" 2>&1)" || rc=$?
  rc="${rc:-0}"
  if [[ "$rc" != "$want" ]]; then
    echo "FAIL $name: exit $rc want $want"; fail=$((fail+1)); return
  fi
  if ! grep -q "$pattern" <<<"$out"; then
    echo "FAIL $name: output missing /$pattern/"; fail=$((fail+1)); return
  fi
  echo "PASS $name (exit=$rc, /$pattern/ found)"; pass=$((pass+1))
}

echo "== acceptance scenarios =="
run_case normal   0 "items=12 missing=1 duplicates=2" -- \
  rebuild --fixture normal --budget 120 --color-policy mxf --workers 4
run_case damaged  0 "RESYNC_SKIP" -- \
  rebuild --fixture damaged --budget 120 --color-policy mxf --workers 4
run_case boundary 1 "COLOR_AMBIGUOUS" -- \
  rebuild --fixture boundary --budget 120 --workers 4
run_case boundary-policy 0 "validation=PASS" -- \
  rebuild --fixture boundary --budget 120 --color-policy mxf --workers 4
run_case recovery-infeasible 1 "INFEASIBLE" -- \
  rebuild --fixture recovery --budget 120 --color-policy mxf --workers 4
run_case recovery-feasible   0 "validation=PASS" -- \
  rebuild --fixture recovery --budget 200 --color-policy mxf --workers 4
run_case bad-fixture 2 "parameter error" -- \
  rebuild --fixture nope --budget 120
run_case bad-budget  2 "parameter error" -- \
  rebuild --fixture normal --budget 0

echo "== repeat-run stability =="
h1="$("$BIN" rebuild --fixture normal --budget 120 --color-policy mxf --workers 4 | grep sha256)"
h2="$("$BIN" rebuild --fixture normal --budget 120 --color-policy mxf --workers 1 | grep sha256)"
if [[ "$h1" == "$h2" ]]; then
  echo "PASS stable summaries across worker counts"; pass=$((pass+1))
else
  echo "FAIL summary drift"; fail=$((fail+1))
fi

echo "== result: $pass passed, $fail failed =="
[[ "$fail" -eq 0 ]]
