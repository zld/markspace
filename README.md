# continuity

A reusable Go media-processing library for incremental continuity
verification of HLS/DASH live streams after primary/backup source
switching. It builds a content-digest index so only affected assets are
recomputed, while packaging-only changes (re-mux with identical samples)
are distinguished from real content changes, and interrupted runs resume
from a checkpoint without altering confirmed results.

## Requirements

- macOS (Darwin), Go 1.23

```sh
brew install go@1.23
go mod tidy
```

## Build and test

```sh
go build ./...
go test ./...
go run ./cmd/continuity --selftest
```

The self-test generates all fixtures in code (no external media), prints
JSON with the fields `assets`, `recomputed`, `reused`, `error_offset`,
`resume_ms` and `sha256`, and exits:

- `0` every acceptance assertion passed,
- `1` an acceptance assertion failed,
- `2` bad arguments or input error.

## Layout

| Package | Responsibility |
| --- | --- |
| `internal/clock` | unified timebase, RTP 16/32-bit wrap expansion, VFR, drift |
| `internal/fault` | offset-preserving error model (original byte offset) |
| `internal/manifest` | HLS media playlist and DASH SegmentTemplate/SegmentTimeline parsing, path containment |
| `internal/probe` | bounded MP4/CMAF box walker, payload/structure dual fingerprint |
| `internal/index` | content+structure digest and atomic local index store |
| `internal/checkpoint` | pending-before-done resumable state |
| `internal/pipeline` | staged parse → transform → validate orchestration |
| `internal/fixture` | self-contained CMAF segment generator for tests/self-test |
| `cmd/continuity` | terminal-only acceptance adapter |

## Design notes

- A digest records both the media payload hash and the packaging
  structure hash. An asset is reused only when both match, so a re-mux
  that keeps the samples unchanged still invalidates and recomputes the
  asset, while untouched assets keep their prior result.
- Durations come from actual `trun` sample deltas (summed per segment),
  never from a fixed frame interval, so VFR is handled correctly.
- Illegal box lengths, truncated input and timestamp overflow are reported
  with the file and the ORIGINAL byte offset, never a converted position.
- Checkpoints are written before each transform and flipped to `done`
  only after the output commit, so a crash leaves retryable pending
  entries and skippable confirmed entries; repeated runs hash identically.
- All index, checkpoint and output files stay inside the local working
  directory; segment size and box depth are bounded and out-of-root
  references rejected.
