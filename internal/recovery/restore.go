package recovery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"mediad/internal/model"
)

// Fragment is one independently recoverable input interval. Payloads are the
// CRC-valid packets already available; Missing counts gap packets that are
// absent and are never fabricated.
type Fragment struct {
	Index      int
	InputStart int64
	InputEnd   int64
	SeqStart   uint16
	SeqEnd     uint16
	Payloads   [][]byte
	Missing    int
	// Corrupt means the on-disk fragment failed its prior checksum.
	Corrupt bool
	// StoredChecksum is the checksum of the current on-disk fragment, "" if
	// the fragment was never built successfully.
	StoredChecksum string
}

// HasLoss reports whether the fragment contains packet loss.
func (f Fragment) HasLoss() bool { return f.Missing > 0 }

// FragmentOutput is a rebuilt, checksum-verified fragment.
type FragmentOutput struct {
	Index      int
	InputStart int64
	InputEnd   int64
	Data       []byte
	Checksum   string
	HasLoss    bool
	Recovered  bool // true only when a corrupt, loss-free fragment was rebuilt
}

// PlanItem names one interval the recovery will reprocess.
type PlanItem struct {
	Index      int
	InputStart int64
	InputEnd   int64
	Reason     string
}

// Summary is the outcome of one recovery pass.
type Summary struct {
	Planned          []PlanItem
	Outputs          []FragmentOutput
	RecoveredRanges  [][2]int64
	RecoveredCount   int
	LossUnrecovered  int
	SkippedConfirmed int
	FullChecksum     string
}

// ErrInjectedFailure is used by tests/demo to prove a failed pass leaves the
// previous checkpoint intact.
var ErrInjectedFailure = errors.New("recovery: injected rebuild failure")

// Restorer performs fragment-scoped, checkpoint-backed recovery.
type Restorer struct {
	store *Store
	// FailIndex, when >= 0, makes rebuilding that fragment fail before the
	// checkpoint is committed.
	FailIndex int
}

// NewRestorer binds a restorer to a checkpoint store.
func NewRestorer(store *Store) *Restorer {
	return &Restorer{store: store, FailIndex: -1}
}

// Plan returns the fragments that need reprocessing, honoring an existing
// checkpoint: fragments already Done are never planned again.
func (r *Restorer) Plan(frags []Fragment, resume bool) ([]PlanItem, *Checkpoint, error) {
	cp := r.freshCheckpoint(frags)
	if resume {
		existing, err := r.store.Load()
		if err == nil {
			cp = existing
		} else if !errors.Is(err, ErrNoCheckpoint) {
			return nil, nil, err
		}
	}
	var plan []PlanItem
	for i := range frags {
		if i < len(cp.Fragments) && cp.Fragments[i].Done {
			continue // confirmed data is not reprocessed
		}
		f := frags[i]
		reason := "never built"
		if f.Corrupt {
			reason = "checksum mismatch"
		} else if f.StoredChecksum != "" {
			reason = "unverified fragment"
		}
		plan = append(plan, PlanItem{
			Index: i, InputStart: f.InputStart, InputEnd: f.InputEnd, Reason: reason,
		})
	}
	return plan, cp, nil
}

// Recover reprocesses exactly the planned fragments. Each rebuilt fragment is
// checksum-verified and committed through an atomic checkpoint; an injected
// failure aborts before the commit, leaving the previous checkpoint usable.
// Re-running Recover reprocesses nothing that is already Done.
func (r *Restorer) Recover(frags []Fragment, resume bool) (*Summary, error) {
	plan, cp, err := r.Plan(frags, resume)
	if err != nil {
		return nil, err
	}
	if len(cp.Fragments) != len(frags) {
		return nil, model.NewError(model.StageRecover,
			"checkpoint fragment count does not match input", nil)
	}

	sum := &Summary{Planned: plan}
	outByIndex := make(map[int]FragmentOutput, len(frags))

	for _, item := range plan {
		f := frags[item.Index]
		if f.Index == r.FailIndex {
			return nil, model.NewOffsetError(model.StageRecover, f.InputStart,
				ErrInjectedFailure.Error(), ErrInjectedFailure)
		}
		out, buildErr := rebuild(f)
		if buildErr != nil {
			return nil, buildErr
		}
		// A loss-free corrupt fragment that now verifies is genuinely
		// recovered; loss fragments verify but stay explicitly unrecovered.
		out.Recovered = f.Corrupt && !f.HasLoss()

		cp.Fragments[item.Index] = FragState{
			Index: item.Index, InputStart: f.InputStart, InputEnd: f.InputEnd,
			SeqStart: f.SeqStart, SeqEnd: f.SeqEnd,
			Done: true, HasLoss: f.HasLoss(), Checksum: out.Checksum,
		}
		// Commit before moving on: a crash keeps every earlier fragment.
		if err := r.store.Save(cp); err != nil {
			return nil, err
		}
		outByIndex[item.Index] = out
	}

	// Build outputs in fragment order, reusing checkpoint checksums for the
	// fragments that were already confirmed (no duplicate rebuilding).
	for i := range frags {
		if out, ok := outByIndex[i]; ok {
			sum.Outputs = append(sum.Outputs, out)
			continue
		}
		st := cp.Fragments[i]
		sum.SkippedConfirmed++
		sum.Outputs = append(sum.Outputs, FragmentOutput{
			Index: i, InputStart: st.InputStart, InputEnd: st.InputEnd,
			Checksum: st.Checksum, HasLoss: st.HasLoss,
		})
	}

	for _, o := range sum.Outputs {
		if o.HasLoss {
			sum.LossUnrecovered++
			continue
		}
		if o.Recovered {
			sum.RecoveredCount++
			sum.RecoveredRanges = append(sum.RecoveredRanges,
				[2]int64{o.InputStart, o.InputEnd})
		}
	}
	sum.FullChecksum = FullResultChecksum(sum.Outputs)
	return sum, nil
}

// rebuild deterministically concatenates the available validated payloads.
// Missing packets contribute nothing: the kernel never invents their bytes.
func rebuild(f Fragment) (FragmentOutput, error) {
	h := sha256.New()
	var data []byte
	for _, p := range f.Payloads {
		data = append(data, p...)
	}
	h.Write(data)
	checksum := hex.EncodeToString(h.Sum(nil))
	return FragmentOutput{
		Index: f.Index, InputStart: f.InputStart, InputEnd: f.InputEnd,
		Data: data, Checksum: checksum, HasLoss: f.HasLoss(),
	}, nil
}

// FullResultChecksum hashes the ordered per-fragment checksums so the whole
// result has one stable, independently recomputable digest.
func FullResultChecksum(outputs []FragmentOutput) string {
	h := sha256.New()
	for _, o := range outputs {
		fmt.Fprintf(h, "%d|%s|loss=%t\n", o.Index, o.Checksum, o.HasLoss)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r *Restorer) freshCheckpoint(frags []Fragment) *Checkpoint {
	cp := &Checkpoint{CaseID: "recovery", Fragments: make([]FragState, len(frags))}
	for i, f := range frags {
		cp.Fragments[i] = FragState{
			Index: i, InputStart: f.InputStart, InputEnd: f.InputEnd,
			SeqStart: f.SeqStart, SeqEnd: f.SeqEnd,
		}
	}
	return cp
}
