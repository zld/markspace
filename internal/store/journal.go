// Package store persists stage artifacts and the journal that records them.
//
// Every publish follows the same order: write a temporary file, read it back
// to verify its SHA-256, rename it atomically into the artifact directory, and
// only then commit a journal entry. A process that dies between the rename and
// the commit leaves an artifact with no record; the next run adopts it only
// after re-verifying the hash, so nothing is published twice.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mediasync/internal/fault"
)

// JournalVersion is the on-disk format version.
const JournalVersion = 1

// JournalFileName is the journal's name inside the work directory.
const JournalFileName = "journal.json"

// MaxArtifactBytes bounds a single artifact so a runaway stage cannot fill the
// disk.
const MaxArtifactBytes = 256 << 20

// Sentinel errors let callers classify a failed publish.
var (
	// ErrCorruptJournal marks a journal that cannot be trusted.
	ErrCorruptJournal = errors.New("store: corrupt journal")
	// ErrCrash is returned when the crash injection fires.
	ErrCrash = errors.New("store: injected crash after artifact")
	// ErrPublishConflict means a stage was already recorded with other
	// content, which is never silently overwritten.
	ErrPublishConflict = errors.New("store: publish conflict")
	// ErrArtifactMismatch means on-disk bytes disagree with the journal.
	ErrArtifactMismatch = errors.New("store: artifact mismatch")
)

// Action describes what Publish did.
type Action string

const (
	// ActionPublished wrote a new artifact and recorded it.
	ActionPublished Action = "published"
	// ActionReused found the artifact already recorded with a matching hash.
	ActionReused Action = "reused"
	// ActionAdopted found an unrecorded but valid artifact and backfilled the
	// journal entry.
	ActionAdopted Action = "adopted"
)

// Entry is one committed stage artifact.
type Entry struct {
	Task     string `json:"task"`
	Stage    string `json:"stage"`
	Seq      int    `json:"seq"`
	Artifact string `json:"artifact"` // relative to the work directory
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Check    string `json:"check"`
}

// check sum binds an entry's fields so a hand-edited or torn journal is
// detected on load.
func (e Entry) computeCheck() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%d|%s|%s|%d", e.Task, e.Stage, e.Seq, e.Artifact, e.SHA256, e.Size)
	return hex.EncodeToString(h.Sum(nil))
}

// Stats counts publish outcomes for the run report.
type Stats struct {
	Published  int `json:"published"`
	Reused     int `json:"reused"`
	Adopted    int `json:"adopted"`
	Duplicates int `json:"duplicate_publishes"`
	Unrecorded int `json:"unrecorded_artifacts"`
}

// Store owns one work directory.
type Store struct {
	dir  string
	task string
	// crashAtPublish makes the Nth publish of the run stop after the artifact
	// rename and before the journal commit, for recovery testing. Zero
	// disables it.
	crashAtPublish int
	publishCount   int
	crashed        bool
	entries        []Entry
	stats          Stats
}

// Open prepares dir for task. The directory and its artifacts/tmp
// subdirectories are created if missing.
func Open(dir, task string) (*Store, error) {
	if err := validateDir(dir); err != nil {
		return nil, err
	}
	if strings.TrimSpace(task) == "" {
		return nil, errors.New("store: task key must not be empty")
	}
	for _, sub := range []string{"", "artifacts", "tmp"} {
		p := filepath.Join(dir, sub)
		if err := os.MkdirAll(p, 0o755); err != nil {
			return nil, fmt.Errorf("store: create %s: %w", p, err)
		}
	}
	return &Store{dir: dir, task: task}, nil
}

func validateDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("store: work directory must not be empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if abs == string(filepath.Separator) {
		return errors.New("store: refusing to use the filesystem root as work directory")
	}
	return nil
}

// Dir returns the work directory.
func (s *Store) Dir() string { return s.dir }

// Task returns the current task key.
func (s *Store) Task() string { return s.task }

// SetCrashAtPublish arms the crash injection so the nth (1-based) publish of
// this run stops between the artifact rename and the journal commit.
func (s *Store) SetCrashAtPublish(n int) { s.crashAtPublish = n }

// Stats returns counters accumulated so far.
func (s *Store) Stats() Stats { return s.stats }

