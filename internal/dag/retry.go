package dag

import (
	"time"

	"mediakernel/internal/fault"
)

// RetryPolicy governs idempotent node retries. Because node outputs are only
// persisted after a fully successful attempt (see persistSuccess), a retried
// attempt can never append duplicate output.
type RetryPolicy struct {
	MaxAttempts int           // total attempts including the first; <=1 disables retry
	Backoff     time.Duration // delay before the next attempt
	// Retryable decides whether an error is worth retrying. nil retries all.
	Retryable func(error) bool
	sleep     func(time.Duration) // overridable in tests
}

// DefaultRetryPolicy retries twice with a short linear backoff.
func DefaultRetryPolicy() *RetryPolicy {
	return &RetryPolicy{MaxAttempts: 3, Backoff: 2 * time.Millisecond,
		sleep: time.Sleep}
}

// NoRetry fails on the first error.
func NoRetry() *RetryPolicy {
	return &RetryPolicy{MaxAttempts: 1, sleep: func(time.Duration) {}}
}

// NewRetryPolicy builds a policy with an injected sleep function for tests.
func NewRetryPolicy(maxAttempts int, backoff time.Duration,
	retryable func(error) bool, sleep func(time.Duration)) *RetryPolicy {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	return &RetryPolicy{MaxAttempts: maxAttempts, Backoff: backoff,
		Retryable: retryable, sleep: sleep}
}

// execute runs n.Fn until it succeeds, the policy is exhausted, or the error
// is classified as non-retryable. The 1-based attempt count is exposed.
func (p *RetryPolicy) execute(n *Node, deps map[string]NodeResult) (NodeResult, error) {
	if p == nil {
		p = DefaultRetryPolicy()
	}
	var lastErr error
	for attempt := 1; attempt <= p.MaxAttempts; attempt++ {
		ctx := &RunContext{Node: n, Deps: deps, Attempt: attempt}
		res, err := n.Fn(ctx)
		if err == nil {
			if res.Outputs == nil {
				res.Outputs = map[string][]byte{}
			}
			return res, nil
		}
		lastErr = err
		if !p.shouldRetry(err) || attempt == p.MaxAttempts {
			break
		}
		if p.Backoff > 0 && p.sleep != nil {
			p.sleep(p.Backoff * time.Duration(attempt))
		}
	}
	fe := fault.AsError(lastErr)
	return NodeResult{}, fault.New(fault.CodeNodeFailed,
		"node %s exhausted %d attempt(s): %s", n.Name, p.MaxAttempts, fe.Message).
		AtNode(n.Name).Wrap(lastErr)
}

func (p *RetryPolicy) shouldRetry(err error) bool {
	if p.Retryable == nil {
		return true
	}
	return p.Retryable(err)
}
