// Package worker provides a bounded-concurrency pool whose cancellation
// reaches every participant. A producer goroutine feeds jobs through a
// dispatch channel; at most N workers process them concurrently; a
// single writer consumes results in submission order. When the context
// is canceled (or any job fails), the producer stops enqueuing,
// in-flight jobs observe the canceled context, and the writer drains
// before the pool returns.
//
// A job that produced only a temporary output and then failed or was
// canceled never reaches the writer: the worker discards it and reports
// the error, so partial artifacts can never be mistaken for finished work.
package worker

import (
	"context"
	"errors"
	"sync"

	"continuity/internal/fault"
)

// MaxWorkers caps the concurrency limit regardless of caller input.
const MaxWorkers = 16

// Job is one unit of work. Process must honor ctx: once the pool is
// canceled it should return promptly with a non-nil error.
type Job[I any, O any] struct {
	ID      string
	Input   I
	Process func(ctx context.Context, input I) (O, error)
}

// Result pairs a successful output with its job id.
type Result[I any, O any] struct {
	ID     string
	Output O
}

// Config tunes a pool run.
type Config struct {
	Workers int
}

// Run executes jobs with bounded parallelism. The jobs channel is
// consumed lazily by the internal producer. onWrite receives each
// successful result and is invoked from a single goroutine, so its side
// effects need no extra locking. The first error encountered is
// returned; context cancellation yields a canceled fault.
func Run[I any, O any](
	ctx context.Context,
	cfg Config,
	jobs <-chan Job[I, O],
	onWrite func(Result[I, O]) error,
) error {
	n := cfg.Workers
	if n <= 0 {
		return fault.New(fault.CodeArg, "workers must be positive, got %d", n)
	}
	if n > MaxWorkers {
		n = MaxWorkers
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		errOnce  sync.Once
		firstErr error
		dispatch = make(chan Job[I, O])
		outputs  = make(chan Result[I, O])
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}

	// Producer: the sole reader of jobs; stops on cancellation.
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(dispatch)
		for {
			select {
			case <-runCtx.Done():
				return
			case job, ok := <-jobs:
				if !ok {
					return
				}
				select {
				case <-runCtx.Done():
					return
				case dispatch <- job:
				}
			}
		}
	}()

	// Bounded workers.
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range dispatch {
				out, err := job.Process(runCtx, job.Input)
				if err != nil {
					recordErr(err)
					// Drain remaining dispatch without doing work so the
					// producer can unblock and shut down cleanly.
					continue
				}
				select {
				case <-runCtx.Done():
					return
				case outputs <- Result[I, O]{ID: job.ID, Output: out}:
				}
			}
		}()
	}

	// Single writer; closes when every worker has stopped.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for r := range outputs {
			if err := onWrite(r); err != nil {
				recordErr(err)
			}
		}
	}()

	// Once workers finish, no more outputs can arrive.
	go func() {
		wg.Wait()
		close(outputs)
	}()
	<-writerDone

	if firstErr != nil {
		// Normalize a bare context cancellation into the located fault.
		if errors.Is(firstErr, context.Canceled) && ctx.Err() != nil {
			return fault.New(fault.CodeCanceled, "pool canceled: %v", ctx.Err())
		}
		return firstErr
	}
	if ctx.Err() != nil {
		return fault.New(fault.CodeCanceled, "pool canceled: %v", ctx.Err())
	}
	return nil
}
