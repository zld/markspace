package archive

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// MaxConcurrentJobs is the concurrency limit this tool enforces. It is
// deliberately one: a job directory's checkpoint and restored file describe a
// single sequential run, and two writers would violate the atomic-checkpoint
// contract.
const MaxConcurrentJobs = 1

// jobLock is an advisory exclusive lock held for the duration of a run.
// flock is released by the kernel when the process exits, so a crash never
// leaves a stale lock that would block resume.
type jobLock struct {
	f *os.File
}

// acquireJobLock takes a non-blocking exclusive flock on dir/lock. If another
// process holds it, the run is refused with a state error rather than racing.
func acquireJobLock(dir string) (*jobLock, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, &StateError{
			Code:   CodeCheckpointMismatch,
			Detail: fmt.Sprintf("job directory %s is locked by another run (concurrency limit %d)", dir, MaxConcurrentJobs),
		}
	}
	return &jobLock{f: f}, nil
}

func (l *jobLock) release() {
	if l == nil || l.f == nil {
		return
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
	l.f = nil
}
