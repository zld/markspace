package txn

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"medialint/internal/model"
)

// Record kinds. The journal is an append-only, hash-chained sequence of these.
const (
	KindHeader      = "header"
	KindRange       = "range"
	KindStageBegin  = "stage-begin"
	KindStaged      = "staged"
	KindCommitBegin = "commit-begin"
	KindCommitted   = "committed"
	KindRollback    = "rollback"
)

// Record is one hash-chained journal entry. Digest covers Prev + the canonical
// body, so truncation, reordering or editing any earlier line is detected.
type Record struct {
	Seq    int
	Kind   string
	Fields map[string]string
	Prev   string
	Digest string
}

// canonicalBody renders the digest-relevant content deterministically.
func (r *Record) canonicalBody() string {
	keys := make([]string, 0, len(r.Fields))
	for k := range r.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%d|%s|", r.Seq, r.Kind)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s;", k, r.Fields[k])
	}
	return b.String()
}

// ComputeDigest returns the chain digest for this record given the previous
// record's digest.
func (r *Record) ComputeDigest(prev string) string {
	sum := sha256.Sum256([]byte(prev + "\n" + r.canonicalBody()))
	return hex.EncodeToString(sum[:])
}

func (r *Record) encode() string {
	return r.canonicalBody() + "|" + r.Digest + "|" + r.Prev
}

func parseRecord(line string, expectSeq int) (*Record, error) {
	// body is "seq|kind|k=v;..."; digest and prev are fixed trailing fields.
	last := strings.LastIndex(line, "|")
	if last < 0 {
		return nil, fmt.Errorf("line has no digest separator")
	}
	prevSep := strings.LastIndex(line[:last], "|")
	if prevSep < 0 {
		return nil, fmt.Errorf("line has no chain separator")
	}
	// Encoding is body|digest|prev, so the final separator precedes prev.
	prev := line[last+1:]
	digest := line[prevSep+1 : last]
	body := line[:prevSep]

	parts := strings.SplitN(body, "|", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("line body has %d parts, want 3", len(parts))
	}
	seq, err := strconv.Atoi(parts[0])
	if err != nil {
		return nil, fmt.Errorf("bad sequence %q", parts[0])
	}
	if seq != expectSeq {
		return nil, fmt.Errorf("sequence %d, expected %d", seq, expectSeq)
	}
	rec := &Record{Seq: seq, Kind: parts[1], Fields: map[string]string{}, Prev: prev, Digest: digest}
	if parts[2] != "" {
		for _, pair := range strings.Split(parts[2], ";") {
			if pair == "" {
				continue
			}
			kv := strings.SplitN(pair, "=", 2)
			if len(kv) != 2 {
				return nil, fmt.Errorf("bad field %q", pair)
			}
			rec.Fields[kv[0]] = kv[1]
		}
	}
	if got := rec.ComputeDigest(prev); got != digest {
		return nil, fmt.Errorf("digest mismatch: chain says %s, content hashes to %s", digest, got)
	}
	return rec, nil
}

// Journal is an append-only write-ahead log for one repair transaction.
type Journal struct {
	path    string
	file    *os.File
	mu      sync.Mutex
	records []*Record
	last    string
}

// LoadJournal reads and verifies an existing journal. Corruption is reported
// as a structured error whose FailAt is the byte offset of the bad line.
func LoadJournal(path string) (*Journal, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	j := &Journal{path: path}
	var offset int64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	expect := 0
	prev := ""
	for sc.Scan() {
		line := sc.Text()
		rec, err := parseRecord(line, expect)
		if err != nil {
			return nil, model.NewError(model.CodeTxnCorrupt, "txn", "journal").
				WithFailByte(offset).
				WithDetail("journal line %d is invalid: %v", expect, err)
		}
		if rec.Prev != prev {
			return nil, model.NewError(model.CodeTxnCorrupt, "txn", "journal").
				WithFailByte(offset).
				WithDetail("journal line %d breaks the hash chain", expect)
		}
		j.records = append(j.records, rec)
		prev = rec.Digest
		offset += int64(len(line)) + 1
		expect++
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(j.records) == 0 {
		return nil, model.NewError(model.CodeTxnCorrupt, "txn", "journal").
			WithFailByte(0).WithDetail("journal is empty")
	}
	if j.records[0].Kind != KindHeader {
		return nil, model.NewError(model.CodeTxnCorrupt, "txn", "journal").
			WithFailByte(0).WithDetail("first journal record is %q, want header", j.records[0].Kind)
	}
	j.last = prev
	return j, nil
}

// CreateJournal starts a new journal whose header pins the input digest and
// the target's pre-transaction digest.
func CreateJournal(path string, inputDigest string, inputSize int64, timebase int64, targetDigest string) (*Journal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	j := &Journal{path: path, file: f}
	hdr := map[string]string{
		"version": "1",
		"input":   inputDigest,
		"size":    strconv.FormatInt(inputSize, 10),
		"tb":      strconv.FormatInt(timebase, 10),
		"target":  targetDigest,
	}
	if err := j.append(KindHeader, hdr); err != nil {
		f.Close()
		return nil, err
	}
	return j, nil
}

func (j *Journal) append(kind string, fields map[string]string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	rec := &Record{Seq: len(j.records), Kind: kind, Fields: fields, Prev: j.last}
	rec.Digest = rec.ComputeDigest(j.last)
	if _, err := j.file.WriteString(rec.encode() + "\n"); err != nil {
		return err
	}
	if err := j.file.Sync(); err != nil {
		return err
	}
	j.records = append(j.records, rec)
	j.last = rec.Digest
	return nil
}

// OpenAppend reopens a loaded journal for appending. LoadJournal only reads,
// so recovery must call this before recording its outcome.
func (j *Journal) OpenAppend() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file != nil {
		return nil
	}
	f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	j.file = f
	return nil
}

