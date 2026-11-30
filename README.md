# mediasync

A local, offline media-processing kernel for delivering multilingual game
dialogue, subtitles and sound assets. It puts subtitles, RTP audio and MP4
video on one integer timebase, cuts multi-bitrate renditions at shared
keyframes, and records the result in a deterministic, resumable manifest.

Nothing touches the network. Every sample is generated locally from a seed.

## Requirements

- Go 1.24 or newer (the pinned `github.com/pion/rtp v1.10.6` requires it).
- macOS Terminal (or any Go-supported OS).
- Dependencies are fixed in `go.mod`:
  - `github.com/abema/go-mp4 v1.4.1` for MP4/fMP4 box parsing
  - `github.com/pion/rtp v1.10.6` for RTP wire format

## Build and test

```sh
go mod tidy
go build ./...
go test ./...
```

## Demo

```sh
go run ./cmd/mediasync demo --seed 7 --out "$TMPDIR/media-demo"
```

The demo generates a 20-second sample with two video renditions, an audio
track and subtitles, aligns and cuts it, runs a shuffled/lossy RTP recovery,
and writes a manifest plus a checkpoint under `--out`. It prints one JSON
object:

| field | meaning |
| --- | --- |
| `sync_error_tic` | largest rendition boundary disagreement, in ticks (≤ 1 required) |
| `loss_recovery_rate` | recovered / missing RTP packets (1.0 required) |
| `p95_ms` | 95th-percentile wall time of one run (≤ 250 required) |
| `manifest_sha256` | digest of the manifest bytes |
| `recovered_packets` | packets the reorder window restored |
| `errors` | located structured errors; empty on success |

Resume from the checkpoint and verify the digest is unchanged:

```sh
go run ./cmd/mediasync demo --seed 7 --out "$TMPDIR/media-retry" --resume
```

A correct resume reports `duplicate_segments: 0` and the same
`manifest_sha256`.

### Other subcommands

```sh
# One named sample; exits non-zero when that sample fails.
go run ./cmd/mediasync sample --scenario overlap --out "$TMPDIR/m"

# Write every generated fixture (wrap, drift, VFR, jitter/loss, truncated).
go run ./cmd/mediasync fixtures --out "$TMPDIR/fixtures"

# Repeat a run 30 times to measure p95.
go run ./cmd/mediasync demo --seed 7 --out "$TMPDIR/m" --iterations 30
```

### Full acceptance

```sh
sh scripts/acceptance.sh
```

## Design

- `internal/mserr` — one structured error type (`Code`, `Op`, `Track`, `Tick`,
  `Byte`, `Line`, `Range`) that every package returns. Parsers aggregate all
  problems with an `mserr.List` rather than stopping at the first.
- `internal/clock` — 90 kHz canonical timebase with exact rational conversion;
  a drop-frame aware SMPTE timecode parser that rejects skipped labels; and a
  least-squares drift model that records the correction it applies.
- `internal/subtitle` — strict SRT and WebVTT parsers. Illegal timestamps,
  negative durations and overlapping cues keep their source line numbers and
  are never silently repaired.
- `internal/rtp` — a wrap-safe reorder/dedup window that reports gaps with a
  sequence range and a media time range, plus a per-track 32-bit timestamp
  unwrapper.
- `internal/mp4` — a progressive and fragmented MP4 scanner that keeps decode
  and composition time separate and derives VFR timing from real sample
  durations. Truncated input is located by byte offset and never yields frames.
- `internal/align` — cuts renditions at common keyframes; fails with the time
  range when none exist.
- `internal/cache` — content-addressed store that re-verifies both the source
  identity and the content digest on every hit; pollution triggers recompute.
- `internal/pipeline` — a checkpoint that advances only after a segment is
  fully committed, so an interrupted rerun neither duplicates segments nor
  changes the manifest digest.
- `internal/manifest` — canonical JSON with sorted keys and no timestamps, so
  the digest depends only on inputs.
- `internal/fixture` — deterministic generators for MP4, fragmented MP4, RTP
  and subtitles; the MP4s are cross-checked against `go-mp4`'s own `Probe`.
- `internal/scenario` — assembles the pipeline for the demo and tests.
- `cmd/mediasync` — the terminal entry point.

## Limits and non-goals

- Only locally generated or supplied SRT/WebVTT, RTP and MP4/fMP4 samples are
  handled. Arbitrary codec transcoding is out of scope.
- Every parser enforces size, count and byte limits and rejects out-of-range
  values rather than overflowing.
- The cache and checkpoint use rename-based atomic writes. Fsync-before-rename
  is available (`SetDurable`) but off by default because the resume guarantee
  only needs process-crash consistency, and fsync dominates runtime on macOS.
