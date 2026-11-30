# avcheck

`avcheck` is a reusable Go media-processing library for fragmented MP4
(CMAF/fMP4) inputs, plus a thin command-line adapter.

It parses `moof`/`traf`/`mfhd`/`tfdt`/`trun` boxes with byte-offset-aware
errors, corrects the timeline (mfhd sequence gaps, tfdt regressions),
normalizes audio layout/sample rate and color metadata, aligns
representations on common keyframes, and emits a deterministic
multi-bitrate manifest with per-segment SHA-256 hashes.

No audio or video is ever encoded or re-encoded.

## Packages

| Package | Responsibility |
| --- | --- |
| `internal/fault` | Shared error type: stage, reason, byte offset |
| `internal/clock` | Exact integer-nanosecond tick conversions, rational ratios |
| `internal/fragment` | Box/sample parsing, fragment isolation, timeline index |
| `internal/audio` | Channel layout and sample-rate normalization |
| `internal/video` | Color (`colr`/nclx) normalization and conflict tracking |
| `internal/align` | Common keyframe boundaries, RTP anchor validation |
| `internal/manifest` | Deterministic multi-bitrate manifest and hashes |
| `internal/verify` | Roundtrip, keyframe, hash and recovery metrics |
| `internal/fixture` | Synthetic fMP4 generator (no external media) |
| `cmd/avcheck` | `generate`, `process`, `verify` commands |

## Requirements

- macOS (Darwin), pure local execution
- Go toolchain. `go.mod` pins `github.com/abema/go-mp4 v1.3.0` and
  `github.com/pion/rtp v1.10.6`. The latter declares `go 1.24.0`, so the
  module requires Go 1.24 or newer to build. With the macOS Homebrew Go
  1.23 (`brew install go@1.23`), Go's automatic toolchain switching
  downloads a newer toolchain on first build; a Go 1.24+ install avoids
  that. No external services are used.

## Demo

```sh
go mod tidy
go build ./...
go test ./...

go run ./cmd/avcheck generate --out .tmp/input
go run ./cmd/avcheck process  --in .tmp/input --out .tmp/result
go run ./cmd/avcheck verify   --in .tmp/input --out .tmp/result
```

`generate` writes two groups under `.tmp/input`:

- `normal/` — two representations (`rep-360p`, `rep-720p`) whose
  fragments carry an mfhd sequence gap, a tfdt regression, different
  channel layouts and sample rates, and conflicting color metadata.
- `corrupt/` — one representation whose middle fragment has a truncated
  `mdat` (so the isolated fragment leaves a retained gap and later
  fragments still parse) and one with an invalid (zero) `timescale`.

`process` writes one `manifest.json` per group under `.tmp/result`.
`verify` writes `.tmp/result/verify.json` and prints:

```
roundtrip_rate=1.0000
keyframe_hit_rate=1.0000
segment_sha256_match=1.0000
alignment_max_ticks=0
recovered_fragments=...
```

Repeating `process` produces byte-identical manifests.

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| 2 | Input was corrupt but isolated as specified |
| 1 | Argument or unrecoverable error |

Note: `go run` itself maps any non-zero exit to shell status 1. Use a
compiled binary (`go build -o bin/avcheck ./cmd/avcheck`) when verifying
the 0/2 distinction.

## Design notes

- **Time** is integer nanoseconds only. Ticks convert through rational
  arithmetic with round-half-up; no floating-point accumulation exists.
  RTP anchors validate the fMP4 mapping and never replace it.
- **Parsing** validates every size and offset against the enclosing box
  and a per-fragment byte limit before reading payloads. A corrupt
  fragment is isolated with a fault naming its stage, reason and offset;
  later fragments keep parsing and the time hole is retained as a gap.
- **mfhd gaps** are recorded, never used to discard fragments. **tfdt
  regressions** are deterministically rebased to the track's existing end,
  keeping both the original and corrected time.
- **Audio** conflicts (channel count vs. layout, unsupported or ambiguous
  layouts) are errors, not guesses. Layout and rate normalization are
  emitted as explicit speaker and rational-rate mappings.
- **Color** is recorded per fragment; the first valid value is the
  baseline and every conflicting value keeps its source byte offset.
- **Segmentation** cuts only at keyframes common to all representations,
  within one media clock tick.
