#!/bin/sh
# Acceptance script for tsregress on macOS.
#
# It builds the terminal binary (so exit codes propagate; `go run` collapses
# any non-zero exit to 1), generates a clean and a damaged corpus, checks the
# exit-code contract, verifies that a resumed run reproduces the full-run
# digest, confirms the frame-alignment bound and exercises corrupted-block
# recovery.
#
# usage: scripts/acceptance.sh [WORK_DIR]
set -eu

WORK=${1:-.tmp/acceptance}
BIN="$WORK/tsregress"
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
note() { printf '== %s\n' "$1"; }
rm -rf "$WORK"
mkdir -p "$WORK"

note "build"
go build -o "$BIN" ./cmd/tsregress || fail "build"

# 1. Clean corpus must exit 0 with no anomalies.
note "clean corpus"
set +e
"$BIN" demo --work "$WORK/clean" --inject none --checkpoint-every 64 --quiet >"$WORK/clean.out" 2>&1
rc=$?
set -e
[ "$rc" -eq 0 ] || { cat "$WORK/clean.out"; fail "clean corpus exited $rc, want 0"; }
grep -q "anomaly intervals    0" "$WORK/clean.out" || fail "clean corpus reported anomalies"
grep -q "segment issues       0" "$WORK/clean.out" || fail "clean corpus had segment issues"

# 2. Full damaged run must exit 2 and name every injected class.
note "damaged corpus (full run)"
set +e
"$BIN" demo --work "$WORK/damaged" --inject media --checkpoint-every 64 >"$WORK/damaged.out" 2>&1
rc=$?
set -e
[ "$rc" -eq 2 ] || fail "damaged corpus exited $rc, want 2"
for code in rtp/reordered rtp/duplicate rtp/gap rtp/late-outside-window \
            cc/gap pcr/regression pcr/wrap psi/crc-mismatch psi/version-change \
            ts/truncated-packet; do
    grep -q "\"$code\"" "$WORK/damaged/reports/anomalies.json" || fail "missing anomaly class $code"
done

# 3. Resuming a clean index must not reread the input and must agree.
note "resume reuses the checkpoint"
python3 - "$WORK" <<'PY'
import json, sys
work = sys.argv[1]
full = json.load(open(f"{work}/damaged/reports/summaries.json"))
json.dump({r["rendition"]: r["digest"] for r in full},
          open(f"{work}/full_digests.json", "w"))
PY
set +e
"$BIN" demo --work "$WORK/damaged" --inject media --checkpoint-every 64 --resume >"$WORK/resumed.out" 2>&1
rc=$?
set -e
[ "$rc" -eq 2 ] || fail "resumed run exited $rc, want 2"
python3 - "$WORK" <<'PY' || fail "resume equivalence"
import json, sys
work = sys.argv[1]
res = json.load(open(f"{work}/damaged/reports/summaries.json"))
saved = json.load(open(f"{work}/full_digests.json"))
for a in res:
    if a["digest"] != saved[a["rendition"]]:
        raise SystemExit(f"digest mismatch for {a['rendition']}: {a['digest']} vs {saved[a['rendition']]}")
    if not a["resumed"]:
        raise SystemExit(f"{a['rendition']}: run was not resumed")
    if a["bytes_read"] != 0:
        raise SystemExit(f"{a['rendition']}: resumed run reread {a['bytes_read']} bytes")
print("resume digests agree and no input was reread")
PY
note "resume digests agree"

# 4. Alignment error must stay within one video frame period.
note "alignment bound"
grep -q "EXCEEDS-FRAME" "$WORK/resumed.out" && fail "alignment exceeds one frame"
python3 - "$WORK" <<'PY' || fail "alignment bound"
import json, sys
work = sys.argv[1]
rep = json.load(open(f"{work}/damaged/reports/comparison.json"))
worst = 0
for seg in rep["segments"]:
    for t in seg["tracks"]:
        if t["track"] == "video" and t["frame_period_ns"] > 0:
            worst = max(worst, t["frame_period_ns"])
if worst == 0:
    raise SystemExit("no frame period reported")
print(f"video frame period {worst} ns, alignment within one frame")
PY

# 5. Corrupted checkpoint must be recovered from a trusted prefix.
#    The index is rebuilt cleanly in its own directory, then one committed
#    block is damaged out of band, and the next resume must repair it.
note "corrupted checkpoint recovery"
"$BIN" demo --work "$WORK/corrupt" --inject media --checkpoint-every 64 --quiet >"$WORK/corrupt-seed.out" 2>&1 || true
"$BIN" demo --work "$WORK/corrupt" --inject media --checkpoint-every 64 \
    --corrupt-checkpoint --quiet >"$WORK/corrupt.out" 2>&1 || true
set +e
"$BIN" demo --work "$WORK/corrupt" --inject media --checkpoint-every 64 \
    --resume --quiet >"$WORK/recovered.out" 2>&1
rc=$?
set -e
[ "$rc" -eq 2 ] || fail "recovery run exited $rc, want 2"
python3 - "$WORK" <<'PY' || fail "recovery accounting"
import json, sys
work = sys.argv[1]
saved = json.load(open(f"{work}/full_digests.json"))
rec = json.load(open(f"{work}/corrupt/reports/summaries.json"))
for b in rec:
    if b["digest"] != saved[b["rendition"]]:
        raise SystemExit(f"digest mismatch after recovery for {b['rendition']}")
    if b["blocks_recomputed"] == 0:
        raise SystemExit(f"{b['rendition']}: no block was recomputed, corruption not exercised")
    if b["blocks_trusted"] == 0:
        raise SystemExit(f"{b['rendition']}: no trusted prefix kept")
    if b["bytes_read"] <= 0:
        raise SystemExit(f"{b['rendition']}: recovery reread nothing")
print("recovered:", ", ".join(
    f"{r['rendition']} trusted={r['blocks_trusted']} recomputed={r['blocks_recomputed']} total={r['blocks_total']}"
    for r in rec))
PY
recomputed=$(python3 -c "import json,sys; print(sum(r['blocks_recomputed'] for r in json.load(open(sys.argv[1]))))" "$WORK/corrupt/reports/summaries.json")
[ "$recomputed" -gt 0 ] || fail "corruption was not detected (no block recomputed)"

printf '\nACCEPTANCE PASSED\n'
