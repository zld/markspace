# Broadcast Remuxing Pipeline

A dependency-light, fixture-driven Go pipeline for batch repackaging of MXF
and MP4 tracks whose metadata may carry rotation, crop and conflicting colour
descriptions, transported over lossy, reordering RTP. Every input is
synthesized from an integer seed — no external media files or services.

## Build and test

```sh
go mod tidy
go build ./...
go test -count=1 ./...
go run ./cmd/pipeline demo --seed 7 \
  --cases normal,damaged,recovery --out /tmp/media-demo
```

The demo exits `0` when every selected case passes and non-zero when at least
one fails. The same seed always produces the same `digest`.

## Modules

| Package | Responsibility |
| --- | --- |
| `internal/model` | Unified track descriptions and stable error codes. |
| `internal/clock` | Single nanosecond time base and 32-bit RTP timestamp unwrap. |
| `internal/mxf` | Fixture-subset MXF KLV parsing (BER lengths, truncation). |
| `internal/mp4` | MP4 box parsing via `go-mp4`, sourced rotation/crop/colour. |
| `internal/meta` | Crop legality and colour-conflict resolution (no overwrites). |
| `internal/budget` | Quality-gate → processing → delivery size config decision. |
| `internal/rtp` | Jitter reorder, duplicate isolation, redundancy recovery. |
| `internal/rendition` | Per-layer independent recovery on a shared cutpoint clock. |
| `internal/merge` | Shared-clock fan-in, 1ms boundary drift verification. |
| `internal/verify` | AV sync, worst-case aggregation, deterministic digest. |
| `internal/fixture` | Seeded MP4/MXF/RTP generation for all scenarios. |
| `internal/pipeline` | End-to-end orchestration and isolated layer rerun. |
| `cmd/pipeline` | Terminal demo entry point. |

## Design rules

- All cross-module time is nanosecond; parser tick domains convert once.
- Timestamp wraps expand only while sequence continuity holds; a jump of half
  the 32-bit range or more is `ERR_TIMESTAMP_WRAP_BROKEN`.
- Illegal crops and colour conflicts keep the original value plus its source
  and byte offset; conflicts are flagged `unresolved`, never overwritten.
- Decision order is fixed: quality gate, then processing budget, then
  delivery size. No configuration is emitted when the gate cannot be met.
- Repeated packets never advance the timeline; conflicting duplicates are
  isolated with their arrival position; gaps are filled from RED copies.
- Boundary drift beyond 1ms fails the merge while retaining layer and input
  positions, so a failed rendition can be re-run on its own.

## Stable error codes

`ERR_MXF_TRUNCATED_KLV`, `ERR_MXF_BAD_KEY`, `ERR_MP4_TRUNCATED_BOX`,
`ERR_MP4_BAD_BOX`, `ERR_CROP_ILLEGAL`, `ERR_COLOR_CONFLICT`,
`ERR_TIMESTAMP_WRAP_BROKEN`, `ERR_RTP_CONFLICT_DUP`,
`ERR_RTP_LOSS_UNRECOVERED`, `ERR_BOUNDARY_DRIFT`, `ERR_BUDGET_EXCEEDED`,
`ERR_QUALITY_GATE_FAILED`.
