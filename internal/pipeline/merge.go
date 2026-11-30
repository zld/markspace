package pipeline

import (
	"context"
	"sort"
)

// Merge collects worker results until the channel closes or ctx is
// cancelled, then returns them ordered by Job.Index. The output order
// is a pure function of the block indices, so changing the worker
// count cannot change the merged sequence or any derived summary.
func Merge(ctx context.Context, results <-chan Result) ([]Result, error) {
	collected, err := Drain(ctx, results)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(collected, func(i, j int) bool {
		return collected[i].Job.Index < collected[j].Job.Index
	})
	return collected, nil
}

// Drain collects every result the workers have already produced and
// stops when the channel closes or ctx is cancelled. Unlike Merge it
// does not sort and, on cancellation, returns the partial set together
// with ErrCancelled so callers can keep only work that was actually
// finished and atomically committed.
func Drain(ctx context.Context, results <-chan Result) ([]Result, error) {
	var collected []Result
	for {
		select {
		case <-ctx.Done():
			return collected, newErr(ErrCancelled, "drain interrupted: "+ctx.Err().Error())
		case r, ok := <-results:
			if !ok {
				return collected, nil
			}
			collected = append(collected, r)
		}
	}
}

// Partition splits merged results into successes and failures while
// preserving the deterministic index order within each group.
func Partition(results []Result) (ok []Result, failed []Result) {
	for _, r := range results {
		if r.Err != nil {
			failed = append(failed, r)
		} else {
			ok = append(ok, r)
		}
	}
	return ok, failed
}

// Run executes the full bounded pipeline: feed -> parallel process ->
// deterministic merge. Cancellation at any stage yields ErrCancelled.
func Run(ctx context.Context, workers, queueCap int, jobs []Job, process ProcessFunc) ([]Result, error) {
	pool, err := NewPool(workers, queueCap, process)
	if err != nil {
		return nil, err
	}
	queue := make(chan Job, queueCap)
	results := pool.Run(ctx, queue)

	feedErr := make(chan error, 1)
	go func() {
		feedErr <- Feed(ctx, queueCap, jobs, queue)
		close(queue)
	}()

	merged, err := Merge(ctx, results)
	ferr := <-feedErr
	if err != nil {
		return nil, err
	}
	if ferr != nil {
		return nil, ferr
	}
	return merged, nil
}
