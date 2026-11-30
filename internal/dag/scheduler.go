// Package dag runs interdependent, idempotent processing nodes.
//
// A node's identity for caching purposes is a SHA-256 over its input
// interval, static config and the summaries of every dependency result.
// Changing an input therefore changes exactly the affected node and its
// transitive dependents; every other node is reused from the on-disk state.
// Outputs are staged to temp files and only linked after a successful run, so
// a failed attempt can never leave partially appended output behind.
package dag

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"mediakernel/internal/fault"
)

// Interval is the input byte range a node consumes.
type Interval struct {
	Start int64
	End   int64
}

// NodeResult is what a node hands back to the scheduler and its dependents.
type NodeResult struct {
	Summary string            // deterministic digest of the result
	Outputs map[string][]byte // logical name -> bytes (persisted on success)
}

// RunContext is passed to a node function.
type RunContext struct {
	Node    *Node
	Deps    map[string]NodeResult
	Attempt int // 1-based, incremented by the retry wrapper
}

// Node is one unit of work.
type Node struct {
	Name   string
	Deps   []string
	Input  Interval
	Config string
	Fn     func(*RunContext) (NodeResult, error)
}

// Scheduler executes a node graph with durable per-node state.
type Scheduler struct {
	dir         string
	workers     int
	mu          sync.Mutex
	records     map[string]*nodeRecord
	nodeByName  map[string]*Node
	reused      int
	lastResults map[string]NodeResult
}

// NewScheduler opens (or creates) the durable state under dir.
func NewScheduler(dir string, workers int) (*Scheduler, error) {
	if workers <= 0 {
		workers = 1
	}
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0o755); err != nil {
		return nil, err
	}
	s := &Scheduler{dir: dir, workers: workers, records: map[string]*nodeRecord{}}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// IdempotencyKey computes the cache key of n given dependency summaries.
func IdempotencyKey(n *Node, depSummaries map[string]string) string {
	h := sha256.New()
	write := func(s string) { h.Write([]byte(s)); h.Write([]byte{0}) }
	write(n.Name)
	writeInt := func(v int64) {
		var b [8]byte
		for i := 0; i < 8; i++ {
			b[i] = byte(v >> (8 * i))
		}
		h.Write(b[:])
	}
	writeInt(n.Input.Start)
	writeInt(n.Input.End)
	write(n.Config)
	deps := append([]string(nil), n.Deps...)
	sort.Strings(deps)
	for _, d := range deps {
		write(d)
		write(depSummaries[d])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Run executes every node. Nodes complete under the same idempotency key are
// reused without invoking their function.
func (s *Scheduler) Run(nodes []*Node, retry *RetryPolicy) (map[string]NodeResult, error) {
	byName, topo, err := validate(nodes)
	if err != nil {
		return nil, err
	}
	s.nodeByName = byName
	s.lastResults = map[string]NodeResult{}
	s.reused = 0
	pending := map[string]bool{}
	for _, n := range topo {
		pending[n] = true
	}
	for len(pending) > 0 {
		ready := s.pickReady(topo, pending)
		if len(ready) == 0 {
			return nil, s.blockingFault(topo, pending)
		}
		if err := s.runBatch(ready, retry); err != nil {
			return s.lastResults, err
		}
		for _, n := range ready {
			delete(pending, n.Name)
		}
	}
	return s.lastResults, nil
}

// pickReady returns pending nodes whose dependencies are already complete.
func (s *Scheduler) pickReady(topo []string, pending map[string]bool) []*Node {
	var ready []*Node
	for _, name := range topo {
		if !pending[name] {
			continue
		}
		n := s.nodeByName[name]
		depsDone := true
		for _, d := range n.Deps {
			if _, ok := s.lastResults[d]; !ok {
				depsDone = false
			}
		}
		if depsDone {
			ready = append(ready, n)
		}
	}
	return ready
}

// runBatch executes ready nodes under the worker semaphore.
func (s *Scheduler) runBatch(ready []*Node, retry *RetryPolicy) error {
	sem := make(chan struct{}, s.workers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for _, n := range ready {
		n := n
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			res, reused, err := s.runOne(n, retry)
			mu.Lock()
			defer mu.Unlock()
			if reused {
				s.reused++
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if err == nil {
				s.lastResults[n.Name] = res
			}
		}()
	}
	wg.Wait()
	return firstErr
}

// runOne reuses a cached node or executes it with retries and persists output.
func (s *Scheduler) runOne(n *Node, retry *RetryPolicy) (res NodeResult, reused bool, err error) {
	// Snapshot dependency results under the lock: sibling goroutines may be
	// writing their results into the same map concurrently.
	s.mu.Lock()
	depSummaries := map[string]string{}
	depResults := map[string]NodeResult{}
	for _, d := range n.Deps {
		r := s.lastResults[d]
		depResults[d] = r
		depSummaries[d] = r.Summary
	}
	key := IdempotencyKey(n, depSummaries)
	if rec, ok := s.records[n.Name]; ok && rec.Status == "done" && rec.Key == key {
		cached, lerr := s.loadResult(rec)
		s.mu.Unlock()
		if lerr != nil {
			return NodeResult{}, false, lerr
		}
		return cached, true, nil
	}
	s.mu.Unlock()

	if retry == nil {
		retry = DefaultRetryPolicy()
	}
	out, rerr := retry.execute(n, depResults)
	if rerr != nil {
		s.recordFailure(n, key, rerr)
		return NodeResult{}, false, fault.AtNode(rerr, n.Name)
	}
	if perr := s.persistSuccess(n, key, out); perr != nil {
		return NodeResult{}, false, perr
	}
	return out, false, nil
}

// ReusedCount reports how many nodes were served from cache on the last run.
func (s *Scheduler) ReusedCount() int { return s.reused }
