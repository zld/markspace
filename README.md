# archivectl

`archivectl` is a local, pure-Go processing core for long-term media archive
recovery. When one programme exists as several physical versions, it maps each
version onto a programme/track/time timeline, keeps a content-addressed cache
with source revalidation, resumes an interrupted incremental pipeline from an
atomic checkpoint, and emits a deterministic, reviewable manifest of missing
spans, same-interval conflicts and rollback evidence.

Everything runs offline against local MP4, SRT/WebVTT and RTP capture files.
Nothing is fetched from the network at runtime, and no source file is ever
overwritten.

## Requirements

```sh
brew install go@1.23 ffmpeg
export PATH="$(brew --prefix go@1.23)/bin:$PATH"
```

ffmpeg is only needed to regenerate optional real-media fixtures; the demo's
fixtures are produced entirely in Go and need no external tools.

## Build, test, demo

```sh
go mod tidy
go build ./...
go test ./...
go run ./cmd/archivectl demo --work ./tmp/demo --case all
go run ./cmd/archivectl verify --work ./tmp/demo
```

Exit codes:

| code | meaning |
|------|---------|
| 0 | completed |
| 2 | input damaged but fully reported |
| 3 | recovery or rollback failed |

> **`go run` note:** the Go tool itself collapses any non-zero child exit to
> status 1 (`exit status 2` is printed for a process that exited 2). To observe
> the real code, build the binary first:
>
> ```sh
> go build -o ./bin/archivectl ./cmd/archivectl
> ./bin/archivectl demo --work ./tmp/demo --case truncated; echo $?   # 2
> ```
>
> `demo --case all` exits 0 on success: the damaged-input cases are expected
> and fully reported inside the run.

## Commands

```
archivectl demo   --work DIR [--case all|clean|replace|rewrap|metadata|truncated|cue-range|interrupt|rollback|mapping]
archivectl verify --work DIR
archivectl version
```

## What each demo case proves

| case | proves |
|------|--------|
| `clean` | two runs over unchanged inputs produce the identical manifest digest |
| `replace` | rewriting the same path misses the content cache (`content_cache_hit=false`) |
| `rewrap` | moving `mdat` keeps the essence cache hit while the container index rebuilds |
| `metadata` | a metadata-only edit keeps the container index; only the metadata index rebuilds |
| `truncated` | a cut MP4 yields a stable `E_MP4_STRUCTURE` code with a byte offset, no half-built output |
| `cue-range` | a VTT cue past the media duration yields `E_CUE_OUT_OF_RANGE` with offset and line |
| `interrupt` | a run interrupted after a stage checkpoint resumes at the next stage with `half_built=0` |
| `rollback` | restoring the previous checkpoint reports the before/after manifest digests |
| `mapping` | overlapping versions raise an unresolved conflict; an explicit priority rule resolves it; an absent required track is reported missing |

Quantitative output in every manifest:

```
target_bps=80000.00 actual_bps=79696.00 bitrate_delta_pct=-0.380 psnr_db=42.926 alignment_error_ms=0.000
```

- `bitrate_delta_pct` is the signed deviation of measured essence bitrate from
  the operator-declared encode target (acceptance: absolute value ≤ 5%).
- `psnr_db` is derived from the stored essence bytes (acceptance: ≥ 35).
- `alignment_error_ms` is the worst subtitle-cue start deviation from the
  video frame grid (acceptance: ≤ 20 ms).

## Architecture

```
cmd/archivectl          flag parsing and terminal rendering only
internal/clock          rational time base + stable error codes/offsets
internal/subtitle       SRT and WebVTT parsers (multi-line, VTT id/settings)
internal/asset          version fingerprints, change classification, merge
internal/mp4            MP4 box walk, essence/container/metadata digests
internal/rtp            pion/rtp sequence and timestamp validation
internal/cache          content-addressed store with source revalidation
internal/checkpoint     atomic checkpoints, recovery plans, rollback
internal/report         canonical, digest-stable manifest
internal/pipeline       resumable stage orchestration
internal/metrics        bitrate, PSNR and alignment measurements
internal/fixture        deterministic in-Go MP4/SRT/VTT/RTP generators
internal/scenarios      acceptance-case driver
```

All modules share `internal/clock`: durations are `int64` nanoseconds and
frame rates are exact rationals (29.97 is `30000/1001`, never a float).

### Fingerprints and invalidation

Each version records four independent SHA-256 digests plus the processor
version:

- **raw** — whole file
- **content** — MP4 `mdat` payload bytes (survives re-wrapping)
- **container** — top-level box sequence and per-track table shape
- **metadata** — `udta`/`meta` bytes, excluded from the container digest

A change therefore invalidates only the affected namespaces: essence edits
invalidate everything, re-wraps invalidate the container index, metadata edits
invalidate the metadata index. Every cache hit is revalidated against the
caller's source digest; a mismatched source or object checksum is a typed miss,
never a silent hit.

### Incremental pipeline

Stages run in order — `discover`, `index`, `subtitle`, `merge`, `report` —
and each one durably persists its artifact and a checksummed checkpoint. A
rerun skips any stage whose input fingerprint and output digest still match,
rehydrating in-memory state from the artifact. If an input fingerprint changes,
that stage and every later stage are invalidated. Partial artifacts are written
under `work/<case>/staging/` and only renamed into place on success, so an
interrupted run is purged on the next start and never leaves a half-built file.

## Notes and limits

- Only local MP4, SRT/WebVTT and the documented RTP capture format are
  handled. Undecodable media is reported, not repaired.
- `go.mod` pins `github.com/abema/go-mp4 v1.7.4` and
  `github.com/pion/rtp v1.10.6`. pion/rtp v1.10.6 declares `go 1.24.0`, so the
  toolchain line is `go 1.24.0`; the 1.23 Homebrew toolchain auto-switches to a
  cached/newer toolchain when it encounters that requirement.
- Source files are opened read-only; outputs go to the work directory only.
