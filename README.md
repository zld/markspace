# medialab — local media processing kernel

A reusable Go kernel for teams that assemble long-form media from many
tracks. It parses MP4/MOV checklists with sparse keyframes, edit lists and
non-zero starts; derives a conversion configuration from explicit delivery
metrics; and validates parsing, indexing and checklist migration. Everything
runs locally on macOS with no external services.

## Layout

| Package | Responsibility |
| --- | --- |
| `internal/clock` | Exact rational time base, overflow detection, edit-list program↔media mapping, and the structured error (`track`, `offset`, `stage`). |
| `internal/mp4` | Strict sample-table / edit-list / layout reader, limits and path confinement, and the sparse random-access index. |
| `internal/media` | Deterministic MP4 writer used only to generate fixtures from code. |
| `internal/manifest` | v1 and v2 checklist schemas, strict decoding, atomic writes, and the v1→v2 adapter. |
| `internal/migrate` | Validate / stage / commit migration with byte-exact rollback. |
| `internal/verify` | Per-segment and whole-file SHA-256 plus RTP absolute-capture-time parsing. |
| `internal/plan` | Constraint-driven conversion planner with a documented quality model. |
| `internal/fixtures` | Fixture generator: corrupt sample, empty edit, non-zero start, sparse keyframes, metadata conflict. |
| `cmd/medialab` | Acceptance entry point. |

## Verification

From the project root on macOS Terminal:

```sh
go mod tidy
go build ./...
go test ./...

go run ./cmd/medialab fixture --dir .tmp/media
go run ./cmd/medialab verify --manifest .tmp/media/v1.json \
    --quality 0.95 --max-bitrate 12000000 --budget-ms 300000
go run ./cmd/medialab verify --manifest .tmp/media/corrupt.json --expect-error
go run ./cmd/medialab migrate --manifest .tmp/media/v1.json --to v2 \
    --fail-at commit --verify-rollback
```

`scripts/acceptance.sh` runs the same sequence and asserts the output
contract and exit codes.

Successful output includes `roundtrip_rate=1.000`, `keyframe_hit_rate=1.000`,
`segment_hash_match=1`, the constraint sources, a non-zero corruption offset,
and `rollback_hash_match=1`.

### Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success. |
| `1` | Usage error or unexpected failure. |
| `2` | Corruption detected and located (including with `--expect-error`). |
| `3` | Rollback verification failed (restored bytes differ from the original). |

`go run` reports any non-zero program exit as status `1`; run the built
binary to observe `2` and `3` directly. `scripts/acceptance.sh` builds the
binary for exactly this reason.

## Behaviour highlights

- **Located failures.** Truncated tables, out-of-range samples and time
  overflow carry the track id, the absolute byte offset and the phase
  (`parse`, `index`, `timeline`, `plan`, `migrate`, `verify`).
- **Exact time.** Program/media mapping uses `math/big` rationals, so the
  round-trip error stays within one track tick; empty edit segments remain
  representable and are never coerced into a timestamp.
- **Sparse keyframes.** Only samples the sample table marks as sync become
  keyframes; lookups return the nearest preceding one, and a track with no
  random-access point is reported rather than silently accepted.
- **Explanation, not defaults.** Parsed layout wins over manifest claims;
  every observed value and every conflict is recorded, and the planner
  explains each decision with its constraint and source.
- **Atomic migration.** Staging writes a sibling temp file, commit renames
  it into place, and an injected commit failure restores the original
  checklist byte for byte (`rollback_hash_match=1`). Repeated runs produce
  identical bytes.
- **Bounded work.** File size, sample count, chunk count and per-table entry
  counts are limited, and referenced paths must stay inside the manifest
  directory.

## Notes on dependencies

`github.com/abema/go-mp4 v1.4.1` parses sample tables, edit lists and colour
metadata. `github.com/pion/rtp v1.10.6` parses the manifest's RTP header
extensions. pion/rtp itself declares `go 1.24.0`, so `go.mod` reflects that
minimum even though the code targets Go 1.23 language features.
