#!/usr/bin/env bash
# Acceptance script for the mediarc media-processing kernel.
# Runs the full local sequence required by the project contract:
# dependency tidy, build, module tests, the deterministic demo and the
# cross-stage fault suite. Purely local; no network access is performed beyond
# the module proxy already used by `go mod tidy`.
set -euo pipefail

cd "$(dirname "$0")/.."

DEMO_DIR="${DEMO_DIR:-/tmp/mediarc-demo}"
BAD_DIR="${BAD_DIR:-/tmp/mediarc-bad}"
SEED="${SEED:-17}"

echo "== go mod tidy =="
go mod tidy

echo "== go build ./... =="
go build ./...

echo "== go test ./... =="
go test ./...

echo "== demo (seed ${SEED}) =="
rm -rf "${DEMO_DIR}" "${DEMO_DIR}-rerun"
go run ./cmd/mediarc demo --out "${DEMO_DIR}" --seed "${SEED}" >/dev/null
go run ./cmd/mediarc demo --out "${DEMO_DIR}-rerun" --seed "${SEED}" >/dev/null

FIRST="$(grep '^manifest_sha256=' "${DEMO_DIR}/report.txt")"
SECOND="$(grep '^manifest_sha256=' "${DEMO_DIR}-rerun/report.txt")"
if [[ "${FIRST}" != "${SECOND}" ]]; then
  echo "manifest digest mismatch across reruns:" >&2
  echo "  ${FIRST}" >&2
  echo "  ${SECOND}" >&2
  exit 1
fi
echo "deterministic manifest confirmed: ${FIRST}"

echo "== verify fault suite =="
rm -rf "${BAD_DIR}"
go run ./cmd/mediarc verify --out "${BAD_DIR}" --seed "${SEED}" \
  --inject truncated-box,duplicate,burst-loss,bad-offset

echo
echo "ALL ACCEPTANCE STEPS PASSED"
