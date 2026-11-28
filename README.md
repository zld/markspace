# mediacross

A lossless Go media-handover kernel for regional live distribution. It
demuxes MP4/MOV and MPEG-TS/RTP inputs, maps tracks by explicit manifest
declaration, repairs modular timestamps only when the repair is unique, and
remuxes compressed samples without decoding or re-encoding. Every output sample
can be traced back to its source, track, sample index and input byte range.
Failures are located at a stage, source, track, sample and byte offset.

```
go mod download && go build ./... && go test ./...
go run ./cmd/mediacross verify --case all
```

`verify --case all` generates its own fixtures, runs the four acceptance cases,
and exits `0` when all four behave as their scenario demands. Running it twice
prints byte-identical output.

## Layout

| Package | Responsibility |
| --- | --- |
| `internal/clock` | Exact rational time and unique-only wrap/switch expansion. |
| `internal/demux` | MP4/MOV and MPEG-TS/RTP demuxing with byte-range provenance. |
| `internal/maptrack` | Manifest-driven track mapping and segment boundary planning. |
| `internal/mux` | Lossless remux, atomic output replacement and verification. |
| `internal/task` | Deterministic DAG scheduling with idempotent retry. |
| `internal/report` | Shared fault taxonomy and stable case summaries. |
| `internal/fixture` | Deterministic in-process MP4/TS/RTP fixtures. |
| `internal/pipeline` | Manifest validation and acceptance case orchestration. |
| `cmd/mediacross` | Terminal entry point. |

## Time model

Every tick value is converted exactly once into an exact rational number of
seconds (`clock.Timestamp`). A timestamp carries its raw value, the value after
modular repair, any boundary correction, the input timescale and the output
timescale. No subsystem accumulates deltas on its own, so a sample's output
position is always recoverable from its record.

A wrap is repaired only when the configured tolerance is strictly smaller than
half the modulus. Under that rule a forward step and a wrap can never both fit
the observed distance, so the expansion is unique. A backward step, or a step
beyond tolerance, is a `timebase_ambiguity` fault rather than a silent shift.
Source changes are honoured only through an explicit manifest switch; the
applied correction is recorded in ticks and in the mapping rows.

## Lossless remux guarantee

Only compressed samples are copied. The input is never decoded, and no byte
inside a payload is rewritten. The writer re-emits the source's sample entry and
edit list verbatim, and reconstructs `stts`/`ctts` so presentation timestamps
are reproduced exactly. Verification re-demuxes the output and proves, sample by
sample, that:

- the payload SHA-256 equals its source sample's;
- the byte delta is exactly zero;
- the duration error is within one microsecond; because the output is written at
  the least common multiple of every source timescale, each sample duration is
  exactly representable and the measured error is zero.

Each sample row reports `pts_raw`, `pts_fixed` and `correction_ticks` in the
source track's ticks (`source_timescale`), and `output_ticks` in the output
track's ticks. The relation
`output_ticks = (pts_fixed + correction_ticks) * output_scale / source_timescale`
holds exactly, so the recovery of a sample's original value never depends on
the muxer's arithmetic.

## Idempotent retry

The pipeline is a DAG. Each node's idempotency key is derived from its
parameters and its dependencies' keys. Only side-effecting nodes (the remux) are
short-circuited by the ledger; pure stages always recompute so their in-memory
outputs remain available. A recovering run therefore reuses committed work,
never repeats a write, and produces the same digests as a clean run. When a node
fails, dependents are reported as blocked and the earliest blocked node in
topological order is named together with the dependency whose failure caused it.

## Fault model

A fault carries a stage (`manifest`, `demux`, `clock`, `mapping`, `mux`,
`verify`, `task`), a class (for example `truncated_input`, `corrupt_packet`,
`missing_track`, `wrap_ambiguity`, `output_mismatch`), a source id, a track id,
a sample index and an input or output byte offset. Reports contain no
filesystem paths, wall-clock times or temporary names, so a case digest is
stable across runs and machines.

## Exit status

| Code | Meaning |
| --- | --- |
| `0` | All requested cases behaved as their scenario demands. |
| `2` | Input, manifest or timebase error. |
| `3` | Dependency was not recovered, or output verification failed. |

A damaged input that is located correctly is a pass; the case's `passed=true`
line states which expectation held. `--case unrecoverable` is a diagnostic
scenario outside the healthy acceptance set: it keeps a broken source across
retries, reports the first blocked node, and exits `3`.

## Compatibility boundary

Supported containers:

- **MP4 and MOV**: ISO base media files. The `moov` sample tables (`stts`,
  `ctts`, `stsc`, `stsz`, `stco`/`co64`, `stss`), edit lists (`elst`) and sparse
  sync samples are honoured. `co64`, 64-bit `mdhd`/`mvhd` and QuickTime brands
  are accepted.
- **MPEG-TS**: 188-byte packets, PAT/PMT program discovery, PES with a validated
  33-bit PTS, H.264 (`stream_type` 0x1B), HEVC (0x24) and AAC (0x0F, 0x11).
- **RTP over a length-prefixed record stream**: packets validated with
  `pion/rtp`; 32-bit timestamps expanded with the unique-only unwrapper.

Supported codecs for lossless remux: `avc1`, `avc3`, `hvc1`, `hev1`, `mp4a`.
Any other encoding is rejected with `unsupported_codec` or `undeclared_codec`,
at the container offset that carries it.

Out of scope by design: transcoding, network transport, unbounded buffering,
fragmented MP4 (`moof`/`mfra`) remuxing, subtitles, encryption, and codecs other
than those listed. Inputs are read-only; a single sample payload is bounded by
`demux.DefaultMaxSampleSize` (32 MiB) and a single metadata box by the same
limit. Output is written to a temporary file and renamed into place atomically.

## Dependencies

- Go 1.23.0 module level.
- `github.com/abema/go-mp4 v1.7.4` for MP4/MOV box structures.
- `github.com/pion/rtp v1.10.6` for RTP parsing and validation.

`pion/rtp v1.10.6` declares `go 1.24.0`, so the module is pinned at Go 1.23.0
while the installed toolchain (1.24 or newer) builds it. A repository
`go.work` keeps `go mod download`, `go build` and `go test` from rewriting the
`go` directive upward.
