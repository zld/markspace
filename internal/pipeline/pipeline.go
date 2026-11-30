// Package pipeline wires the scan, timeline, index, plan, checkpoint,
// scheduler and pack subsystems into one end-to-end relay run. It owns the
// mapping from a media input to a processing DAG and turns per-node results
// into a compact report suitable for terminal output and verification.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"time"

	"relayctl/internal/checkpoint"
	"relayctl/internal/fault"
	"relayctl/internal/index"
	"relayctl/internal/pack"
	"relayctl/internal/plan"
	"relayctl/internal/samplemedia"
	"relayctl/internal/scan"
	"relayctl/internal/scheduler"
	"relayctl/internal/timeline"
)

// Input is one media contribution identified by path.
type Input struct {
	Path   string
	Bytes  []byte
	Params map[string]string
}

// NodeReport is the externally visible outcome of one DAG node.
type NodeReport struct {
	NodeKey   string
	TaskKey   string
	Reused    bool
	Recomputed bool
	BlockedBy string
	SHA256    string
	// Deliverable marks the three node-to-node distribution assets; other
	// nodes are intermediate processing artifacts.
	Deliverable bool
}

// deliverableKinds are the node kinds that produce distribution assets.
var deliverableKinds = map[string]bool{"encode": true, "pack": true}

// Report is the full result of a relay run.
type Report struct {
	Assets      []NodeReport
	Recomputed  int
	BlockedBy   string
	FaultOffset int64
	FaultCode   fault.Code
	ResumeMS    int64
	Undeliverable bool
	// RootSHA is the checksum of all delivered asset checksums in stable
	// order: the value expected to stay identical across unchanged reruns.
	RootSHA string
}

// Run executes the full pipeline for one MP4 input plus its RTP timeline.
func Run(rootDir string, in Input, streams []*samplemedia.TrackStream,
	lim scan.Limits, cons plan.Constraints, failNext map[string]bool) (*Report, error) {
	started := time.Now()
	rep := &Report{FaultOffset: -1}

	// 1. Box scan. Truncated/bad-length inputs stop here with an exact offset.
	tree, err := scan.Scan(in.Bytes, lim)
	if err != nil {
		rep.FaultCode = fault.As(err).Code
		rep.FaultOffset = fault.As(err).Loc.Offset
		rep.Undeliverable = true
		return rep, err
	}

	// 2. Timeline normalization.
	tl, err := timeline.Parse(streams, nil)
	if err != nil {
		rep.FaultCode = fault.As(err).Code
		rep.Undeliverable = true
		return rep, err
	}

	// 3. Content fingerprint and index change detection.
	fp := index.Fingerprint{
		Path:   in.Path,
		Source: index.SourceDigest(in.Bytes),
		Box:    index.BoxDigest(tree),
		Track:  index.TrackDigest(tl),
		Params: index.ParamsDigest(in.Params),
	}
	store, err := index.Open(filepath.Join(rootDir, "index.json"))
	if err != nil {
		return rep, err
	}
	changed, err := store.Changed(fp)
	if err != nil {
		return rep, err
	}

	dag := buildDAG(fp.AssetKey())
	cp, err := checkpoint.Load(filepath.Join(rootDir, "checkpoint.json"))
	if err != nil {
		return rep, err
	}
	// Resolve the full graph first so every node carries its selected
	// variant; task keys depend on the variant and must be identical on
	// every run for digest-based reuse to match.
	sub, err := dag.Closure([]string{nodePack})
	if err != nil {
		return rep, err
	}
	if err := sub.Solve(cons); err != nil {
		rep.FaultCode = fault.As(err).Code
		rep.BlockedBy = fault.As(err).Loc.Box
		return rep, err
	}
	if !changed {
		// Unchanged input: report every previously produced asset as reused,
		// performing zero recomputation.
		return reportExisting(sub, cp, rep, started), nil
	}

	// Resume-aware execution. Reuse is digest-based: an unchanged input
	// matches checkpointed nodes, while a changed input produces different
	// digests and so invalidates every affected node and its downstream.
	exec := &pipelineExecutor{fp: fp, tl: tl, tree: tree}
	results, err := scheduler.Run(sub, cp, exec, scheduler.Config{
		MaxAttempts: 3, FailNext: failNext,
	})
	rep.ResumeMS = time.Since(started).Milliseconds()

	for _, r := range results {
		nr := NodeReport{NodeKey: r.NodeKey, TaskKey: r.TaskKey,
			Reused: r.Reused, BlockedBy: r.BlockedBy,
			Deliverable: deliverableKinds[sub.Nodes[r.NodeKey].Kind]}
		if r.Asset != nil {
			nr.SHA256 = r.Asset.SHA256
		}
		if !r.Reused && r.Asset != nil {
			nr.Recomputed = true
			rep.Recomputed++
		}
		if r.BlockedBy != "" && rep.BlockedBy == "" {
			rep.BlockedBy = r.BlockedBy
		}
		rep.Assets = append(rep.Assets, nr)
	}
	if err != nil {
		rep.FaultCode = fault.As(err).Code
		rep.Undeliverable = true
		return rep, err
	}

	// 6. Persist the index entry now that every output exists.
	if err := store.Upsert(index.Entry{
		Fingerprint: fp, AssetKey: fp.AssetKey(),
		SizeBytes: int64(len(in.Bytes)), UpdatedAt: "v1",
	}); err != nil {
		return rep, err
	}
	rep.RootSHA = rootChecksum(rep.Assets)
	return rep, nil
}

