package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigValidation(t *testing.T) {
	if _, err := NewPool(0, 4, nil); err == nil || err.(*Error).Code != ErrPoolConfig {
		t.Fatalf("want %s, got %v", ErrPoolConfig, err)
	}
	if _, err := NewPool(2, -1, func(context.Context, Job) Result { return Result{} }); err == nil {
		t.Fatal("negative queue capacity must be rejected")
	}
}

func TestDeterministicMergeAcrossWorkerCounts(t *testing.T) {
	const n = 40
	jobs := make([]Job, n)
	for i := range jobs {
		jobs[i] = Job{Index: i, Tag: int64(i)}
	}
	// Workers sleep on staggered timers so completion order differs
	// from index order; every run must still merge by index.
	process := func(ctx context.Context, job Job) Result {
		time.Sleep(time.Duration((job.Index*7)%13) * time.Millisecond)
		return Result{Job: job}
	}
	var reference []Result
	for _, workers := range []int{1, 2, 4, 8} {
		ctx := context.Background()
		got, err := Run(ctx, workers, 8, jobs, process)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != n {
			t.Fatalf("workers=%d: want %d results, got %d", workers, n, len(got))
		}
		for i, r := range got {
			if r.Job.Index != i {
				t.Fatalf("workers=%d: position %d got index %d", workers, i, r.Job.Index)
			}
		}
		if reference == nil {
			reference = got
			continue
		}
		for i := range got {
			if got[i].Job != reference[i].Job {
				t.Fatalf("worker count changed merged order at %d", i)
			}
		}
	}
}

func TestCancellationPropagates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started, finished int64
	block := make(chan struct{})
	process := func(ctx context.Context, job Job) Result {
		atomic.AddInt64(&started, 1)
		select {
		case <-block:
			atomic.AddInt64(&finished, 1)
			return Result{Job: job}
		case <-ctx.Done():
			return Result{Job: job, Err: newErr(ErrCancelled, "worker saw cancellation")}
		}
	}
	pool, err := NewPool(2, 2, process)
	if err != nil {
		t.Fatal(err)
	}
	queue := make(chan Job, 2)
	results := pool.Run(ctx, queue)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			select {
			case queue <- Job{Index: i}:
			case <-ctx.Done():
				return
			}
		}
	}()

	// Wait until both workers are parked, then cancel.
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt64(&started) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	wg.Wait()
	close(queue)

	// Merge must surface cancellation; the channel always settles.
	if _, err := Merge(ctx, results); err == nil || err.(*Error).Code != ErrCancelled {
		t.Fatalf("merge must report %s, got %v", ErrCancelled, err)
	}
	if atomic.LoadInt64(&finished) != 0 {
		t.Fatal("blocked workers must not complete after cancellation")
	}
}

func TestPerJobFailuresAreIsolated(t *testing.T) {
	jobs := []Job{{Index: 0}, {Index: 1}, {Index: 2}, {Index: 3}}
	boom := errors.New("block failed")
	process := func(ctx context.Context, job Job) Result {
		if job.Index == 2 {
			return Result{Job: job, Err: boom}
		}
		return Result{Job: job}
	}
	results, err := Run(context.Background(), 2, 4, jobs, process)
	if err != nil {
		t.Fatal(err)
	}
	ok, failed := Partition(results)
	if len(ok) != 3 || len(failed) != 1 || failed[0].Job.Index != 2 {
		t.Fatalf("isolation broken: ok=%d failed=%v", len(ok), failed)
	}
	if got := fmt.Sprintf("%d", len(results)); got != "4" {
		t.Fatal("every job must produce exactly one result")
	}
}
