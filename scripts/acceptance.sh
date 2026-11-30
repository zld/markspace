#!/bin/sh
# Acceptance script for the local media processing kernel.
#
# Runs the documented sequence from the project root and asserts the output
# contract. Exit codes: 0 all checks passed; 1 a check failed.
#
# Note: `go run` reports every non-zero program exit as status 1, so the
# 2/3 exit-code contract is asserted on a built binary. The exact `go run`
# invocations from the documentation are also executed, but only their
# output is asserted.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

WORK=".tmp/acceptance"
rm -rf "$WORK"
mkdir -p "$WORK/bin"

fail() {
	echo "ACCEPTANCE FAILED: $*" >&2
	exit 1
}

expect_status() {
	want=$1
	got=$2
	label=$3
	[ "$got" -eq "$want" ] || fail "$label: exit $got, want $want"
	echo "ok: $label (exit $got)"
}

expect_line() {
	pattern=$1
	file=$2
	label=$3
	grep -q -- "$pattern" "$file" || fail "$label: missing '$pattern'"
	echo "ok: $label ($pattern)"
}

echo "== go mod tidy"
go mod tidy
echo "== go build ./..."
go build ./...
echo "== go test ./..."
go test ./...

echo "== build acceptance binary"
go build -o "$WORK/bin/medialab" ./cmd/medialab

echo "== fixture (documented go run form)"
go run ./cmd/medialab fixture --dir "$WORK/media" >"$WORK/fixture.out" 2>&1 ||
	fail "fixture command failed"
cat "$WORK/fixture.out"
[ -f "$WORK/media/v1.json" ] || fail "v1.json was not generated"
[ -f "$WORK/media/corrupt.json" ] || fail "corrupt.json was not generated"

BIN="$WORK/bin/medialab"

echo "== verify valid manifest"
set +e
"$BIN" verify \
	--manifest "$WORK/media/v1.json" \
	--quality 0.95 --max-bitrate 12000000 --budget-ms 300000 \
	>"$WORK/verify.out" 2>&1
status=$?
set -e
cat "$WORK/verify.out"
expect_status 0 "$status" "verify valid manifest"
expect_line "roundtrip_rate=1.000" "$WORK/verify.out" "roundtrip_rate"
expect_line "keyframe_hit_rate=1.000" "$WORK/verify.out" "keyframe_hit_rate"
expect_line "segment_hash_match=1\$" "$WORK/verify.out" "segment_hash_match"
expect_line "constraint name=quality_floor bound=0.950 source=cli" "$WORK/verify.out" "quality constraint"
expect_line "constraint name=max_bitrate bound=12000000 source=cli" "$WORK/verify.out" "bitrate constraint"

echo "== verify corrupt manifest (expected detection)"
set +e
"$BIN" verify --manifest "$WORK/media/corrupt.json" --expect-error \
	>"$WORK/corrupt.out" 2>&1
status=$?
set -e
cat "$WORK/corrupt.out"
expect_status 2 "$status" "corrupt manifest detected"
expect_line "offset=[1-9][0-9]*" "$WORK/corrupt.out" "corruption carries a non-zero offset"

# The documented go run form of the same check (status is masked by go run).
set +e
go run ./cmd/medialab verify --manifest "$WORK/media/corrupt.json" --expect-error \
	>"$WORK/corrupt-gorun.out" 2>&1
set -e
expect_line "expected_error=detected" "$WORK/corrupt-gorun.out" "go run corrupt detection"

echo "== migrate with injected commit failure"
set +e
"$BIN" migrate --manifest "$WORK/media/v1.json" --to v2 \
	--fail-at commit --verify-rollback >"$WORK/migrate.out" 2>&1
status=$?
set -e
cat "$WORK/migrate.out"
expect_status 0 "$status" "rollback verified"
expect_line "rollback_hash_match=1" "$WORK/migrate.out" "rollback_hash_match"

echo "== migrate success is deterministic"
"$BIN" migrate --manifest "$WORK/media/v1.json" --to v2 \
	--output "$WORK/one.v2.json" >/dev/null
"$BIN" migrate --manifest "$WORK/media/v1.json" --to v2 \
	--output "$WORK/two.v2.json" >/dev/null
cmp -s "$WORK/one.v2.json" "$WORK/two.v2.json" || fail "repeated migration differs"
echo "ok: repeated migration is byte-identical"

echo
echo "ACCEPTANCE PASSED"
