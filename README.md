# medialint

Offline delivery lint for multilingual game dialogue, subtitles and sound
effects. It scans raw video bitstreams for complete units, reconciles a
keyframe index (including its RTP source records) against what the stream
actually contains, checks each language pack's cues against the video
timeline on one integer timebase, and repairs only the affected byte ranges
through a write-ahead journal that is crash-safe and idempotent.

Everything is local and deterministic. Fixtures are generated from a seed;
nothing is read from disk or the network.

## Requirements

- macOS (Darwin), Go 1.23
- `github.com/abema/go-mp4 v1.4.1` (codec configuration records)
- `github.com/pion/rtp v1.8.11` (RTP source sequence and byte ranges)

## Build and test

```sh
go mod tidy
go build ./...
go test ./...
```

## Demo

```sh
go run ./cmd/medialint demo --seed 7 --recover
```

Flags:

| flag | meaning |
| --- | --- |
| `--seed N` | fixture generation seed (default 7) |
| `--recover` | demonstrate crash-then-recover of an interrupted commit |
| `--dir PATH` | transaction directory (default: a fresh temp dir) |
| `--fault-tamper-journal` | corrupt the journal before recovery, to exercise exit code 2 |

The demo generates six samples:

| sample | purpose |
| --- | --- |
| `01-normal` | healthy stream, index and cues; **0 anomalies** |
| `02-truncated-tail` | last unit has no confirmable end; not indexed |
| `03-corrupt-unit` | mid-stream corrupt NAL; scan resumes; **3 anomaly classes** (scan, frame type, RTP source) |
| `04-index-missing` | the index omits a keyframe the stream contains |
| `05-delivery-drift` | a language pack's subtitle cue drifts outside its video window |
| `06-commit-interrupt` | only the damaged range `[205,247)` is rebuilt; commit completes on recovery; a rerun does not recommit |

Each finding lists the anomaly code, severity, stage, input byte range,
failure byte offset, integer time interval (ticks and milliseconds), time and
byte deviation, and a SHA-256 digest. Each sample and the whole report carry a
SHA-256 that is identical across repeated runs with the same seed.

## Exit codes

| code | meaning |
| --- | --- |
| 0 | processing and validation passed; no anomalies |
| 1 | media anomalies were found |
| 2 | journal, input, or recovery validation failed |

## Architecture

| package | responsibility |
| --- | --- |
| `internal/model` | integer timebase, intervals, byte ranges, the shared structured error |
| `internal/scan` | H.264/H.265 Annex-B and AV1 OBU scanning with preserved offsets |
| `internal/index` | keyframe index validation, codec config records, RTP source checks |
| `internal/bundle` | per-language cue reconciliation against video segments |
| `internal/txn` | hash-chained write-ahead journal, staging, atomic commit, recovery |
| `internal/report` | deterministic, sorted report rendering and exit-code selection |
| `internal/fixture` | seeded, self-contained fixture generation |
| `internal/app` | the reusable pipeline the command drives |
| `cmd/medialint` | terminal entry point; contains no processing logic |

### Design notes

- **Integer time only.** All media times are `int64` ticks on one shared
  timebase. Milliseconds/microseconds convert with exact half-away-from-zero
  rounding; floats never accumulate.
- **Truncated units are never indexed.** A trailing unit without a following
  start code is complete only if it carries an explicit end-of-stream NAL.
- **Scanning recovers.** A corrupt unit does not stop the scan; the next start
  code still gives a confirmable boundary.
- **The journal is the source of truth.** Records are hash-chained; any edit,
  reordering, or truncation is detected and refused with a byte position.
  `commit-begin` makes an interrupted commit finishable; a journal with staged
  writes but no `commit-begin` rolls back to the input.
- **Reruns never double-commit.** Once committed, recovery is a no-op and the
  committed digest is verified.
- **The input is bounded.** Reading more than the configured limit fails
  explicitly; it is never silently truncated.

## Layout

```
go.mod
cmd/medialint/main.go
internal/model/{time.go,error.go}
internal/scan/{scan.go,nal.go,obu.go}
internal/index/validate.go
internal/bundle/cue.go
internal/txn/{journal.go,journal_ops.go,recover.go}
internal/report/stable.go
internal/fixture/generate.go
internal/app/app.go
```
