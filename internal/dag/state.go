package dag

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"mediakernel/internal/fault"
)

// nodeRecord is the persisted state of one node.
type nodeRecord struct {
	Name        string
	Key         string
	Status      string // "done" | "failed"
	Summary     string
	OutputFiles map[string]string
	Fault       *fault.Error
}

func statePath(dir string) string { return filepath.Join(dir, "scheduler.json") }

// load reads the durable scheduler state. A missing file is a clean start.
func (s *Scheduler) load() error {
	buf, err := os.ReadFile(statePath(s.dir))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var recs []*nodeRecord
	if err := json.Unmarshal(buf, &recs); err != nil {
		return fault.New(fault.CodeJournalCorrupt, "dag state: %v", err)
	}
	for _, r := range recs {
		s.records[r.Name] = r
	}
	return nil
}

// flushLocked atomically rewrites the state file; caller must hold s.mu.
func (s *Scheduler) flushLocked() error {
	names := make([]string, 0, len(s.records))
	for n := range s.records {
		names = append(names, n)
	}
	sort.Strings(names)
	recs := make([]*nodeRecord, 0, len(names))
	for _, n := range names {
		recs = append(recs, s.records[n])
	}
	buf, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	tmp := statePath(s.dir) + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, statePath(s.dir))
}

// recordFailure persists a failed attempt. The wrapped error interface cannot
// survive a JSON round trip, so the chain is flattened: the node annotation is
// kept while the root cause's stable code, byte offset and track id survive.
func (s *Scheduler) recordFailure(n *Node, key string, err error) {
	fe := fault.AsError(err)
	root := fe
	for c := fault.AsError(root.Cause); c != nil; c = fault.AsError(c.Cause) {
		root = c
	}
	stored := &fault.Error{
		Code:    root.Code,
		Message: fe.Message,
		Offset:  root.Offset,
		TrackID: root.TrackID,
		Node:    n.Name,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[n.Name] = &nodeRecord{Name: n.Name, Key: key, Status: "failed", Fault: stored}
	_ = s.flushLocked()
}

// persistSuccess stages each output blob and only commits state once all
// writes landed, so a failed attempt never leaves partial output behind.
func (s *Scheduler) persistSuccess(n *Node, key string, res NodeResult) error {
	files := map[string]string{}
	for logical, data := range res.Outputs {
		fname := key[:12] + "-" + safeName(logical)
		path := filepath.Join(s.dir, "blobs", fname)
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
		files[logical] = fname
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[n.Name] = &nodeRecord{
		Name: n.Name, Key: key, Status: "done",
		Summary: res.Summary, OutputFiles: files,
	}
	return s.flushLocked()
}

// loadResult rehydrates a completed node's output from its stored blobs.
func (s *Scheduler) loadResult(rec *nodeRecord) (NodeResult, error) {
	out := NodeResult{Summary: rec.Summary, Outputs: map[string][]byte{}}
	for logical, fname := range rec.OutputFiles {
		data, err := os.ReadFile(filepath.Join(s.dir, "blobs", fname))
		if err != nil {
			return NodeResult{}, fault.New(fault.CodeJournalCorrupt,
				"missing blob for node %s: %v", rec.Name, err)
		}
		out.Outputs[logical] = data
	}
	return out, nil
}

// Output returns the stored output bytes of a completed node.
func (s *Scheduler) Output(node, logical string) ([]byte, error) {
	s.mu.Lock()
	rec, ok := s.records[node]
	s.mu.Unlock()
	if !ok || rec.Status != "done" {
		return nil, fault.New(fault.CodeNodeFailed, "node %s has no output", node).AtNode(node)
	}
	fname, ok := rec.OutputFiles[logical]
	if !ok {
		return nil, fault.New(fault.CodeNodeFailed, "node %s lacks output %q", node, logical)
	}
	return os.ReadFile(filepath.Join(s.dir, "blobs", fname))
}
