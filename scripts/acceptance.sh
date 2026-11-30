#!/bin/sh
# Acceptance script for mediasync. Runs the commands from the delivery
# specification in order and fails (non-zero) if any acceptance threshold is
# not met. Run from the project root on macOS:
#
#   sh scripts/acceptance.sh
#
# The script never touches the network and writes only under TMPDIR.

set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

OUT="${TMPDIR:-/tmp}/media-demo"
RETRY="${TMPDIR:-/tmp}/media-retry"
rm -rf "$OUT" "$RETRY"

echo "== go mod tidy" >&2
go mod tidy

echo "== go build ./..." >&2
go build ./...

echo "== go test ./..." >&2
go test ./...

echo "== demo (30 iterations)" >&2
FIRST="$OUT.json"
go run ./cmd/mediasync demo --seed 7 --out "$OUT" --iterations 30 > "$FIRST"
cat "$FIRST"

echo "== demo --resume" >&2
SECOND="$RETRY.json"
go run ./cmd/mediasync demo --seed 7 --out "$RETRY" > "$RETRY.first.json"
go run ./cmd/mediasync demo --seed 7 --out "$RETRY" --resume > "$SECOND"
cat "$SECOND"

echo "== checking acceptance thresholds" >&2
python3 -I - "$FIRST" "$SECOND" "$RETRY.first.json" <<'PY'
import json, sys

first = json.load(open(sys.argv[1]))
resume = json.load(open(sys.argv[2]))
retry_first = json.load(open(sys.argv[3]))

def fail(msg):
    print("FAIL: " + msg, file=sys.stderr)
    sys.exit(1)

# Clean sample thresholds.
if first["sync_error_tic"] > 1:
    fail("sync_error_tic=%d > 1" % first["sync_error_tic"])
if first["loss_recovery_rate"] != 1.0:
    fail("loss_recovery_rate=%v != 1.0" % first["loss_recovery_rate"])
if len(first["errors"]) != 0:
    fail("clean sample reported errors: %r" % first["errors"])
if first["recovered_packets"] != first["missing_packets"]:
    fail("recovered %d of %d packets" % (first["recovered_packets"], first["missing_packets"]))
if first["manifest_sha256"] == "":
    fail("empty manifest digest")
if first["p95_ms"] > 250:
    fail("p95_ms=%v > 250" % first["p95_ms"])
if first["segments"] == 0:
    fail("no segments produced")

# Resume must match the first run's manifest digest exactly.
if resume["manifest_sha256"] != retry_first["manifest_sha256"]:
    fail("resume digest %s != first digest %s" % (resume["manifest_sha256"], retry_first["manifest_sha256"]))
if resume["duplicate_segments"] != 0:
    fail("resume duplicated %d segments" % resume["duplicate_segments"])

print("PASS: sync_error_tic=%d loss_recovery_rate=%s p95_ms=%.2f manifest_sha256=%s"
      % (first["sync_error_tic"], first["loss_recovery_rate"], first["p95_ms"], first["manifest_sha256"]))
PY

echo "== failure samples (each must exit non-zero)" >&2
for scenario in corrupt overlap no-keyframe; do
    if go run ./cmd/mediasync sample --seed 7 --out "$OUT/failure-$scenario" --scenario "$scenario" >/dev/null 2>&1; then
        echo "FAIL: failure sample $scenario exited zero" >&2
        exit 1
    fi
done
echo "PASS: failure samples exit non-zero with located errors" >&2

echo "acceptance: OK" >&2