// Load reads and verifies the journal. A malformed file, an unreadable entry
// or a failed entry check is returned as an error wrapping ErrCorruptJournal.
func (s *Store) Load() error {
	path := filepath.Join(s.dir, JournalFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.entries = nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: read: %v", ErrCorruptJournal, err)
	}
	var jf struct {
		Version int     `json:"version"`
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(data, &jf); err != nil {
		return fmt.Errorf("%w: %v", ErrCorruptJournal, err)
	}
	if jf.Version != JournalVersion {
		return fmt.Errorf("%w: unsupported version %d", ErrCorruptJournal, jf.Version)
	}
	seen := map[string]bool{}
	for _, e := range jf.Entries {
		if e.Check != e.computeCheck() {
			return fmt.Errorf("%w: entry %q/%q failed its integrity check", ErrCorruptJournal, e.Task, e.Stage)
		}
		k := key(e.Task, e.Stage)
		if seen[k] {
			return fmt.Errorf("%w: duplicate entry %q/%q", ErrCorruptJournal, e.Task, e.Stage)
		}
		seen[k] = true
	}
	s.entries = jf.Entries
	return nil
}

func key(task, stage string) string { return task + "\x00" + stage }

// ValidateArtifacts checks every artifact belonging to the current task. A
// missing file or hash mismatch is returned as a stage-stopping fault naming
// the stage, rather than silently re-publishing.
func (s *Store) ValidateArtifacts() fault.Report {
	rep := fault.Report{Stage: "store"}
	for _, e := range s.currentTaskEntries() {
		p := filepath.Join(s.dir, filepath.FromSlash(e.Artifact))
		got, size, err := hashFile(p)
		if err != nil {
			rep.Add(fault.Fault{Kind: fault.KindArtifactMismatch, Detail: fmt.Sprintf("stage %q: %v", e.Stage, err)})
			continue
		}
		if got != e.SHA256 || size != e.Size {
			rep.Add(fault.Fault{Kind: fault.KindArtifactMismatch,
				Detail: fmt.Sprintf("stage %q: journal records %s (%d bytes), file is %s (%d bytes)",
					e.Stage, e.SHA256[:12], e.Size, got[:12], size)})
		}
	}
	return rep
}

// Publish stores content as the artifact for stage.
func (s *Store) Publish(stage string, content []byte) (Entry, Action, error) {
	if stage == "" || strings.ContainsAny(stage, "/\\") {
		return Entry{}, "", fmt.Errorf("store: invalid stage key %q", stage)
	}
	if len(content) > MaxArtifactBytes {
		return Entry{}, "", fmt.Errorf("store: artifact for %q exceeds %d bytes", stage, MaxArtifactBytes)
	}
	sum := sha256.Sum256(content)
	sha := hex.EncodeToString(sum[:])
	rel := "artifacts/" + stage + ".bin"
	abs := filepath.Join(s.dir, filepath.FromSlash(rel))

	if e, ok := s.lookup(stage); ok {
		if e.SHA256 != sha {
			// A different artifact for an already-committed stage is an
			// attempted duplicate publish: never overwrite, count it, stop.
			s.stats.Duplicates++
			return Entry{}, "", fmt.Errorf("%w: stage %q already recorded with hash %s, new content hashes %s",
				ErrPublishConflict, stage, short(e.SHA256), short(sha))
		}
		if got, size, err := hashFile(abs); err == nil && got == sha && size == int64(len(content)) {
			s.stats.Reused++
			return e, ActionReused, nil
		}
		// The journal claims this artifact exists but the file does not match.
		// This is not a duplicate publish; it is a state inconsistency.
		return Entry{}, "", fmt.Errorf("%w: stage %q artifact does not match the journal",
			ErrArtifactMismatch, stage)
	}

	// No journal entry: a valid file at the deterministic path is an orphan
	// from an interrupted run and may be adopted after verification.
	if got, size, err := hashFile(abs); err == nil && got == sha && size == int64(len(content)) {
		e := s.newEntry(stage, rel, sha, int64(len(content)))
		if err := s.commit(e); err != nil {
			return Entry{}, "", err
		}
		s.stats.Adopted++
		return e, ActionAdopted, nil
	}

	if err := s.writeTemp(stage, content, sha); err != nil {
		return Entry{}, "", err
	}
	if err := os.Rename(filepath.Join(s.dir, "tmp", stage+".tmp"), abs); err != nil {
		return Entry{}, "", fmt.Errorf("store: commit artifact %q: %w", stage, err)
	}
	if err := syncDir(filepath.Dir(abs)); err != nil {
		return Entry{}, "", err
	}
	s.publishCount++
	if s.crashAtPublish > 0 && s.publishCount == s.crashAtPublish && !s.crashed {
		s.crashed = true
		s.stats.Unrecorded++
		return Entry{}, "", fmt.Errorf("%w: artifact for %q written but journal not committed", ErrCrash, stage)
	}
	e := s.newEntry(stage, rel, sha, int64(len(content)))
	if err := s.commit(e); err != nil {
		return Entry{}, "", err
	}
	s.stats.Published++
	return e, ActionPublished, nil
}

// writeTemp writes the artifact to tmp and verifies it by reading it back
// before it may be renamed into place.
func (s *Store) writeTemp(stage string, content []byte, want string) error {
	tmp := filepath.Join(s.dir, "tmp", stage+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("store: create temp artifact: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("store: write temp artifact: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("store: sync temp artifact: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("store: close temp artifact: %w", err)
	}
	got, size, err := hashFile(tmp)
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("store: verify temp artifact: %w", err)
	}
	if got != want || size != int64(len(content)) {
		os.Remove(tmp)
		return fmt.Errorf("%w: temp artifact hash %s != %s", ErrArtifactMismatch, short(got), short(want))
	}
	return nil
}

func (s *Store) newEntry(stage, rel, sha string, size int64) Entry {
	e := Entry{Task: s.task, Stage: stage, Seq: len(s.entries) + 1, Artifact: rel, SHA256: sha, Size: size}
	e.Check = e.computeCheck()
	return e
}

func (s *Store) commit(e Entry) error {
	entries := append(append([]Entry(nil), s.entries...), e)
	if err := s.writeJournal(entries); err != nil {
		return err
	}
	s.entries = entries
	return nil
}

func (s *Store) writeJournal(entries []Entry) error {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Task != entries[j].Task {
			return entries[i].Task < entries[j].Task
		}
		return entries[i].Seq < entries[j].Seq
	})
	payload, err := json.MarshalIndent(struct {
		Version int     `json:"version"`
		Entries []Entry `json:"entries"`
	}{JournalVersion, entries}, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	tmp := filepath.Join(s.dir, "tmp", JournalFileName+".tmp")
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		return fmt.Errorf("store: write journal: %w", err)
	}
	if f, err := os.Open(tmp); err == nil {
		_ = f.Sync()
		f.Close()
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, JournalFileName)); err != nil {
		return fmt.Errorf("store: commit journal: %w", err)
	}
	return syncDir(s.dir)
}

