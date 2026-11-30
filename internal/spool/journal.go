// Package spool durably records reassembled byte ranges on local disk.
//
// Data lands in "object.dat" via positional writes; each successful write is
// followed by an append-only JSONL journal record carrying the range and the
// SHA-256 of its bytes. A separate "checkpoint.json" (written atomically with
// temp-file + rename) snapshots the merged committed intervals, the contiguous
// watermark and the checksum of the reassembled prefix. On reopen the journal
// is replayed and every record is verified against the data file, so a torn
// process or a tampered journal is detected rather than silently trusted.
package spool

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"

	"mediakernel/internal/fault"
	"mediakernel/internal/rtpin"
)

const (
	dirPerm      = 0o755
	filePerm     = 0o644
	dataName     = "object.dat"
	journalName  = "journal.log"
	checkpointNm = "checkpoint.json"
)

// Interval is a committed half-open byte range.
type Interval struct {
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
}

// journalRecord is one append-only journal line.
type journalRecord struct {
	Kind   string `json:"kind"`
	Start  uint64 `json:"start,omitempty"`
	End    uint64 `json:"end,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// CheckpointState is the atomically-published recovery snapshot.
type CheckpointState struct {
	TotalSize uint64     `json:"total_size"`
	Watermark uint64     `json:"watermark"` // contiguous [0, watermark)
	Intervals []Interval `json:"intervals"`
	SHA256    string     `json:"sha256"` // hash of bytes [0, watermark)
}

// Spool manages one reassembly directory.
type Spool struct {
	dir       string
	totalSize uint64
	data      *os.File
	journal   *os.File
	intervals []Interval
	watermark uint64
}

// Open creates or reopens a spool directory. When totalSize is zero on reopen
// it is taken from the existing checkpoint. Replay failures (missing data,
// checksum mismatch, malformed journal) carry stable fault codes.
func Open(dir string, totalSize uint64) (*Spool, error) {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, err
	}
	data, err := os.OpenFile(filepath.Join(dir, dataName), os.O_RDWR|os.O_CREATE, filePerm)
	if err != nil {
		return nil, err
	}
	jPath := filepath.Join(dir, journalName)
	journal, err := os.OpenFile(jPath, os.O_RDWR|os.O_CREATE|os.O_APPEND, filePerm)
	if err != nil {
		data.Close()
		return nil, err
	}
	s := &Spool{dir: dir, totalSize: totalSize, data: data, journal: journal}
	if err := s.replay(); err != nil {
		s.Close()
		return nil, err
	}
	if cp, err := s.readCheckpoint(); err == nil && cp != nil {
		if s.totalSize == 0 {
			s.totalSize = cp.TotalSize
		}
	}
	return s, nil
}

// replay re-reads the journal from the start and verifies every record.
func (s *Spool) replay() error {
	if _, err := s.journal.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dec := json.NewDecoder(s.journal)
	var lineStart int64
	for dec.More() {
		var rec journalRecord
		if err := dec.Decode(&rec); err != nil {
			return fault.New(fault.CodeJournalCorrupt, "journal parse: %v", err).
				AtOffset(lineStart)
		}
		if rec.Kind != "commit" || rec.End <= rec.Start {
			return fault.New(fault.CodeJournalCorrupt, "bad journal record").
				AtOffset(lineStart)
		}
		sum, err := s.hashRange(rec.Start, rec.End)
		if err != nil {
			return err
		}
		if sum != rec.SHA256 {
			return fault.New(fault.CodeChecksumMismatch,
				"journal range [%d,%d) checksum mismatch", rec.Start, rec.End).
				AtOffset(int64(rec.Start))
		}
		s.merge(Interval{Start: rec.Start, End: rec.End})
		lineStart = dec.InputOffset()
	}
	if _, err := s.journal.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	return nil
}

func (s *Spool) hashRange(start, end uint64) (string, error) {
	h := sha256.New()
	if _, err := io.CopyN(h, io.NewSectionReader(s.data, int64(start), int64(end-start)),
		int64(end-start)); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return "", fault.New(fault.CodeTruncatedContainer,
				"data file missing range [%d,%d)", start, end).AtOffset(int64(start))
		}
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// merge inserts an interval, coalescing overlaps and adjacency.
func (s *Spool) merge(in Interval) {
	s.intervals = append(s.intervals, in)
	sort.Slice(s.intervals, func(i, j int) bool {
		return s.intervals[i].Start < s.intervals[j].Start
	})
	merged := s.intervals[:0]
	for _, iv := range s.intervals {
		if n := len(merged); n > 0 && iv.Start <= merged[n-1].End {
			if iv.End > merged[n-1].End {
				merged[n-1].End = iv.End
			}
			continue
		}
		merged = append(merged, iv)
	}
	s.intervals = merged
	// Watermark is the end of the interval covering offset zero.
	s.watermark = 0
	if len(merged) > 0 && merged[0].Start == 0 {
		s.watermark = merged[0].End
	}
}

// Write persists one reassembled segment. Already-covered offsets are skipped
// so retried pushes never append duplicate output.
func (s *Spool) Write(seg *rtpin.Segment) error {
	start := seg.Offset
	end := start + uint64(len(seg.Data()))
	if s.totalSize > 0 && end > s.totalSize {
		return fault.New(fault.CodeLimitExceeded,
			"write [%d,%d) exceeds total size %d", start, end, s.totalSize).
			AtOffset(int64(start))
	}
	if s.covers(start, end) {
		return nil // idempotent replay of an already-committed range
	}
	if _, err := s.data.WriteAt(seg.Data(), int64(start)); err != nil {
		return fault.AtOffset(err, int64(start))
	}
	if err := s.data.Sync(); err != nil {
		return err
	}
	sum := sha256.Sum256(seg.Data())
	rec := journalRecord{Kind: "commit", Start: start, End: end,
		SHA256: hex.EncodeToString(sum[:])}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := s.journal.Write(append(line, '\n')); err != nil {
		return err
	}
	if err := s.journal.Sync(); err != nil {
		return err
	}
	s.merge(Interval{Start: start, End: end})
	return nil
}

func (s *Spool) covers(start, end uint64) bool {
	for _, iv := range s.intervals {
		if iv.Start <= start && end <= iv.End {
			return true
		}
	}
	return false
}

// Checkpoint atomically publishes the current recovery snapshot.
func (s *Spool) Checkpoint() (*CheckpointState, error) {
	sum, err := s.hashRange(0, s.watermark)
	if err != nil && s.watermark > 0 {
		return nil, err
	}
	cp := &CheckpointState{
		TotalSize: s.totalSize,
		Watermark: s.watermark,
		Intervals: append([]Interval(nil), s.intervals...),
		SHA256:    sum,
	}
	tmp := filepath.Join(s.dir, checkpointNm+".tmp")
	buf, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(tmp, buf, filePerm); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, checkpointNm)); err != nil {
		return nil, err
	}
	return cp, nil
}

func (s *Spool) readCheckpoint() (*CheckpointState, error) {
	buf, err := os.ReadFile(filepath.Join(s.dir, checkpointNm))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var cp CheckpointState
	if err := json.Unmarshal(buf, &cp); err != nil {
		return nil, fault.New(fault.CodeJournalCorrupt, "checkpoint parse: %v", err)
	}
	return &cp, nil
}

// Intervals returns the merged committed intervals.
func (s *Spool) Intervals() []Interval { return append([]Interval(nil), s.intervals...) }

// Watermark returns the contiguous committed prefix length.
func (s *Spool) Watermark() uint64 { return s.watermark }

// TotalSize returns the expected object length.
func (s *Spool) TotalSize() uint64 { return s.totalSize }

// Reader returns a reader over the full object.
func (s *Spool) Reader() *io.SectionReader {
	size := s.totalSize
	if size == 0 {
		size = s.watermark
	}
	return io.NewSectionReader(s.data, 0, int64(size))
}

// Bytes returns the contiguous reassembled prefix.
func (s *Spool) Bytes() ([]byte, error) {
	buf := make([]byte, s.watermark)
	if _, err := io.ReadFull(s.data, buf); err != nil {
		return nil, fault.New(fault.CodeTruncatedContainer, "read prefix: %v", err)
	}
	return buf, nil
}

// Close releases the backing files.
func (s *Spool) Close() error {
	if s == nil {
		return nil
	}
	var errs []error
	if s.journal != nil {
		errs = append(errs, s.journal.Close())
	}
	if s.data != nil {
		errs = append(errs, s.data.Close())
	}
	return errors.Join(errs...)
}
