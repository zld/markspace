# mediavault

A reusable Go processing kernel for multi-channel PCM/WAV ingest,
fingerprint-based deduplication, verifiable random-access indexing and
long-term archive recovery with safe resumption. Everything runs in the
terminal; sample material is generated in-process with no downloads or
external services.

## Build and test

```sh
go mod download && go mod tidy && go build ./... && go test ./...
```

> The `go` directive is **1.24.0**, not 1.23: the pinned
> `github.com/pion/rtp v1.10.6` itself declares `go 1.24.0`, so the toolchain
> raises the directive on `go mod tidy`. All code uses only stable standard
> library and the two pinned third-party modules
> (`abema/go-mp4 v1.7.3`, `pion/rtp v1.10.6`).

## Demo commands

```sh
# Healthy, budgeted run (checkpoints after 4 blocks, exit 3)
go run ./cmd/mediavault demo --work ./tmp/demo --seed 7 --workers 3 --budget-blocks 4

# Corrupt input (exit 2; healthy blocks stay readable)
go run ./cmd/mediavault demo --work ./tmp/bad --corrupt partial-frame

# Interrupt then resume (3, then 0; no duplicate blocks, identical summary)
go run ./cmd/mediavault demo   --work ./tmp/resume --budget-blocks 2 --interrupt-after 2
go run ./cmd/mediavault resume --work ./tmp/resume
```

### Exit codes

| Code | Meaning |
|------|---------|
| 0 | complete |
| 2 | corrupt input (salvageable blocks may still be committed) |
| 3 | resumable interruption; checkpoint saved |
| other non-zero | unrecoverable error |

`go run` wraps a non-zero child exit as `exit status N` and itself returns
1. To observe the documented code directly, build first:
`go build -o mediavault ./cmd/mediavault && ./mediavault ...`.

## Architecture

Three collaborating subsystems, each with its own package tests:

1. **WAV ingest + clock mapping** — `internal/wav` validates RIFF/WAVE
   chunks, layout and tail integrity with stable error codes/offsets;
   `internal/clock` maps exact rational event times to sample indices
   (nearest-sample, residual ≤ ½ sample); `internal/rtpevent` parses RTP
   anchors via `pion/rtp` with wrap-aware timestamp deltas.
2. **Fingerprint + index** — `internal/index` builds block offset records
   and half-open, zero-deviation range reads; `internal/fingerprint` binds
   format metadata to a SHA-256 digest and dedupes only when format and
   bytes both match; `internal/pipeline` runs a bounded, cancellable pool
   whose merge order depends only on block index.
3. **Archive commit + recovery** — `internal/archive` writes blocks via
   temp-file + atomic rename, a self-verifying manifest, resumable
   checkpoints and an ISO BMFF `uuid` receipt (go-mp4) whose manifest
   digest is verified before the archive is marked complete.

`internal/app` orchestrates the three subsystems; `internal/fixture`
generates deterministic material; `internal/verify` renders the
per-item report; `cmd/mediavault` is the terminal entry point.

## Engineering guarantees

- Block files are content-addressed and committed atomically only after
  digest verification; reruns reuse them and never double-count.
- Cancellation (context / SIGINT / SIGTERM) propagates read → process →
  merge → write; only validated, committed blocks survive, with a
  resumable checkpoint.
- Reads stay inside the explicit input directory; writes stay inside the
  working directory.
- Quality gates are never relaxed for a volume target; overshoot is
  reported truthfully instead of dropping samples.
