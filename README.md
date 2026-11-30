# streamcheck

A reusable, deterministic Go media-processing core for regional live
distribution. It ingests fragmented MP4, RTP and timed-metadata inputs,
reconstructs a single verifiable common timeline across renditions, emits
segment manifests and validates the temporal relationship of every cue and
metadata event.

Everything is fully synthetic and generated in-process: no external files,
network calls or services are required.

## Toolchain

- Go (the module targets `go 1.23` semantics; pinned deps may raise the
  toolchain directive, and any current Go toolchain can build it)
- Pinned dependencies in `go.mod` / `go.sum`:
  - `github.com/abema/go-mp4 v1.7.4` — fMP4 fragment and emsg reading/writing
  - `github.com/pion/rtp v1.10.6` — RTP header, sequence and payload parsing

## Layout (data flows top to bottom)

| Package      | Responsibility |
|--------------|----------------|
| `timeline`   | Rational time bases, modular unwrap, shared 90 kHz clock, structured errors, shared model types |
| `fixture`    | Deterministic synthetic frames/audio, fMP4 + RTP + sidecar generation, damage injection, stats |
| `ingest`     | Resynchronizing fMP4, RTP and metadata parsers; offset-preserving recoverable errors |
| `transform`  | Gradual clock-drift measurement/correction and multi-rendition keyframe alignment |
| `manifest`   | Keyframe-bound segment planning and deterministic JSON/key=value output |
| `validate`   | Event time-relationship checks, boundary verification and the run report |
| `pipeline`   | Reusable orchestration core (parse → transform → manifest → validate) |
| `cmd/streamcheck` | Thin terminal adapter; only drives `pipeline` |

## Build, test and run

```sh
go mod tidy
go build -o /tmp/streamcheck ./cmd/streamcheck
go test ./...

/tmp/streamcheck demo   --case normal   --out /tmp/stream-normal
/tmp/streamcheck demo   --case damaged  --out /tmp/stream-damaged
/tmp/streamcheck verify --dir /tmp/stream-normal
```

Demo cases:

- `normal` — clean fragments/RTP with a small correctable drift; zero errors.
- `damaged` — truncated emsg, ambiguous modular wrap and out-of-window packet
  loss; all reported with source offsets, recoverable segments still produced.
- `fatal-drift` — skew beyond the configured threshold; alignment rejected.

## Guarantees

- Native tick scale, time base and converted value are retained on every
  timestamp. Modular unwrap accepts only unambiguous continuations; an
  equidistant jump is a time-base error, never a silent shift.
- Every error carries track, pipeline stage, original byte offset and a
  recoverable flag. Corrupt boxes/cues let scanning continue at the next
  recoverable unit and never overwrite earlier error records.
- RTP duplicates are dropped, in-window disorder is reordered and
  out-of-window losses become contiguous gap records; no media is invented.
- Segments cut only on confirmed keyframes. Rendition start/end differences
  must stay within one common-clock tick or alignment fails with a reason.
- Repeated runs over identical samples produce byte-identical manifests and
  identical frame/segment hashes and stats.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Verification passed |
| `1` | Bad command or arguments |
| `2` | Unrecoverable business-input error |