func (s *Store) lookup(stage string) (Entry, bool) {
	for _, e := range s.entries {
		if e.Task == s.task && e.Stage == stage {
			return e, true
		}
	}
	return Entry{}, false
}

// Recorded returns the stages already committed for the current task, in
// publish order.
func (s *Store) Recorded() []Entry {
	es := s.currentTaskEntries()
	sort.SliceStable(es, func(i, j int) bool { return es[i].Seq < es[j].Seq })
	return es
}

func (s *Store) currentTaskEntries() []Entry {
	var out []Entry
	for _, e := range s.entries {
		if e.Task == s.task {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// Manifest renders the artifact manifest for the current task, deduplicated by
// stage key. Two runs over identical content produce identical bytes.
func (s *Store) Manifest() []byte {
	return s.ManifestExcluding("")
}

// ManifestExcluding renders the manifest without the named stage. Callers
// publishing a manifest artifact must exclude their own stage; otherwise the
// manifest's hash depends on an entry that describes itself and can never
// match on a rerun.
func (s *Store) ManifestExcluding(stage string) []byte {
	var b strings.Builder
	es := s.currentTaskEntries()
	kept := es[:0]
	for _, e := range es {
		if e.Stage != stage {
			kept = append(kept, e)
		}
	}
	fmt.Fprintf(&b, "task %s artifacts %d\n", s.task, len(kept))
	for _, e := range kept {
		fmt.Fprintf(&b, "%s %s %d %s\n", e.Stage, e.SHA256, e.Size, e.Artifact)
	}
	return []byte(b.String())
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxArtifactBytes+1))
	if err != nil {
		return "", 0, err
	}
	if n > MaxArtifactBytes {
		return "", 0, fmt.Errorf("artifact exceeds %d bytes", MaxArtifactBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return nil // directory fsync is best effort on some filesystems
	}
	defer f.Close()
	_ = f.Sync()
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ArtifactState describes one stage's artifact on disk relative to the journal.
type ArtifactState struct {
	Exists  bool
	Matches bool
	SHA256  string
	Size    int64
}

// ArtifactStates inspects the deterministic artifact path for every stage that
// is either recorded for this task or has a file on disk. It is read-only.
func (s *Store) ArtifactStates() map[string]ArtifactState {
	out := map[string]ArtifactState{}
	for _, e := range s.currentTaskEntries() {
		p := filepath.Join(s.dir, filepath.FromSlash(e.Artifact))
		st := ArtifactState{}
		if sha, size, err := hashFile(p); err == nil {
			st = ArtifactState{Exists: true, Matches: sha == e.SHA256 && size == e.Size, SHA256: sha, Size: size}
		}
		out[e.Stage] = st
	}
	// Unrecorded artifacts still count: Publish adopts only files matching the
	// freshly produced content, so Replay reports them as orphans.
	entries, err := os.ReadDir(filepath.Join(s.dir, "artifacts"))
	if err != nil {
		return out
	}
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".bin") {
			continue
		}
		stage := strings.TrimSuffix(de.Name(), ".bin")
		if _, done := out[stage]; done {
			continue
		}
		st := ArtifactState{}
		if sha, size, err := hashFile(filepath.Join(s.dir, "artifacts", de.Name())); err == nil {
			st = ArtifactState{Exists: true, SHA256: sha, Size: size}
		}
		out[stage] = st
	}
	return out
}
