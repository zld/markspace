#!/usr/bin/env bash
# Reproduce the full offline acceptance sequence for mediacore.
# Runs entirely locally: no network access and no external media files.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FIX_DIR="${FIX_DIR:-/tmp/mc-fixtures}"
OUT_DIR="${OUT_DIR:-/tmp/mc-out}"
BAD_DIR="${BAD_DIR:-/tmp/mc-bad}"
BIN="${BIN:-/tmp/mediacore}"

cd "$ROOT"

echo "== go mod tidy =="
go mod tidy

echo "== build =="
go build -o "$BIN" ./cmd/mediacore

echo "== go test ./... =="
go test ./...

echo "== fixtures =="
"$BIN" fixture --dir "$FIX_DIR" --case all

echo "== valid run =="
rm -rf "$OUT_DIR"
"$BIN" run --input "$FIX_DIR/valid.webm" --output "$OUT_DIR" \
  --rate 48000 --layout stereo --lufs -18 --report

echo "== corrupt run (expect exit code 2) =="
rm -rf "$BAD_DIR"
set +e
"$BIN" run --input "$FIX_DIR/truncated-vint.webm" --output "$BAD_DIR" --report
code=$?
set -e
if [[ $code -ne 2 ]]; then
  echo "FAIL: expected exit code 2, got $code" >&2
  exit 1
fi
echo "corrupt run exited with expected code 2"

echo "== resume / replacement run =="
cp "$FIX_DIR/valid.webm" /tmp/mc-resume-input.webm
"$BIN" run --input /tmp/mc-resume-input.webm --output "$OUT_DIR" --resume --report
cp "$FIX_DIR/replace.webm" /tmp/mc-resume-input.webm
"$BIN" run --input /tmp/mc-resume-input.webm --output "$OUT_DIR" --resume --report

echo
echo "ALL ACCEPTANCE STEPS COMPLETED"
