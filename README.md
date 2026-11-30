# rtx — weak-network RTP trace regression kernel

`rtx` is a local, terminal-only Go library and CLI that turns timestamped
MP4/MOV media into deterministic RTP traces plus a verification manifest. It
exists to make real-time voice/media RTP regression reproducible when clock
drift, 32-bit timestamp wrap and variable frame rate appear together.

Everything runs locally. There are no external services, no system encoders,
and no GUI dependencies. Sample payloads are synthesized by Go code, so the
fixture set references no external media.

## Requirements

- macOS 11+ (Darwin), Go 1.23
- `github.com/abema/go-mp4 v1.4.1` for MP4/MOV parsing and track timebases
- `github.com/pion/rtp v1.8.27` for RTP packet construction and parsing

## Build and test

```sh
go mod download
go build ./...
go test ./...
```

## Commands

```sh
# Materialize the deterministic fixture set (normal, wrap, backward,
# truncated, remux, replaced).
go run ./cmd/rtx fixture --out ./.tmp/fixtures

# Plan, produce and index one asset.
go run ./cmd/rtx run \
  --input ./.tmp/fixtures/normal.mp4 \
  --target-bps 64000 --budget-ms 5000 --out ./.tmp/out

# Independently re-check the produced traces.
go run ./cmd/rtx verify \
  --input ./.tmp/fixtures/normal.mp4 --out ./.tmp/out
```

Exit codes: `0` pass, `1` input or verification failure, `2` invalid
parameter or budget refusal.

`verify` prints JSON with `target_bps`, `actual_bps`, `bitrate_error_pct`,
`payload_retention_pct`, `manifest_max_error_ns` and `reused_assets`. For the
normal fixture the bitrate deviation is within 5 %, payload retention is
100 %, and the manifest time error is 0 ns (the tolerance is 1 ms).

## What the pipeline guarantees

**Timeline (`internal/clock`).** All times are integer nanoseconds derived
from the track timescale once, with half-up rounding and explicit overflow
errors. Variable frame rate uses each sample's own PTS; there is no fixed
frame interval anywhere. A 32-bit wrap is expanded only when continuity is
provable on both sides of the boundary. Backward motion, overflow and
implausible forward jumps are rejected with a structured error carrying the
track ID, sample index and raw offset, and the affected interval is never
published.

**Container (`internal/container`).** Static and fragmented MP4/MOV sample
maps are resolved from `stbl`/`trun` tables, with file-size, track-count and
sample-count limits checked before parsing. Two digests are kept: a *content*
digest over track identity, timebase and decoded payload bytes, and a
*container* digest over the raw file. A content change forces recomputation.
A packaging-only change (remux) forces a re-parse and per-track comparison;
when timing and sample mapping match, verified results are reused.

**Index (`internal/index`).** A local JSON index records only verified
results, keyed by content digest and a planner parameter fingerprint. An entry
is reusable only if every recorded artifact still exists with its recorded
SHA-256. A failed or interrupted run registers nothing.

**Planner (`internal/planner`).** Target bitrate, payload retention and the
processing budget are evaluated before work starts. When the budget cannot be
met, or the target is below the payload's real bitrate, the run is refused
with a named constraint. Payload is never dropped to hit a target, so quality
retention is a hard invariant rather than a trade-off.

**Worker (`internal/worker`).** Tracks are packetized concurrently into
temporary files and renamed into place only after every track succeeds; the
metadata file is written last. Interruption removes the temporary output and
leaves no artifact that could be mistaken for a completed asset. Output is
deterministic: identical input and parameters produce byte-identical
artifacts.

**Manifest and verification (`internal/manifest`, `internal/verify`).** The
manifest records per-sample checkpoints (PTS, RTP timestamp, duration) and
artifact digests. The verifier re-reads the source container, rebuilds the
timeline independently, reframes every packet from the trace, and checks
sequence continuity, RTP timestamp alignment, per-sample payload accounting,
bitrate error, retention and manifest time error. Products that fail are
never indexed.

## Fixture set

| File | Property |
| --- | --- |
| `normal.mp4` | VFR, 15 samples over exactly 0.5 s, four distinct frame durations |
| `wrap.mp4` | Fragmented; raw DTS crosses 2^32 with continuous cadence |
| `backward.mp4` | Fragmented; a forged wrap that steps backward and must be rejected |
| `truncated.mov` | Cut mid-`mdat`; payload reads fail once the sample map claims bytes past EOF |
| `remux.mov` | Same payload and timing as `normal.mp4`, different packaging |
| `replaced.mp4` | Same timing shape as `normal.mp4`, different payload bytes |

## Scope and limits

- Only the MP4/MOV track and timestamp forms exercised by the fixtures are
  supported; unsupported or malformed input is rejected, not guessed.
- Quality is defined as source sample payload retention. This is not a claim
  about perceptual quality.
- File size, track count, sample count and concurrency are bounded; the index
  and artifacts are written only under the directory passed on the command
  line.
