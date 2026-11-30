// Package pipeline wires the transport, container, index, range and DAG
// subsystems into one reproducible processing flow.
//
// The flow is expressed as five idempotent DAG nodes:
//
//	ingest -> scan -> index -> read -> checksum
//
// Each node derives its idempotency key from its input interval, static
// config and dependency summaries, so an interrupted run resumes by reusing
// every completed node and re-executing only the remaining tail.
package pipeline

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"mediakernel/internal/dag"
	"mediakernel/internal/fault"
	"mediakernel/internal/index"
	"mediakernel/internal/mp4scan"
	rng "mediakernel/internal/range"
	"mediakernel/internal/verify"
)

// Window is a half-open time window in rational seconds.
type Window struct {
	StartNum, StartDen int64
	EndNum, EndDen     int64
}

// Config describes one pipeline invocation.
type Config struct {
	// Trace holds the RTP envelope bytes; nil skips transport reassembly and
	// Object is used directly as the container input.
	Trace []byte
	// Object is the expected reassembled container (nil when Trace is set).
	Object []byte
	// Window selects the half-open read range in rational media seconds.
	Window Window
	// MaxPending bounds the reorder buffer.
	MaxPending int
}

// Report is the structured result of a completed run.
type Report struct {
	TrackCount   int
	IndexEntries int
	SamplesRead  int
	SHA256       string
	Reused       int
}

func digestBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// nodeConfig renders a stable per-node config string.
func nodeConfig(kind string, payload any) string {
	raw, _ := json.Marshal(payload)
	return kind + ":" + string(raw)
}

// Build constructs the five pipeline nodes. The returned nodes are
// self-contained closures over cfg and may be handed to any dag.Scheduler.
func Build(cfg Config) ([]*dag.Node, error) {
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = 1 << 16
	}
	if cfg.Window.EndDen == 0 || cfg.Window.StartDen == 0 {
		return nil, fault.New(fault.CodeBadArgument, "zero denominator in window")
	}

	ingest := &dag.Node{
		Name:  "ingest",
		Input: dag.Interval{Start: 0, End: int64(len(inputBytes(cfg)))},
		Config: nodeConfig("ingest", map[string]any{
			"trace_len": len(cfg.Trace), "max_pending": cfg.MaxPending,
		}),
		Fn: func(rc *dag.RunContext) (dag.NodeResult, error) {
			return runIngest(cfg)
		},
	}

	scan := &dag.Node{
		Name:   "scan",
		Deps:   []string{"ingest"},
		Input:  dag.Interval{Start: 0, End: int64(len(inputBytes(cfg)))},
		Config: nodeConfig("scan", nil),
		Fn: func(rc *dag.RunContext) (dag.NodeResult, error) {
			return runScan(rc)
		},
	}

	indexNode := &dag.Node{
		Name:   "index",
		Deps:   []string{"scan"},
		Input:  dag.Interval{Start: 0, End: int64(len(inputBytes(cfg)))},
		Config: nodeConfig("index", nil),
		Fn: func(rc *dag.RunContext) (dag.NodeResult, error) {
			return runIndex(rc)
		},
	}

	read := &dag.Node{
		Name:  "read",
		Deps:  []string{"index"},
		Input: dag.Interval{Start: 0, End: int64(len(inputBytes(cfg)))},
		Config: nodeConfig("read", map[string]any{
			"sn": cfg.Window.StartNum, "sd": cfg.Window.StartDen,
			"en": cfg.Window.EndNum, "ed": cfg.Window.EndDen,
		}),
		Fn: func(rc *dag.RunContext) (dag.NodeResult, error) {
			return runRead(cfg, rc)
		},
	}

	checksum := &dag.Node{
		Name:   "checksum",
		Deps:   []string{"read"},
		Input:  dag.Interval{Start: 0, End: int64(len(inputBytes(cfg)))},
		Config: nodeConfig("checksum", nil),
		Fn: func(rc *dag.RunContext) (dag.NodeResult, error) {
			return runChecksum(rc)
		},
	}
	return []*dag.Node{ingest, scan, indexNode, read, checksum}, nil
}

