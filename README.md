# mediasync

Offline verification for multi-language game dialogue deliveries. One run
checks the raw bitstream, the keyframe index, subtitles, RTP dialogue, generated
PCM and an MP4 container against a single rational time base, and publishes
every stage artifact through a hash-verified, crash-safe journal.

No external media, services or GUI are used. The demo generates its own seeded
asset set, so the same seed always produces identical bytes, hashes and report.

## Build and test

```sh
go mod download
go test ./...
go build -o /tmp/mediasync ./cmd/mediasync
```

## Usage

```sh
/tmp/mediasync demo --seed 17 --work /tmp/ms-ok
/tmp/mediasync demo --seed 17 --corrupt truncate,index-duplicate,subtitle-offset --work /tmp/ms-bad
/tmp/mediasync demo --seed 17 --crash after-artifact --work /tmp/ms-recover
/tmp/mediasync demo --seed 17 --work /tmp/ms-recover      # recovery rerun
```

`--json` prints the machine-readable summary. `--regenerate` rebuilds fixtures.

Exit codes:

| code | meaning |
|------|---------|
| 0 | success |
| 2 | asset defects found |
| 3 | recovery or internal state inconsistent |

## Output

The terminal report includes frame count, keyframe interval, video SHA-256,
pixel mean/min/max, PCM peak and RMS in dBFS, dialogue packet count and largest
RTP clock gap, the worst alignment error in tics, store counters, and every
located fault. A fault always names the stage and carries either a byte range
(bitstream damage) or a tick range on a named track (timeline damage).

## Layout

| package | role |
|---------|------|
| `internal/timeline` | rational time base, integer conversions, track graph, RTP timestamp tracker |
| `internal/fault` | locatable error model (stage + byte/tick range) |
| `internal/bitstream` | H.264/H.265 start-code NAL scan, AV1 OBU scan, seeded generators, RTP packetizing |
| `internal/index` | keyframe index parsing and verification against the authoritative scan |
| `internal/subtitle` | SRT cue parsing, track binding, dialogue anchor matching |
| `internal/audio` | integer PCM peak/RMS/dBFS statistics and track alignment |
| `internal/render` | deterministic offscreen frame hashes and pixel statistics |
| `internal/store` | temp artifact, hash verify, atomic rename, checksummed journal |
| `internal/recover` | idempotent journal replay and orphan classification |
| `internal/pipeline` | dependency-ordered, idempotent stage execution |
| `internal/mp4probe` | MP4 box walk via go-mp4 with extent validation |
| `internal/fixture` | seeded asset generation, MP4 writer, corruption injection |
| `internal/demo` | orchestration used by the CLI |

## Guarantees under test

- Timescale conversion uses `big.Int` integer arithmetic; overflow is reported,
  never wrapped.
- RTP timestamps distinguish wrap (warning), duplicate and regression.
- Scanning resumes only at a confirmed start code / temporal delimiter; every
  damaged extent is reported as a byte range, and a truncated tail never counts
  as a complete frame.
- The keyframe index is compared against the scan, never substituted for it.
- Publishing writes a temp file, re-reads and verifies its SHA-256, renames
  atomically, then commits a journal entry. A crash between rename and commit
  leaves an orphan that the rerun adopts after re-verification; nothing is
  published twice.
- Manifest and journal deduplicate by task and stage key; rerun order, hashes
  and status are identical.

## Resource limits

Every unbounded input is capped so one task cannot exhaust memory: scan bytes
(64 MiB), units per stream (2^20), a single NAL/OBU payload (16 MiB), index rows,
cues, boxes and stages, and artifact size (256 MiB). Stage execution is
sequential in dependency order, so there is no unbounded worker queue to grow.
Inputs are opened read-only and all writes stay under `<work>/out`.

## Deviation from the requested toolchain

The brief specifies Go 1.23, but `github.com/pion/rtp v1.10.6` declares
`go 1.24.0` in its own `go.mod`. A `go 1.23` main module cannot require it, so
`go.mod` records `go 1.24.0`. Everything else matches the requested versions:
`github.com/abema/go-mp4 v1.7.4` and `github.com/pion/rtp v1.10.6`, both pinned.
