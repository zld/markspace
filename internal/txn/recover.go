package txn

import (
	"errors"
	"fmt"
	"os"

	"medialint/internal/model"
)

// Sentinel errors returned by the transaction layer.
var (
	ErrAlreadyCommitted = errors.New("txn: input already committed")
	ErrPendingJournal   = errors.New("txn: pending journal must be recovered first")
	ErrJournalMismatch  = errors.New("txn: journal and output disagree")
	ErrInputChanged     = errors.New("txn: input digest changed")
	ErrPlanInvalid      = errors.New("txn: repair plan is invalid")
)

// journalCommitted reports whether j reached a committed state and, if so,
// the committed work digest.
func journalCommitted(j *Journal) (bool, string) {
	for _, r := range j.records {
		if r.Kind == KindCommitted {
			return true, r.Fields["work"]
		}
	}
	return false, ""
}

// Recovery is the outcome of recovering an interrupted transaction.
type Recovery struct {
	// Action is "commit", "rollback", "noop" or "refuse".
	Action string
	// CommittedDigest is set when the work is (now) committed.
	CommittedDigest string
	// RebuiltRanges are the ranges the journal recorded as staged.
	RebuiltRanges []model.ByteRange
	Findings      []*model.Error
}

// Recover inspects a journal left on disk and brings the store to a
// consistent state:
//
//   - Already committed: idempotent no-op; re-running never re-commits.
//   - commit-begin present but no marker: complete the commit (the data was
//     fully staged and verified, so finishing is safe and forward-only).
//   - Staged ranges present without commit-begin: roll back to the input.
//   - Input digest differs from the journal header, or an on-disk range
//     disagrees with its journaled digest: refuse and report the position.
func Recover(s *Store) (Recovery, error) {
	var rec Recovery
	add := func(e *model.Error) { rec.Findings = append(rec.Findings, e) }

	j, err := LoadJournal(s.JournalPath())
	if err != nil {
		// No journal at all is a clean no-op.
		if _, statErr := os.Stat(s.JournalPath()); os.IsNotExist(statErr) {
			rec.Action = "noop"
			return rec, nil
		}
		rec.Action = "refuse"
		if e, ok := err.(*model.Error); ok {
			add(e)
		} else {
			add(model.NewError(model.CodeTxnCorrupt, "txn", "journal").WithDetail("%v", err))
		}
		return rec, nil
	}

	if err := j.OpenAppend(); err != nil {
		return rec, err
	}
	defer j.Close()

	hdr := j.Header()
	input, err := s.InputBytes()
	if err != nil {
		return rec, err
	}
	// 1. Input digest must match the journal header.
	if got := SHA256(input); got != hdr["input"] {
		rec.Action = "refuse"
		add(model.NewError(model.CodeTxnInputChanged, "txn", "input").
			WithFailByte(0).
			WithDetail("input hashes to %s, journal pinned %s", got, hdr["input"]))
		return rec, nil
	}

	// Collect staged ranges and their expected digests.
	staged := map[model.ByteRange]string{}
	for _, r := range j.records {
		if r.Kind == KindStaged {
			br := model.ByteRange{Start: atoi64(r.Fields["start"]), End: atoi64(r.Fields["end"])}
			staged[br] = r.Fields["digest"]
			rec.RebuiltRanges = append(rec.RebuiltRanges, br)
		}
	}
	rec.RebuiltRanges = model.MergeByteRanges(rec.RebuiltRanges)

	work, err := s.WorkBytes()
	if err != nil {
		return rec, err
	}

	// A journal that already recorded a rollback is settled: the work file
	// was restored from the input, so re-running has nothing to do.
	if j.Count(KindRollback) > 0 {
		rec.Action = "rollback"
		add(model.NewError(model.CodeTxnNoPending, "txn", "journal").
			WithDetail("journal already rolled back; nothing to do"))
		return rec, nil
	}

	// 2. Already committed: verify and stop. This is the idempotency point.
	if done, digest := journalCommitted(j); done {
		if got := SHA256(work); got != digest {
			rec.Action = "refuse"
			add(model.NewError(model.CodeTxnJournalMismatch, "txn", "work").
				WithDetail("journal committed %s but work hashes to %s", digest, got))
			return rec, nil
		}
		rec.Action = "noop"
		rec.CommittedDigest = digest
		add(model.NewError(model.CodeTxnNoPending, "txn", "journal").
			WithDetail("transaction already committed; nothing to do"))
		return rec, nil
	}

	hasCommitBegin := j.Count(KindCommitBegin) > 0

	// 3. Verify every staged range currently on disk matches its digest.
	mismatch := false
	for _, br := range rec.RebuiltRanges {
		got, err := SHA256Range(work, br)
		if err != nil {
			rec.Action = "refuse"
			add(model.NewError(model.CodeTxnJournalMismatch, "txn", "work").
				WithBytes(br).WithFailByte(br.Start).
				WithDetail("staged range is outside the work file: %v", err))
			return rec, nil
		}
		if got != staged[br] {
			mismatch = true
			add(model.NewError(model.CodeTxnJournalMismatch, "txn", "work").
				WithBytes(br).WithFailByte(br.Start).
				WithDetail("work range hashes to %s, journal recorded %s", got, staged[br]))
		}
	}

	if hasCommitBegin {
		// The data was fully staged before commit-begin. If it is intact,
		// finish the commit exactly once.
		if mismatch {
			rec.Action = "refuse"
			return rec, nil
		}
		digest := SHA256(work)
		if err := s.WriteMarker(digest); err != nil {
			return rec, err
		}
		if err := j.append(KindCommitted, map[string]string{"work": digest}); err != nil {
			return rec, err
		}
		rec.Action = "commit"
		rec.CommittedDigest = digest
		add(model.NewError(model.CodeTxnCommitRecovered, "txn", "journal").
			WithDetail("interrupted commit completed; work digest %s", digest))
		return rec, nil
	}

	if len(staged) == 0 {
		// Journal exists but no data was staged: roll back and record it.
		rec.Action = "rollback"
		if err := s.RestoreWorkFromInput(); err != nil {
			return rec, err
		}
		if err := j.append(KindRollback, map[string]string{"reason": "no staged writes"}); err != nil {
			return rec, err
		}
		add(model.NewError(model.CodeTxnRollback, "txn", "journal").
			WithDetail("empty transaction rolled back"))
		return rec, nil
	}

	if mismatch {
		rec.Action = "refuse"
		return rec, nil
	}

	// 4. Uncommitted but fully staged: roll back to the input.
	rec.Action = "rollback"
	if err := s.RestoreWorkFromInput(); err != nil {
		return rec, err
	}
	if err := j.append(KindRollback, map[string]string{"reason": "interrupted before commit"}); err != nil {
		return rec, err
	}
	add(model.NewError(model.CodeTxnRollback, "txn", "journal").
		WithDetail("rolled back %d staged range(s)", len(staged)))
	return rec, nil
}

// VerifyCommitted checks that a committed store's work file still matches its
// marker and journal. It is the final gate for exit-code selection.
func VerifyCommitted(s *Store) error {
	digest, ok, err := s.ReadMarker()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("txn: no commit marker")
	}
	work, err := s.WorkBytes()
	if err != nil {
		return err
	}
	if got := SHA256(work); got != digest {
		return model.NewError(model.CodeTxnJournalMismatch, "txn", "work").
			WithDetail("commit marker %s disagrees with work %s", digest, got)
	}
	return nil
}
