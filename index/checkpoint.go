package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// ErrInputChanged reports that an input no longer matches the fingerprint the
// checkpoint was built from. The commit is refused rather than mixing bytes
// from two different masters.
var ErrInputChanged = errors.New("index: input fingerprint changed during job")

// CheckpointState is the durable commit log for a chunked offline job. It is
// intentionally small: per-chunk payloads live in their own files so that a
// crash during one chunk write cannot corrupt previously committed chunks.
type CheckpointState struct {
	Version int           `json:"version"`
	JobKey  string        `json:"job_key"`
	Inputs  []Fingerprint `json:"inputs"`
	Chunks  []ChunkRef    `json:"chunks"`
	Done    bool          `json:"done"`
	Final   Digest        `json:"final_manifest,omitempty"`
}

// ChunkRef identifies one committed chunk and its payload digest.
type ChunkRef struct {
	Index   int    `json:"index"`
	Records int    `json:"records"`
	Digest  Digest `json:"digest"`
}

// Chunk is a committed chunk with its payload loaded back.
type Chunk struct {
	ChunkRef
	Payload []byte `json:"-"`
}

// Checkpoint owns one job directory.
type Checkpoint struct {
	dir   string
	state CheckpointState
}

const checkpointVersion = 1

func chunkPath(dir string, idx int) string {
	return filepath.Join(dir, fmt.Sprintf("chunk-%06d.json", idx))
}

func statePath(dir string) string { return filepath.Join(dir, "checkpoint.json") }

// OpenCheckpoint opens dir, creating it if needed. Any existing state is loaded
// but not yet validated against inputs; call Start for that.
func OpenCheckpoint(dir string) (*Checkpoint, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("checkpoint: create %s: %w", dir, err)
	}
	c := &Checkpoint{dir: dir, state: CheckpointState{Version: checkpointVersion}}
	data, err := os.ReadFile(statePath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &c.state); err != nil {
		return nil, fmt.Errorf("checkpoint: corrupt %s: %w", statePath(dir), err)
	}
	if c.state.Version != checkpointVersion {
		// Unknown versions are treated as absent, never partially trusted.
		c.state = CheckpointState{Version: checkpointVersion}
	}
	return c, nil
}

// Dir returns the checkpoint directory.
func (c *Checkpoint) Dir() string { return c.dir }

// Start binds the checkpoint to a job key and input fingerprints. It returns
// the number of committed chunks that remain valid, plus the paths whose
// fingerprint changed. On any change the checkpoint is reset: mixing a partial
// manifest with replacement inputs would publish bytes that never coexisted.
func (c *Checkpoint) Start(jobKey string, inputs []Fingerprint) (resumeFrom int, changed []string, err error) {
	valid := c.state.Version == checkpointVersion && c.state.JobKey == jobKey
	if valid {
		valid = sameInputs(c.state.Inputs, inputs)
	}
	if !valid {
		for _, old := range c.state.Inputs {
			if !containsInput(inputs, old.Path) {
				changed = append(changed, old.Path)
				continue
			}
			if cur, ok := findInput(inputs, old.Path); ok && !cur.SameContent(old) {
				changed = append(changed, old.Path)
			}
		}
		for _, in := range inputs {
			if !containsInput(c.state.Inputs, in.Path) {
				changed = append(changed, in.Path)
			}
		}
		sort.Strings(changed)
		if err := c.reset(jobKey, inputs); err != nil {
			return 0, changed, err
		}
		return 0, changed, nil
	}
	return len(c.state.Chunks), nil, nil
}

func sameInputs(a, b []Fingerprint) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		y, ok := findInput(b, x.Path)
		if !ok || !x.SameContent(y) {
			return false
		}
	}
	return true
}

func findInput(in []Fingerprint, path string) (Fingerprint, bool) {
	for _, f := range in {
		if f.Path == path {
			return f, true
		}
	}
	return Fingerprint{}, false
}

func containsInput(in []Fingerprint, path string) bool {
	_, ok := findInput(in, path)
	return ok
}

func (c *Checkpoint) reset(jobKey string, inputs []Fingerprint) error {
	// Remove orphaned chunk files from the previous job so that a later
	// resume cannot pick up a chunk index that was never committed.
	old, _ := filepath.Glob(filepath.Join(c.dir, "chunk-*.json"))
	for _, p := range old {
		os.Remove(p)
	}
	c.state = CheckpointState{Version: checkpointVersion, JobKey: jobKey, Inputs: inputs}
	return c.save()
}

func (c *Checkpoint) save() error {
	data, err := json.MarshalIndent(c.state, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(statePath(c.dir), append(data, '\n'))
}

// VerifyInputs re-reads fingerprint state through verify and compares it with
// the checkpoint's bound inputs. It returns ErrInputChanged naming the first
// differing path.
func (c *Checkpoint) VerifyInputs(verify func() ([]Fingerprint, error)) error {
	cur, err := verify()
	if err != nil {
		return err
	}
	for _, bound := range c.state.Inputs {
		now, ok := findInput(cur, bound.Path)
		if !ok {
			return fmt.Errorf("%w: %s disappeared", ErrInputChanged, bound.Path)
		}
		if !bound.SameContent(now) {
			return fmt.Errorf("%w: %s", ErrInputChanged, bound.Path)
		}
	}
	return nil
}

// CommitChunk verifies the inputs, writes the chunk payload and appends its
// reference to the commit log. Chunks must be committed in ascending order so
// that resumeFrom=len(Chunks) is always a valid prefix.
func (c *Checkpoint) CommitChunk(idx int, payload []byte, records int, verify func() ([]Fingerprint, error)) error {
	if idx != len(c.state.Chunks) {
		return fmt.Errorf("checkpoint: chunk %d out of order, expected %d", idx, len(c.state.Chunks))
	}
	if err := c.VerifyInputs(verify); err != nil {
		return err
	}
	dg := hashOf(payload)
	if err := atomicWrite(chunkPath(c.dir, idx), payload); err != nil {
		return fmt.Errorf("checkpoint: write chunk %d: %w", idx, err)
	}
	c.state.Chunks = append(c.state.Chunks, ChunkRef{Index: idx, Records: records, Digest: dg})
	return c.save()
}

// Finish marks the job complete and records the manifest digest.
func (c *Checkpoint) Finish(manifestDigest Digest) error {
	c.state.Done = true
	c.state.Final = manifestDigest
	return c.save()
}

// State returns a copy of the commit log.
func (c *Checkpoint) State() CheckpointState {
	st := c.state
	st.Chunks = append([]ChunkRef(nil), c.state.Chunks...)
	st.Inputs = append([]Fingerprint(nil), c.state.Inputs...)
	return st
}

// LoadChunks returns all committed chunks in order, verifying each payload
// against its recorded digest. A truncated or tampered chunk is an error, not
// a silent skip.
func (c *Checkpoint) LoadChunks() ([]Chunk, error) {
	out := make([]Chunk, 0, len(c.state.Chunks))
	for _, ref := range c.state.Chunks {
		data, err := os.ReadFile(chunkPath(c.dir, ref.Index))
		if err != nil {
			return nil, fmt.Errorf("checkpoint: read chunk %d: %w", ref.Index, err)
		}
		if got := hashOf(data); got != ref.Digest {
			return nil, fmt.Errorf("checkpoint: chunk %d digest %s does not match commit log %s", ref.Index, got, ref.Digest)
		}
		out = append(out, Chunk{ChunkRef: ref, Payload: data})
	}
	return out, nil
}