func inputBytes(cfg Config) []byte {
	if cfg.Object != nil {
		return cfg.Object
	}
	return cfg.Trace
}

func runScan(rc *dag.RunContext) (dag.NodeResult, error) {
	object := rc.Deps["ingest"].Outputs["object"]
	container, err := mp4scan.Scan(bytes.NewReader(object))
	if err != nil {
		return dag.NodeResult{}, err
	}
	encoded, err := json.Marshal(container)
	if err != nil {
		return dag.NodeResult{}, err
	}
	return dag.NodeResult{
		Summary: digestBytes(encoded),
		Outputs: map[string][]byte{
			"scan":   encoded,
			"object": append([]byte(nil), object...),
		},
	}, nil
}

func runIndex(rc *dag.RunContext) (dag.NodeResult, error) {
	var container mp4scan.Container
	if err := json.Unmarshal(rc.Deps["scan"].Outputs["scan"], &container); err != nil {
		return dag.NodeResult{}, fault.New(fault.CodeCorruptBox, "scan decode: %v", err)
	}
	idx, err := index.Build(&container)
	if err != nil {
		return dag.NodeResult{}, err
	}
	encoded := encodeIndex(idx)
	return dag.NodeResult{
		Summary: digestBytes(encoded),
		Outputs: map[string][]byte{
			"index":  encoded,
			"scan":   append([]byte(nil), rc.Deps["scan"].Outputs["scan"]...),
			"object": append([]byte(nil), rc.Deps["scan"].Outputs["object"]...),
		},
	}, nil
}

func runRead(cfg Config, rc *dag.RunContext) (dag.NodeResult, error) {
	// The index node transparently carries the scan payload forward so the
	// read node can depend on "index" alone while rebuilding the index.
	var container mp4scan.Container
	if err := json.Unmarshal(rc.Deps["index"].Outputs["scan"], &container); err != nil {
		return dag.NodeResult{}, fault.New(fault.CodeCorruptBox, "scan decode: %v", err)
	}
	idx, err := index.Build(&container)
	if err != nil {
		return dag.NodeResult{}, err
	}
	start, err := fracRat(cfg.Window.StartNum, cfg.Window.StartDen)
	if err != nil {
		return dag.NodeResult{}, err
	}
	end, err := fracRat(cfg.Window.EndNum, cfg.Window.EndDen)
	if err != nil {
		return dag.NodeResult{}, err
	}
	object := rc.Deps["index"].Outputs["object"]
	var matched bytes.Buffer
	var count int
	tracks := idx.OrderedTracks()
	var bounds []rng.Bounds
	for _, trackID := range tracks {
		s, err := idx.SecondsToTicks(trackID, start)
		if err != nil {
			return dag.NodeResult{}, err
		}
		e, err := idx.SecondsToTicks(trackID, end)
		if err != nil {
			return dag.NodeResult{}, err
		}
		bounds = append(bounds, rng.Bounds{TrackID: trackID, Start: uint64(s), End: uint64(e)})
	}
	results, err := rng.ReadMulti(idx, bounds)
	if err != nil {
		return dag.NodeResult{}, err
	}
	for _, res := range results {
		for _, m := range res.Samples {
			buf, err := rng.SampleBytes(bytes.NewReader(object), m)
			if err != nil {
				return dag.NodeResult{}, err
			}
			matched.Write(buf)
			count++
		}
	}
	meta := []byte(fmt.Sprintf("tracks=%d samples=%d", len(tracks), count))
	return dag.NodeResult{
		Summary: digestBytes(matched.Bytes()),
		Outputs: map[string][]byte{
			"matched": matched.Bytes(),
			"meta":    meta,
		},
	}, nil
}

func runChecksum(rc *dag.RunContext) (dag.NodeResult, error) {
	matched := rc.Deps["read"].Outputs["matched"]
	d := verify.Bytes(matched)
	return dag.NodeResult{
		Summary: d.SHA256,
		Outputs: map[string][]byte{
			"sha256": []byte(d.SHA256),
			"meta":   append([]byte(nil), rc.Deps["read"].Outputs["meta"]...),
		},
	}, nil
}
