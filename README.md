# mediaarchive — local Matroska/WebM + RTP archive recovery

`mediaarchive` is a terminal-only Go tool for long-term media archiving. It
scans a Matroska/WebM byte stream for structural damage, reorders a local RTP
packet capture, plans a byte-budgeted recovery, copies only validated intervals,
and writes a deterministic, traceable manifest. It never decodes or re-encodes
audio or video, and it never contacts a network service.

## Requirements

- macOS (Darwin); Go toolchain 1.24 or newer
- `github.com/abema/go-mp4 v1.7.4` for `avcC`/`hvcC` validation
- `github.com/pion/rtp v1.10.6` for RTP parsing
- No GUI, no database, no external service

The project targets Go 1.23, but the pinned `github.com/pion/rtp v1.10.6`
declares `go 1.24.0` in its own `go.mod`. `go mod tidy` therefore raises this
module's `go` directive to 1.24.0 (or the toolchain automatically upgrades);
building with Go 1.24+ is required. The `go.mod` requires both dependencies at
the exact pinned versions.

## Build and test

```sh
go mod tidy
go build ./...
go test ./...
```

The repository is validated with `go vet ./...`; every file is `gofmt`-clean.

## Demo

Generate three deterministic scenarios (normal, faults, tight budget), recover
them, and print per-scenario reports plus a bundle digest:

```sh
go run ./cmd/archive demo --seed 7 --budget 4096
```

The default `demo` runs all three scenarios. Use `--scenario normal`,
`--scenario faults`, or `--scenario tight` to run one.

Each scenario prints:

- input byte counts (media, RTP, total)
- RTP duplicate / reordered / missing packet counts and burst count
- anomaly interval count and anomaly count
- restored / skipped / failed / deferred item counts
- budget estimate, actual spend, and deviation in bytes
- restored output SHA-256 and manifest SHA-256
- the bundle digest over all scenario manifests

Exit codes:

| code | meaning |
|------|---------|
| 0 | processing complete |
| 2 | input corrupted, but the manifest was written |
| 1 | parameter, storage, or state inconsistency |

## Interrupt and resume

Stop after a stage checkpoint, then resume:

```sh
go run ./cmd/archive demo   --seed 7 --budget 4096 --interrupt-after checkpoint
go run ./cmd/archive resume --seed 7 --budget 4096
```

`--interrupt-after` accepts `checkpoint` (the scan checkpoint), `scan`,
`validate`, or `restore`. A resume regenerates the same inputs from the seed,
validates the checkpoint's job key, input digests and params, truncates any
uncommitted crash residue, and finishes the remaining scenarios. The bundle
digest of an interrupted-then-resumed run equals that of an uninterrupted run.

Resume refuses (exit 1) when the budget, seed, scenario, RTP clock parameters,
or input bytes differ from the checkpoint.

## Commands

```
archive demo    --seed N [--budget BYTES] [--dir PATH] [--scenario S] [--interrupt-after STAGE]
archive resume  --seed N [--budget BYTES] [--dir PATH]
archive verify  --seed N [--budget BYTES] [--scenario S]
archive archive --media FILE --rtp FILE --scenario S --budget BYTES [--dir PATH]
archive fixture --seed N --scenario S --out DIR [--force]
```

`verify` is a read-only dry run. `archive` runs the same pipeline on explicit
local files (the RTP file must use the documented 4-byte big-endian length
prefix). `fixture` materializes a scenario's generated inputs for inspection.

## Input formats

**Media.** A Matroska/WebM subset: EBML header, Segment, Info
(TimecodeScale), Tracks (TrackEntry with TrackNumber, TrackUID, TrackType,
CodecID, CodecPrivate, DefaultDuration), and Clusters containing Timecode,
CRC-32, SimpleBlock and BlockGroup/Block elements. Unknown-length masters
(Segment, Cluster) are bounded by the next Cluster or the parent end. Codec
Private for `V_MPEG4/ISO/AVC` and `V_MPEGH/ISO/HEVC` is parsed as `avcC`/`hvcC`
with go-mp4; other codecs are treated as opaque and not promised recoverable.

**RTP.** A local file of records, each a 4-byte big-endian length followed by
one RTP datagram. Packets are grouped by SSRC, deduplicated in an extended
16-bit sequence space that handles 65535→0 wrap, and reordered. A consecutive
missing run is reported as one half-open interval once the wait window has
observed enough later sequence positions. No packet is fabricated.

## Anomaly model

Every subsystem reports `AnomalyError` values carrying:

- a stable `code` (e.g. `EBML_BAD_VINT`, `EBML_TRUNCATED_BLOCK`,
  `CHECKSUM_MISMATCH`, `RTP_MISSING_BURST`, `BUDGET_DEFERRED`)
- the pipeline `stage`, the input `part`, and the file `offset`
- the source track, a half-open nanosecond `interval`, and a `source` label
- optional `expected` / `actual` values and a `recoverable` hint

The scanner reports a damaged header or block with its offset and resumes at the
next defensible boundary (next Cluster/Segment ID or the enclosing bound). All
times are integer nanoseconds; conversions reject negative and overflowing
values. Manifest intervals are left-closed, right-open; anomalies on different
tracks or input parts that overlap in time merge into one entry while keeping
every contributing track, part, code and offset.

## Recovery and budget

Clusters are the restore unit. A cluster is copiable only when it was fully read,
its CRC-32 (when present) passed, and its blocks passed frame-digest
validation. Budgeting applies two limits: the configured byte budget is a hard
ceiling on total spend, and a sliding-window bandwidth estimate caps the bytes
admissible around each interval. Intervals that do not fit are deferred and
recorded with their exact shortfall.

## Determinism and state

- `seed` alone determines every generated input byte.
- Params, inputs and the scenario form the task key stored in the checkpoint.
- Checkpoints are written atomically (temp file, fsync, rename) before each
  stage and after each committed cluster.
- The restored file is committed as a prefix; a resumed run truncates anything
  past the committed length, so no cluster is ever written twice.
- The manifest sorts anomalies and entries canonically; identical inputs and
  params produce byte-identical manifests and bundle digests.

State lives under `--dir` (default `archive-state`), one directory per scenario:
`checkpoint.json`, `manifest.json`, `restored.bin`, and a `lock` file enforcing
the single-job concurrency limit.

## Exit codes and limits

- 0: complete (including a requested `--interrupt-after` stop)
- 2: one or more scenarios detected corrupted input but wrote a manifest
- 1: bad parameters, locked state directory, checkpoint mismatch, or I/O error

Only local files in the documented subsets are supported; a single element is
capped at 64 MiB and each input at 256 MiB. One job may run per state directory.
