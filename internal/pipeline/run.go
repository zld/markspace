package pipeline

import (
	"encoding/json"
	"path/filepath"
	"strconv"

	"mediakernel/internal/clock"
	"mediakernel/internal/dag"
	"mediakernel/internal/fault"
	"mediakernel/internal/index"
)

// encodedIndex is the deterministic on-wire form of an index.
type encodedIndex struct {
	TrackCount int           `json:"track_count"`
	Entries    []index.Entry `json:"entries"`
}

// encodeIndex serializes an index in a stable (track, time) order.
func encodeIndex(x *index.Index) []byte {
	ei := encodedIndex{TrackCount: x.TrackCount()}
	for _, id := range x.OrderedTracks() {
		entries, _ := x.Entries(id)
		ei.Entries = append(ei.Entries, entries...)
	}
	raw, err := json.Marshal(ei)
	if err != nil {
		panic(err) // only in-memory index data, cannot fail
	}
	return raw
}

// fracRat builds an exact rational and rejects non-positive denominators.
func fracRat(num, den int64) (clock.Rat, error) {
	r, err := clock.NewRat(num, den)
	if err != nil {
		return clock.Rat{}, err
	}
	return r, nil
}

// Run executes the pipeline with durable state under stateDir and returns a
// report. Reusing the same stateDir after an interruption reuses completed
// nodes; Report.Reused counts how many were served from cache.
func Run(cfg Config, stateDir string, workers int) (*Report, error) {
	nodes, err := Build(cfg)
	if err != nil {
		return nil, err
	}
	scheduler, err := dag.NewScheduler(filepath.Join(stateDir, "dag"), workers)
	if err != nil {
		return nil, err
	}
	results, err := scheduler.Run(nodes, dag.NoRetry())
	if err != nil {
		return nil, err
	}
	readRes, ok := results["read"]
	if !ok {
		return nil, fault.New(fault.CodeNodeFailed, "read node produced no result")
	}
	checksumRes, ok := results["checksum"]
	if !ok {
		return nil, fault.New(fault.CodeNodeFailed, "checksum node produced no result")
	}
	tracks, samples, err := parseMeta(readRes.Outputs["meta"])
	if err != nil {
		return nil, err
	}
	entries, err := countEntries(results["index"].Outputs["index"])
	if err != nil {
		return nil, err
	}
	return &Report{
		TrackCount:   tracks,
		IndexEntries: entries,
		SamplesRead:  samples,
		SHA256:       string(checksumRes.Outputs["sha256"]),
		Reused:       scheduler.ReusedCount(),
	}, nil
}

// parseMeta reads the "tracks=N samples=M" metadata produced by the read node.
func parseMeta(meta []byte) (tracks, samples int, err error) {
	values, err := parseKV(string(meta))
	if err != nil {
		return 0, 0, err
	}
	return values["tracks"], values["samples"], nil
}

func parseKV(s string) (map[string]int, error) {
	out := map[string]int{}
	i := 0
	for i < len(s) {
		j := i
		for j < len(s) && s[j] != '=' {
			j++
		}
		if j == len(s) {
			return nil, fault.New(fault.CodeNodeFailed, "bad meta %q", s)
		}
		key := s[i:j]
		k := j + 1
		for k < len(s) && s[k] != ' ' {
			k++
		}
		v, err := strconv.Atoi(s[j+1 : k])
		if err != nil {
			return nil, fault.New(fault.CodeNodeFailed, "bad meta value: %v", err)
		}
		out[key] = v
		i = k
		for i < len(s) && s[i] == ' ' {
			i++
		}
	}
	return out, nil
}

func countEntries(raw []byte) (int, error) {
	var ei encodedIndex
	if err := json.Unmarshal(raw, &ei); err != nil {
		return 0, fault.New(fault.CodeNodeFailed, "index decode: %v", err)
	}
	return len(ei.Entries), nil
}

// newPartialScheduler opens the same durable state directory Run uses, so a
// test can execute a prefix of the nodes to simulate an interruption.
func newPartialScheduler(stateDir string) (*dag.Scheduler, error) {
	return dag.NewScheduler(filepath.Join(stateDir, "dag"), 1)
}

// NewScheduler opens the durable scheduler directory used by Run. It lets the
// CLI drive a node prefix directly when simulating an interrupted process.
func NewScheduler(stateDir string, workers int) (*dag.Scheduler, error) {
	return dag.NewScheduler(filepath.Join(stateDir, "dag"), workers)
}
