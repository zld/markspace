package txn

import (
	"fmt"
	"os"

	"medialint/internal/model"
)

// Begin opens a transaction against store s, pinning the input digest and the
// current work digest in the journal header. It refuses to start if a
// committed transaction is already present or a previous journal remains.
func Begin(s *Store, input []byte, timebase int64, plan []RangePlan) (*Journal, []*model.Error, error) {
	// Consistency: input and work must exist and match before we start.
	work, err := s.WorkBytes()
	if err != nil {
		return nil, nil, err
	}
	if _, err := os.Stat(s.InputPath()); err != nil {
		return nil, nil, err
	}
	inputDigest := SHA256(input)
	var findings []*model.Error

	// A previous journal that reached "committed" means the work is final;
	// a new transaction over the same input is a duplicate and must not run.
	if existing, err := LoadJournal(s.JournalPath()); err == nil {
		if committed, digest := journalCommitted(existing); committed {
			if digest == SHA256(work) {
				findings = append(findings, model.NewError(model.CodeTxnCommitRefused, "txn", "journal").
					WithDetail("input was already committed by journal %s", existing.Head()))
				return nil, findings, ErrAlreadyCommitted
			}
			findings = append(findings, model.NewError(model.CodeTxnJournalMismatch, "txn", "journal").
				WithDetail("committed digest %s does not match work %s", digest, SHA256(work)))
			return nil, findings, ErrJournalMismatch
		}
		// An uncommitted journal from a prior run: caller must Recover first.
		findings = append(findings, model.NewError(model.CodeTxnJournalMismatch, "txn", "journal").
			WithDetail("pending journal from a previous run; recover before beginning"))
		return nil, findings, ErrPendingJournal
	}

	// Refuse if a commit marker exists without a matching journal digest.
	if digest, ok, _ := s.ReadMarker(); ok && digest != SHA256(work) {
		findings = append(findings, model.NewError(model.CodeTxnJournalMismatch, "txn", "work").
			WithDetail("commit marker %s disagrees with work %s", digest, SHA256(work)))
		return nil, findings, ErrJournalMismatch
	}

	j, err := CreateJournal(s.JournalPath(), inputDigest, int64(len(input)), timebase, SHA256(work))
	if err != nil {
		return nil, nil, err
	}
	for _, rp := range plan {
		if !rp.Bytes.Valid() || rp.Bytes.End > int64(len(input)) {
			j.Close()
			findings = append(findings, model.NewError(model.CodeIndexOutOfRange, "txn", "plan").
				WithBytes(rp.Bytes).WithFailByte(rp.Bytes.Start).
				WithDetail("planned range is outside the input"))
			return nil, findings, ErrPlanInvalid
		}
		srcSha, err := SHA256Range(input, rp.Bytes)
		if err != nil {
			j.Close()
			return nil, nil, err
		}
		if rp.SourceSHA != "" && rp.SourceSHA != srcSha {
			j.Close()
			findings = append(findings, model.NewError(model.CodeTxnInputChanged, "txn", "plan").
				WithBytes(rp.Bytes).WithFailByte(rp.Bytes.Start).
				WithDetail("input at %s hashes to %s, plan expected %s", rp.Bytes, srcSha, rp.SourceSHA))
			return nil, findings, ErrInputChanged
		}
		if err := j.append(KindRange, map[string]string{
			"ord":     fmt.Sprint(rp.Ordinal),
			"start":   fmt.Sprint(rp.Bytes.Start),
			"end":     fmt.Sprint(rp.Bytes.End),
			"source":  srcSha,
			"rebuilt": rp.RebuiltSHA,
			"len":     fmt.Sprint(len(rp.Rebuild)),
		}); err != nil {
			j.Close()
			return nil, nil, err
		}
	}
	return j, nil, nil
}

// Stage writes one repaired range to the work file and journals the staged
// digest. The journal always reaches disk before the work file is touched.
func Stage(j *Journal, s *Store, rp RangePlan, rebuilt []byte) error {
	if int64(len(rebuilt)) != rp.Bytes.Len() {
		return fmt.Errorf("txn: staged %d bytes for %s, want %d", len(rebuilt), rp.Bytes, rp.Bytes.Len())
	}
	digest := SHA256(rebuilt)
	if rp.RebuiltSHA != "" && rp.RebuiltSHA != digest {
		return fmt.Errorf("txn: staged bytes hash to %s, plan expected %s", digest, rp.RebuiltSHA)
	}
	if err := j.append(KindStageBegin, map[string]string{
		"ord":   fmt.Sprint(rp.Ordinal),
		"start": fmt.Sprint(rp.Bytes.Start),
		"end":   fmt.Sprint(rp.Bytes.End),
	}); err != nil {
		return err
	}
	if err := s.WriteWorkRange(rp.Bytes, rebuilt); err != nil {
		return err
	}
	return j.append(KindStaged, map[string]string{
		"ord":    fmt.Sprint(rp.Ordinal),
		"start":  fmt.Sprint(rp.Bytes.Start),
		"end":    fmt.Sprint(rp.Bytes.End),
		"digest": digest,
	})
}

// CommitBegin verifies every staged range against its journaled digest and
// writes the commit-begin record. After it returns, the transaction is
// committed in intent: recovery will finish it even across a crash.
func CommitBegin(j *Journal, s *Store) (string, error) {
	work, err := s.WorkBytes()
	if err != nil {
		return "", err
	}
	// Verify every staged range matches its journaled digest.
	for _, rec := range j.records {
		if rec.Kind != KindStaged {
			continue
		}
		start, end := atoi64(rec.Fields["start"]), atoi64(rec.Fields["end"])
		want := rec.Fields["digest"]
		got, err := SHA256Range(work, model.ByteRange{Start: start, End: end})
		if err != nil {
			return "", err
		}
		if got != want {
			return "", fmt.Errorf("txn: work range [%d,%d) hashes to %s, journal says %s", start, end, got, want)
		}
	}
	digest := SHA256(work)
	if err := j.append(KindCommitBegin, map[string]string{"work": digest}); err != nil {
		return "", err
	}
	return digest, nil
}

// Commit atomically publishes the work file: it verifies each staged range is
// on disk with the journaled digest, writes the commit marker, and journals
// the commit. A crash before the marker leaves the work file unreachable by
// readers; a crash after the marker is complete because the marker is the
// single source of truth.
func Commit(j *Journal, s *Store) (string, error) {
	workDigest, err := CommitBegin(j, s)
	if err != nil {
		return "", err
	}
	if err := s.WriteMarker(workDigest); err != nil {
		return "", err
	}
	if err := j.append(KindCommitted, map[string]string{"work": workDigest}); err != nil {
		return "", err
	}
	return workDigest, nil
}

// Rollback discards the work file and journals the rollback in one step. It
// is safe to call on a journal with no staged writes.
func Rollback(j *Journal, s *Store, reason string) error {
	if err := s.RestoreWorkFromInput(); err != nil {
		return err
	}
	return j.append(KindRollback, map[string]string{
		"work":   SHA256(mustRead(s.InputPath())),
		"reason": reason,
	})
}

func mustRead(path string) []byte {
	b, _ := os.ReadFile(path)
	return b
}

func atoi64(s string) int64 {
	var v int64
	fmt.Sscan(s, &v)
	return v
}