// reportExisting reconstructs the asset list from checkpoint state for an
// unchanged rerun, marking every node as reused with zero recomputation.
func reportExisting(d *plan.DAG, cp *checkpoint.Checkpoint, rep *Report, started time.Time) *Report {
	rep.ResumeMS = time.Since(started).Milliseconds()
	for _, key := range d.Order {
		n := d.Nodes[key]
		taskKey := scheduler.TaskKey(n)
		inputDigest := scheduler.InputDigest(n)
		if !cp.Reusable(key, taskKey, inputDigest) {
			continue
		}
		ns := cp.State.Completed[key]
		rep.Assets = append(rep.Assets, NodeReport{
			NodeKey: key, TaskKey: taskKey, Reused: true, SHA256: ns.OutputSum,
			Deliverable: deliverableKinds[n.Kind],
		})
	}
	rep.RootSHA = rootChecksum(rep.Assets)
	return rep
}

// DeliverableCount returns the number of distribution assets (encode/pack
// nodes), excluding intermediate scan/timeline/transition artifacts.
func (r *Report) DeliverableCount() int {
	n := 0
	for _, a := range r.Assets {
		if a.Deliverable {
			n++
		}
	}
	return n
}

// ReusedCount returns how many nodes were reused from the checkpoint.
func (r *Report) ReusedCount() int {
	n := 0
	for _, a := range r.Assets {
		if a.Reused {
			n++
		}
	}
	return n
}

// Standard node keys.
const (
	nodeScan     = "scan"
	nodeTimeline = "timeline"
	nodeEncodeA  = "encode-a"
	nodeEncodeB  = "encode-b"
	nodeTrans    = "transition"
	nodePack     = "pack"
)

// buildDAG declares the six-node relay graph with two encode variants.
func buildDAG(assetKey string) *plan.DAG {
	d, err := plan.Build([]plan.Node{
		{Key: nodeScan, Kind: "scan", Inputs: []string{assetKey}},
		{Key: nodeTimeline, Kind: "timeline", DependsOn: []string{nodeScan},
			Inputs: []string{assetKey}},
		{Key: nodeEncodeA, Kind: "encode", DependsOn: []string{nodeTimeline},
			Inputs: []string{assetKey},
			Variants: []plan.Variant{
				{Name: "low", Quality: 5, Cost: 2, SizeBytes: 4096},
				{Name: "high", Quality: 9, Cost: 5, SizeBytes: 8192},
			}},
		{Key: nodeEncodeB, Kind: "encode", DependsOn: []string{nodeTimeline},
			Inputs: []string{assetKey},
			Variants: []plan.Variant{
				{Name: "low", Quality: 5, Cost: 2, SizeBytes: 2048},
				{Name: "high", Quality: 9, Cost: 5, SizeBytes: 4096},
			}},
		{Key: nodeTrans, Kind: "transition", DependsOn: []string{nodeTimeline},
			Inputs: []string{assetKey}},
		{Key: nodePack, Kind: "pack",
			DependsOn: []string{nodeScan, nodeEncodeA, nodeEncodeB, nodeTrans},
			Inputs: []string{assetKey}},
	})
	if err != nil {
		panic(err) // graph is a compile-time constant
	}
	return d
}

// pipelineExecutor renders deterministic payloads per node kind.
type pipelineExecutor struct {
	fp   index.Fingerprint
	tl   *timeline.Timeline
	tree *scan.Tree
}

func (e *pipelineExecutor) Execute(taskKey string, attempts int, inputDigest string) ([]byte, []pack.Segment, error) {
	h := sha256.New()
	h.Write([]byte(taskKey))
	h.Write([]byte{0})
	h.Write([]byte(inputDigest))
	h.Write([]byte{0})
	h.Write([]byte(e.fp.Source))
	h.Write([]byte{0})
	h.Write([]byte(itoa(attempts)))
	sum := h.Sum(nil)
	payload := append([]byte("rly:"), sum...)
	segs := []pack.Segment{{
		Source: e.fp.Path, StartByte: 0,
		EndByte: int64(len(e.fp.Source) + len(taskKey)),
	}}
	return payload, segs, nil
}

func rootChecksum(assets []NodeReport) string {
	h := sha256.New()
	for _, a := range assets {
		h.Write([]byte(a.NodeKey))
		h.Write([]byte{0})
		h.Write([]byte(a.SHA256))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