// Close closes the journal file, if open.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	return err
}

// Records returns the verified records.
func (j *Journal) Records() []*Record { return j.records }

// Header returns the first record's fields.
func (j *Journal) Header() map[string]string { return j.records[0].Fields }

// Kinds returns the ordered kinds of all records.
func (j *Journal) Kinds() []string {
	out := make([]string, len(j.records))
	for i, r := range j.records {
		out[i] = r.Kind
	}
	return out
}

// Count counts records of a kind.
func (j *Journal) Count(kind string) int {
	n := 0
	for _, r := range j.records {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// Head returns the last digest, i.e. the journal's identity.
func (j *Journal) Head() string { return j.last }

// RangePlan is one byte interval to rebuild. Rebuild holds the exact bytes to
// write; SourceSHA pins what the input contained before the transaction.
type RangePlan struct {
	Ordinal    int
	Bytes      model.ByteRange
	SourceSHA  string
	RebuiltSHA string
	Rebuild    []byte
}

// Digest is a stable per-range identity used in journal fields.
func (r RangePlan) Digest() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%d:%s:%s",
		r.Ordinal, r.Bytes.Start, r.Bytes.End, r.SourceSHA, r.RebuiltSHA)))
	return hex.EncodeToString(sum[:])
}

// Store is the on-disk target of a repair: an immutable input, a mutable work
// file, a journal and an atomically written commit marker.
type Store struct {
	Dir string
}

// NewStore creates (or opens) a transaction directory.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{Dir: dir}, nil
}

// Paths for the files owned by the store.
func (s *Store) InputPath() string   { return filepath.Join(s.Dir, "input.bin") }
func (s *Store) WorkPath() string    { return filepath.Join(s.Dir, "work.bin") }
func (s *Store) JournalPath() string { return filepath.Join(s.Dir, "journal.log") }
func (s *Store) MarkerPath() string  { return filepath.Join(s.Dir, "commit.marker") }

// WriteInput writes the immutable input and resets the work file to a copy.
func (s *Store) WriteInput(data []byte) error {
	if err := writeFileAtomic(s.InputPath(), data); err != nil {
		return err
	}
	return writeFileAtomic(s.WorkPath(), data)
}

// InputBytes reads the whole input.
func (s *Store) InputBytes() ([]byte, error) { return os.ReadFile(s.InputPath()) }

// WorkBytes reads the whole work file.
func (s *Store) WorkBytes() ([]byte, error) { return os.ReadFile(s.WorkPath()) }

// WriteWorkRange overwrites exactly br with data, leaving other bytes intact.
func (s *Store) WriteWorkRange(br model.ByteRange, data []byte) error {
	if int64(len(data)) != br.Len() {
		return fmt.Errorf("txn: rebuild of %s is %d bytes, want %d", br, len(data), br.Len())
	}
	f, err := os.OpenFile(s.WorkPath(), os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(data, br.Start); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// WriteMarker writes the commit marker atomically (temp + rename).
func (s *Store) WriteMarker(digest string) error {
	return writeFileAtomic(s.MarkerPath(), []byte(digest+"\n"))
}

// ReadMarker returns the committed work digest, and whether a marker exists.
func (s *Store) ReadMarker() (string, bool, error) {
	b, err := os.ReadFile(s.MarkerPath())
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(string(b)), true, nil
}

// RemoveMarker deletes the commit marker, which atomically un-commits.
func (s *Store) RemoveMarker() error {
	err := os.Remove(s.MarkerPath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// RestoreWorkFromInput replaces the work file with the original input.
func (s *Store) RestoreWorkFromInput() error {
	b, err := s.InputBytes()
	if err != nil {
		return err
	}
	return writeFileAtomic(s.WorkPath(), b)
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// SHA256 returns the hex digest of data.
func SHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SHA256Range digests the bytes of br inside data.
func SHA256Range(data []byte, br model.ByteRange) (string, error) {
	if !br.Valid() || br.End > int64(len(data)) {
		return "", fmt.Errorf("txn: range %s outside %d-byte buffer", br, len(data))
	}
	return SHA256(data[br.Start:br.End]), nil
}
