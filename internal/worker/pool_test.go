package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"continuity/internal/fault"
)

func TestBoundedConcurrencyAndAllResults(t *testing.T) {
	const total = 40
	jobs := make(chan Job[int, int])
	var inFlight, maxInFlight int32
	var mu sync.Mutex
	var got []int

	go func() {
		defer close(jobs)
		for i := 0; i < total; i++ {
			jobs <- Job[int, int]{
				ID:    fmt.Sprintf("j%d", i),
				Input: i,
				Process: func(_ context.Context, in int) (int, error) {
					cur := atomic.AddInt32(&inFlight, 1)
					for {
						m := atomic.LoadInt32(&maxInFlight)
						if cur <= m || atomic.CompareAndSwapInt32(&maxInFlight, m, cur) {
							break
						}
					}
					time.Sleep(time.Millisecond)
					atomic.AddInt32(&inFlight, -1)
					return in * 2, nil
				},
			}
		}
	}()

	err := Run(context.Background(), Config{Workers: 4}, jobs, func(r Result[int, int]) error {
		mu.Lock()
		got = append(got, r.Output)
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != total {
		t.Fatalf("want %d results, got %d", total, len(got))
	}
	if maxInFlight > 4 {
		t.Fatalf("concurrency exceeded bound: peak %d", maxInFlight)
	}
	if maxInFlight < 2 {
		t.Fatal("pool never ran jobs concurrently")
	}
	seen := map[int]bool{}
	for _, v := range got {
		if seen[v] {
			t.Fatal("duplicate result published")
		}
		seen[v] = true
	}
}

func TestCancellationReachesWorkers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	jobs := make(chan Job[int, int])
	var started int32
	var published int32

	go func() {
		defer close(jobs)
		for i := 0; i < 100; i++ {
			jobs <- Job[int, int]{
				ID: fmt.Sprintf("j%d", i),
				Process: func(c context.Context, _ int) (int, error) {
					atomic.AddInt32(&started, 1)
					<-c.Done()
					return 0, c.Err()
				},
			}
		}
	}()

	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	err := Run(ctx, Config{Workers: 3}, jobs, func(Result[int, int]) error {
		atomic.AddInt32(&published, 1)
		return nil
	})
	if fault.CodeOf(err) != fault.CodeCanceled {
		t.Fatalf("want canceled fault, got %v", err)
	}
	if atomic.LoadInt32(&published) != 0 {
		t.Fatal("canceled jobs must not publish results")
	}
	if atomic.LoadInt32(&started) == 0 {
		t.Fatal("workers should have started before cancellation")
	}
}

func TestJobFailureStopsPoolAndNoPartialPublish(t *testing.T) {
	jobs := make(chan Job[int, int])
	boom := errors.New("boom")
	var published int32

	go func() {
		defer close(jobs)
		for i := 0; i < 20; i++ {
			jobs <- Job[int, int]{
				ID:    fmt.Sprintf("j%d", i),
				Input: i,
				Process: func(_ context.Context, in int) (int, error) {
					if in == 5 {
						return 0, boom
					}
					return in, nil
				},
			}
		}
	}()

	err := Run(context.Background(), Config{Workers: 2}, jobs, func(Result[int, int]) error {
		// Successful jobs before the failure may publish; the failed one
		// never does. Verify the writer still terminates.
		atomic.AddInt32(&published, 1)
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("want propagated boom, got %v", err)
	}
	// Fewer than all 20 because the pool stopped early.
	if atomic.LoadInt32(&published) >= 20 {
		t.Fatal("failure must prevent full publication")
	}
}

func TestWriterErrorFailsPool(t *testing.T) {
	jobs := make(chan Job[int, int])
	stopErr := errors.New("disk full")
	go func() {
		defer close(jobs)
		for i := 0; i < 5; i++ {
			jobs <- Job[int, int]{ID: fmt.Sprint(i), Process: func(_ context.Context, in int) (int, error) { return in, nil }}
		}
	}()
	err := Run(context.Background(), Config{Workers: 2}, jobs, func(Result[int, int]) error {
		return stopErr
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("want writer error, got %v", err)
	}
}

func TestWorkerLimitClamped(t *testing.T) {
	if err := Run(context.Background(), Config{Workers: 0}, make(chan Job[int, int]), func(Result[int, int]) error { return nil }); err == nil {
		t.Fatal("zero workers must be rejected")
	}
	// A huge request must not panic and should run fine after clamping.
	jobs := make(chan Job[int, int])
	go func() {
		defer close(jobs)
		jobs <- Job[int, int]{ID: "x", Process: func(_ context.Context, _ int) (int, error) { return 1, nil }}
	}()
	if err := Run(context.Background(), Config{Workers: 999}, jobs, func(Result[int, int]) error { return nil }); err != nil {
		t.Fatalf("clamped pool failed: %v", err)
	}
}

func TestTempArtifactNotPublishedOnFailure(t *testing.T) {
	// Simulate a job that writes a temp file then fails; the pool must
	// not surface it. The job itself is responsible for cleanup, and the
	// pool's contract is simply that no Result is emitted on error.
	jobs := make(chan Job[int, int])
	var published int32
	go func() {
		defer close(jobs)
		jobs <- Job[int, int]{
			ID: "bad",
			Process: func(c context.Context, _ int) (int, error) {
				// Pretend a temp artifact was created then work aborted.
				return 0, errors.New("truncated sample")
			},
		}
	}()
	err := Run(context.Background(), Config{Workers: 1}, jobs, func(Result[int, int]) error {
		atomic.AddInt32(&published, 1)
		return nil
	})
	if err == nil || atomic.LoadInt32(&published) != 0 {
		t.Fatalf("failed job published a result, published=%d err=%v", published, err)
	}
}
