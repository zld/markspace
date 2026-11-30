// Package worker executes a planned rebuild with a bounded goroutine pool.
// Each timeline point is an independent task: one failure records its position
// while the other tasks continue, and the assembled mapping is deterministic
// regardless of scheduling order.
package worker

import (
	"fmt"
	"sort"
	"sync"

	"mediatrace/internal/ingest"
	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
)

// Entry is one item-level delivery record in the output mapping.
type Entry struct {
	ItemID       int32         `json:"item_id"`
	Source       ingest.Source `json:"source"`
	SourceOffset int64         `json:"source_offset"`
	MediaNanos   int64         `json:"media_nanos"`
	EventNanos   int64         `json:"event_nanos"`
	RTPNanos     int64         `json:"rtp_nanos"`
	LateNanos    int64         `json:"late_nanos"`
	OutputBytes  int64         `json:"output_bytes"`
	Status       string        `json:"status"` // OK or stable error code
}

// TaskFailure pins a failed task to its timeline position.
type TaskFailure struct {
	ItemID int32  `json:"item_id"`
	Index  int    `json:"index"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// Result is the worker pool output.
type Result struct {
	Profile string        `json:"profile"`
	Entries []Entry       `json:"entries"`
	Failed  []TaskFailure `json:"failed"`
	// TotalOutputBytes sums every produced entry's output size.
	TotalOutputBytes int64 `json:"total_output_bytes"`
}

// averageInput returns the mean per-item input byte size used to select the
// encoded entry width.
func averageInput(st *rebuild.State) int64 {
	if len(st.Points) == 0 {
		return 0
	}
	var total int64
	for _, pt := range st.Points {
		total += pt.InputBytes
	}
	return total / int64(len(st.Points))
}

// headerSize returns the fixed profile header, matching planner.Header*.
func headerSize(profile string) int64 {
	switch profile {
	case "compact":
		return planner.HeaderCompact
	case "balanced":
		return planner.HeaderBalanced
	case "full":
		return planner.HeaderFull
	default:
		return planner.HeaderCompact
	}
}

// Run executes one entry per timeline point using at most workers goroutines.
// workers is clamped to [1, ingest.MaxWorkers]. The per-item encoded size is
// taken from planner.EntrySizeFor so planned and produced bytes always agree.
func Run(st *rebuild.State, plan *planner.Plan, workers int) *Result {
	if workers < 1 {
		workers = 1
	}
	if workers > ingest.MaxWorkers {
		workers = ingest.MaxWorkers
	}
	res := &Result{Profile: "none"}
	if plan == nil || !plan.Feasible || plan.Selected == nil {
		return res
	}
	res.Profile = plan.Selected.Name
	avgInput := averageInput(st)
	size := planner.EntrySizeFor(plan.Selected.Name, avgInput)

	type slot struct {
		index int
		entry Entry
		err   *TaskFailure
	}
	slots := make([]slot, len(st.Points))
	jobs := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex // only guards failure append; slots are index-owned

	worker := func() {
		defer wg.Done()
		for i := range jobs {
			pt := st.Points[i]
			e := Entry{
				ItemID:       pt.ItemID,
				Source:       pt.Source,
				SourceOffset: pt.SourceOffset,
				MediaNanos:   pt.MediaNanos,
				EventNanos:   pt.EventNanos,
				RTPNanos:     pt.RTPNanos,
				LateNanos:    pt.LateNanos,
				OutputBytes:  size,
				Status:       ingest.CodeOK,
			}
			var fail *TaskFailure
			if pt.MediaNanos < 0 {
				fail = &TaskFailure{
					ItemID: pt.ItemID, Index: i, Code: ingest.CodeTaskFailed,
					Detail: fmt.Sprintf("negative media time %d", pt.MediaNanos),
				}
				e.Status = ingest.CodeTaskFailed
			}
			mu.Lock()
			if fail != nil {
				res.Failed = append(res.Failed, *fail)
			}
			mu.Unlock()
			slots[i] = slot{index: i, entry: e}
		}
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go worker()
	}
	for i := range st.Points {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	// Reassemble in timeline order so scheduling never affects the mapping.
	res.Entries = make([]Entry, 0, len(slots))
	res.TotalOutputBytes = headerSize(res.Profile)
	for _, s := range slots {
		res.Entries = append(res.Entries, s.entry)
		res.TotalOutputBytes += s.entry.OutputBytes
	}
	sort.SliceStable(res.Failed, func(i, j int) bool {
		return res.Failed[i].Index < res.Failed[j].Index
	})
	return res
}
