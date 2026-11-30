# mediad — incremental media processing pipeline

A pure-local, dependency-pinned Go service that ingests HLS/DASH playlists
and fMP4/RTP media, builds a content-addressed index, recomputes only the
assets affected by a change, and can deterministically resume after an
interruption.

## Layout

| package | responsibility |
|---|---|
| `internal/clock` | single nanosecond time base shared by every subsystem |
| `internal/errorsx` | structured errors: category + input path + segment index |
| `internal/manifest` | HLS media playlist and DASH MPD parsers (`hls.go`, `dash.go`) |
| `internal/media` | fMP4 box/sample/byte-range scanner (`mp4.go`), RTP sequence/timestamp checks (`rtp.go`), deterministic segment writer |
| `internal/index` | content/encapsulation digests (`digest.go`) and SQLite incremental store with transitive invalidation (`store.go`) |
| `internal/task` | durable `queued→running→checkpointed→failed/complete` state machine, stage checkpoints, pipeline orchestration |
| `internal/merge` | deterministic, stable-key playlist renderer |
| `internal/quality` | target/actual bitrate, PSNR, playlist-to-sample alignment |
| `internal/fixture` | seed-driven local HLS/DASH + fMP4 + RTP generator and corruption cases |
| `cmd/mediad` | terminal acceptance entry point |

## Build, test, demo

```sh
go mod tidy
go build -o ./mediad ./cmd/mediad
go test ./...

./mediad demo --work ./tmp/normal --seed 7          # first run: recompute
./mediad demo --work ./tmp/normal --seed 7          # second run: full reuse
./mediad demo --work ./tmp/bad --case truncated-box
./mediad demo --work ./tmp/boundary --case partial-manifest
./mediad demo --work ./tmp/resume --interrupt-after index
./mediad demo --work ./tmp/resume --resume
```

Corruption cases: `truncated-box`, `time-regress`, `partial-manifest`,
`duplicate-rtp`. Add `--format dash` to exercise the DASH path.

### Exit codes

| code | meaning |
|---|---|
| 0 | success |
| 2 | corrupt input (structured error prints category, path, segment) |
| 3 | task or storage error |
| 4 | simulated interruption; task stays `checkpointed` and is resumable |

## Incremental model

* **Content digest** (SHA-256 of segment bytes) identifies media change.
* **Encapsulation digest** (canonical JSON of timescale/sample/byte-range
  profile) identifies manifest/encapsulation change independent of payload.
* A changed segment invalidates only its dependent assets; the store
  sweeps the dependency graph to a fixed point inside one transaction.
* The task key is `SHA256(input digest, canonical params, processor version)`,
  so identical work always maps to the same task and merged playlist digest.
* Each stage atomically writes its result and checkpoint *before* the task
  state advances, so resume never re-appends output.

## Go toolchain note

The three direct dependencies are pinned exactly as required:
`abema/go-mp4 v1.7.4`, `pion/rtp v1.10.6`, `modernc.org/sqlite v1.34.5`.
The sqlite module's transitive `modernc.org/libc` requires a newer language
version, so `go mod tidy` sets the `go` directive accordingly even though
the code itself only uses long-stable language features.
