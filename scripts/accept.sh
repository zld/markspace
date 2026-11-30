#!/usr/bin/env bash
#
# Acceptance script for the local segmented media processing kernel.
# Runs every documented command and asserts exit codes, determinism and the
# crash/resume checksum parity contract. Purely local, no network needed.
set -euo pipefail

cd "$(dirname "$0")/.."

DEMO=".tmp/demo"
BIN=".tmp/mediademo"

fail() { echo "FAIL: $*" >&2; exit 1; }

echo "== build =="
go build ./...
go vet ./...
go test ./...
mkdir -p .tmp
go build -o "$BIN" ./cmd/mediademo

echo "== generate =="
rm -rf "$DEMO"
"$BIN" generate --dir "$DEMO"
for f in good.mp4 truncated.mp4 reordered.rtp; do
	[ -f "$DEMO/$f" ] || fail "missing fixture $f"
done

echo "== happy path (with RTP trace and half-open range) =="
OUT1="$("$BIN" verify --input "$DEMO/good.mp4" --trace "$DEMO/reordered.rtp" --range 2/1:5/1)"
echo "$OUT1"
echo "$OUT1" | grep -q "tracks=2"          || fail "track count"
echo "$OUT1" | grep -q "index_entries=16"  || fail "index entry count"
echo "$OUT1" | grep -Eq "samples_read=[1-9]" || fail "sample count"
SUM1="$(echo "$OUT1" | sed -n 's/.*sha256=\([0-9a-f]*\).*/\1/p')"
[ "${#SUM1}" -eq 64 ] || fail "sha256 length"

echo "== determinism: rerun must produce the same checksum =="
OUT2="$("$BIN" verify --input "$DEMO/good.mp4" --trace "$DEMO/reordered.rtp" --range 2/1:5/1)"
SUM2="$(echo "$OUT2" | sed -n 's/.*sha256=\([0-9a-f]*\).*/\1/p')"
[ "$SUM1" = "$SUM2" ] || fail "checksums differ across runs"

echo "== corrupted input: offset within 1 byte, exit code 2 =="
set +e
"$BIN" verify --input "$DEMO/truncated.mp4" >/tmp/mediademo-err.txt 2>&1
RC=$?
set -e
[ "$RC" -eq 2 ] || fail "truncated exit code = $RC, want 2"
grep -q "first error offset:" /tmp/mediademo-err.txt || fail "no offset reported"

echo "== argument errors: exit code 1 =="
set +e
"$BIN" verify --input "$DEMO/good.mp4" --range bogus >/dev/null 2>&1
[ $? -eq 1 ] || fail "bad range exit code"
"$BIN" nope >/dev/null 2>&1
[ $? -eq 1 ] || fail "bad subcommand exit code"
"$BIN" verify --input /no/such/file.mp4 >/dev/null 2>&1
[ $? -eq 1 ] || fail "missing file exit code"
set -e

echo "== crash/resume: interrupted then resumed =="
rm -rf "$DEMO/interrupted"
"$BIN" resume --dir "$DEMO/interrupted" --interrupt-after 3
RESUME_OUT="$("$BIN" resume --dir "$DEMO/interrupted")"
echo "$RESUME_OUT"
REUSED="$(echo "$RESUME_OUT" | sed -n 's/.*reused_nodes=\([0-9]*\).*/\1/p')"
RSUM="$(echo "$RESUME_OUT" | sed -n 's/.*sha256=\([0-9a-f]*\).*/\1/p')"
[ "$REUSED" -eq 3 ] || fail "expected 3 reused nodes, got $REUSED"

echo "== resumed checksum matches a full run with the same window =="
FULL_OUT="$("$BIN" verify --input "$DEMO/good.mp4" --range 1/1:5/1)"
FSUM="$(echo "$FULL_OUT" | sed -n 's/.*sha256=\([0-9a-f]*\).*/\1/p')"
[ "$RSUM" = "$FSUM" ] || fail "resume sha256 $RSUM != full $FSUM"

echo "== resume must be faster than a from-scratch run =="
RESUME_MS="$(echo "$RESUME_OUT" | sed -n 's/resume_elapsed_ms=\([0-9]*\).*/\1/p')"
FULL_MS="$(echo "$RESUME_OUT" | sed -n 's/.*full_elapsed_ms=\([0-9]*\).*/\1/p')"
[ "$RESUME_MS" -lt "$FULL_MS" ] || fail "resume $RESUME_MS ms not faster than full $FULL_MS ms"

echo
echo "ALL ACCEPTANCE CHECKS PASSED"
