# regress — local multi-bitrate publish regression kernel

A pure-terminal, local Go tool that checks a multi-bitrate publish: whether
each representation's declared segment boundaries match the actual media
timing, whether keyframes can be indexed by sample time, and whether
consecutive fragments are identical to input. It parses RTP/RTCP with
`github.com/pion/rtp` and fragmented MP4 with `github.com/abema/go-mp4`, and
generates every fixture itself (no external media files).

## Build and test

```
go mod tidy
go build ./...
go test ./...
```

### Go version note

The module declares `go 1.24.0`. The pinned dependency `github.com/pion/rtp
v1.10.5` declares `go >= 1.24.0` in its own `go.mod`, so the toolchain cannot
compile it under `GOTOOLCHAIN=local` with Go 1.23.12. The two mandated
versions (Go 1.23.12 and pion rtp v1.10.5) are mutually incompatible; the
`go` directive therefore states the true minimum. `go mod tidy`, `go build`
and `go test` all succeed with the default `GOTOOLCHAIN=auto`, which selects
a Go 1.24+ toolchain. Both dependency versions required by the task —
`github.com/pion/rtp v1.10.5` and `github.com/abema/go-mp4 v1.7.1` — are
pinned exactly.

## Usage

```
regress demo --case good     --out .tmp/good
regress demo --case damaged  --out .tmp/bad
regress demo --case resume   --out .tmp/restart --interrupt-after 2
regress resume --index .tmp/restart/index.db
```

Exit codes: `0` success, `1` business difference (a regression), `2`
parameter error or malformed input.

- `demo --case good` reports round-trip parse rate (100%), keyframe index hit
  rate (100%), boundary match rate, per-fragment SHA-256 and the derived
  config summary.
- `demo --case damaged` injects reordering, duplication, loss, late packets
  and a truncated trailing record; it reports duplicate and gap counts, the
  first corrupt offset and the stable error code, and exits `2`.
- `demo --case resume --interrupt-after N` commits N fragments then stops;
  `resume --index FILE` resumes, re-deriving each source hash so only missing
  or changed fragments are recomputed. The final per-fragment hashes match the
  good case exactly.

## Layout

```
internal/clock.go        rational timebase, overflow-checked ns conversion
internal/core.go         stable error codes, phases, offsets, exit mapping
internal/rtp/reader.go   framed record reader (type, BE length, payload)
internal/rtp/reorder.go  per-SSRC 16-bit window reorder, dedupe, gap accounting
internal/rtp/rtcp.go     RTCP sender reports, NTP mapping, RTP calibration
internal/rtp/packet.go   RTP packet parse via pion
internal/timeline/merge.go   cross-track nanosecond timeline merge
internal/manifest/parse.go   multi-bitrate manifest parse and validation
internal/manifest/compare.go manifest boundaries vs fragment timing
internal/mp4/fragment.go fragmented MP4 boxes, sample timing, keyframe cues
internal/config/derive.go    quality/bitrate/budget conversion profile
internal/checkpoint/index.go append-only verified atomic checkpoint index
internal/batch/resume.go     interruptible batch with hash-verified resume
internal/fixture/        self-generated media, manifest and RTP/RTCP streams
cmd/regress/             terminal adapter
```

## Guarantees

- Media time is always a rational clock converted to nanoseconds with explicit
  overflow checks; invalid timebases and overflow are stable errors, never
  silent zeroes.
- Errors carry a stable code, phase, track and input-record offset.
- Packet ordering uses a bounded window per SSRC; loss is recorded as gaps and
  never filled with fabricated media; packets after a gap keep processing.
- Checkpoint blocks are written, read back, verified and only then kept; a
  corrupt or truncated index is reported with its offset and quarantined on
  resume.
- Identical inputs produce identical config output, finding order and fragment
  hashes.
