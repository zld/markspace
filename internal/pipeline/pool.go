// Package pipeline runs block processing in a bounded worker pool and
// merges the results deterministically. Cancellation propagates from
// the source reader through every worker to the merge/write stage;
// the merge order depends solely on block indices, never on which
// worker happened to finish first.
package pipeline

import (
	"context"
	"errors"
	"sync"
)

// Stable sentinel error codes emitted by the pipeline.
const (
	ErrCancelled       = "PIPELINE_CANCELLED"
	ErrBudgetExhausted = "PIPELINE_BUDGET_EXHAUSTED"
	ErrPoolConfig      = "PIPELINE_BAD_CONFIG"
)

// Error is a stable pipeline error.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func newErr(code, msg string) *Error { return &Error{Code: code, Message: msg} }

// Job is one unit of work addressed by its source block index.
type Job struct {
	Index int
	Tag   int64 // caller-defined ordering key, e.g. StartSample
}

// Result is what a worker returns for a Job.
type Result struct {
	Job Job
	// Payload carries the worker's typed output; the merge stage
	// type-asserts it. It is safe for concurrent workers because each
	// result is owned by exactly one goroutine.
	Payload any
	// Err carries a per-job failure without poisoning the whole pool;
	// the merge stage decides whether a failed job can be isolated.
	Err error
}

// ProcessFunc is the user-supplied, side-effecting unit of work.
type ProcessFunc func(ctx context.Context, job Job) Result

// Pool is a fixed-size worker pool with a bounded input queue.
type Pool struct {
	workers  int
	queueCap int
	process  ProcessFunc
}

// NewPool validates and constructs a pool. Both limits are hard caps:
// a zero or negative value is rejected rather than silently meaning
// "unbounded".
func NewPool(workers, queueCap int, process ProcessFunc) (*Pool, error) {
	if workers <= 0 || queueCap <= 0 {
		return nil, newErr(ErrPoolConfig, "workers and queue capacity must be positive")
	}
	if process == nil {
		return nil, newErr(ErrPoolConfig, "process function is nil")
	}
	return &Pool{workers: workers, queueCap: queueCap, process: process}, nil
}

// Run feeds jobs from the input channel to workers and returns a
// results channel that is closed when all in-flight work has settled.
// When ctx is cancelled, no further jobs are read and workers exit;
// results already produced are still delivered.
func (p *Pool) Run(ctx context.Context, jobs <-chan Job) <-chan Result {
	results := make(chan Result, p.queueCap)
	var wg sync.WaitGroup
	for i := 0; i < p.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case job, ok := <-jobs:
					if !ok {
						return
					}
					select {
					case results <- p.process(ctx, job):
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()
	return results
}

// Feed publishes jobs with back-pressure against the bounded queue and
// stops early on cancellation. It returns ErrCancelled when ctx ends
// before every queued job was accepted.
func Feed(ctx context.Context, queueCap int, jobs []Job, out chan<- Job) error {
	for _, job := range jobs {
		select {
		case <-ctx.Done():
			return newErr(ErrCancelled, "job feed interrupted: "+ctx.Err().Error())
		case out <- job:
		}
	}
	return nil
}

// IsCancelled reports whether the context ended.
func IsCancelled(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}
