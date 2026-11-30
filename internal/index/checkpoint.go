// Package index persists the pipeline's derived state in fixed-size blocks
// with a local index. Each block carries a SHA-256 digest; each index entry
// records the digest of the block it points at and a chain digest over all
// earlier entries. On restart the chain is verified from the start: the
// first corrupt block, and every block after it, is recomputed from input.
// Blocks before the corruption are committed and are never counted twice.
package index

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Magic identifies an index file.
const Magic = "TSRIX1"

// Entry describes one committed block.
type Entry struct {
	Block    int    `json:"block"`
	Start    uint64 `json:"start"` // first input ordinal in the block
	End      uint64 `json:"end"`   // one past the last ordinal
	Records  int    `json:"records"`
	Checksum string `json:"sha256"` // digest of the block payload
	// Chain is the digest over this entry and all preceding chain values,
	// so damage to any entry invalidates every later one.
	Chain string `json:"chain"`
}

// Manifest describes a whole index.
type Manifest struct {
	Magic     string  `json:"magic"`
	Version   int     `json:"version"`
	BlockSize int     `json:"block_size"`
	InputHash string  `json:"input_sha256"`
	Entries   []Entry `json:"entries"`
	// Digest is the digest of the manifest body (everything above) so a
	// hand-edited manifest is detected before any block is trusted.
	Digest string `json:"digest"`
}

// Record is one derived observation stored in a block.
type Record struct {
	Ordinal uint64            `json:"o"`
	Kind    string            `json:"k"`
	Value   int64             `json:"v"`
	Text    string            `json:"t,omitempty"`
	Tags    map[string]string `json:"tags,omitempty"`
}

// Block is the on-disk payload of one block.
type Block struct {
	Block   int      `json:"block"`
	Records []Record `json:"records"`
}

// Store manages the directory holding the manifest and block files.
type Store struct {
	dir       string
	blockSize int
	inputHash string
}

// Dir returns the backing directory.
func (s *Store) Dir() string { return s.dir }

// BlockSize returns the configured records per block.
func (s *Store) BlockSize() int { return s.blockSize }

// NewStore prepares a store rooted at dir. BlockSize is the maximum number
// of records per block, which bounds the memory needed to recompute a block.
func NewStore(dir string, blockSize int, inputHash string) (*Store, error) {
	if blockSize <= 0 {
		blockSize = 64
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir, blockSize: blockSize, inputHash: inputHash}, nil
}

func (s *Store) manifestPath() string {
	return filepath.Join(s.dir, "index.json")
}

func (s *Store) blockPath(n int) string {
	return filepath.Join(s.dir, fmt.Sprintf("block-%06d.bin", n))
}

// HashInput returns the digest a store uses to bind itself to one input.
func HashInput(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// chainDigest folds an entry's own checksum into the running chain.
func chainDigest(prev, blockChecksum string, e Entry) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte{0})
	h.Write([]byte(blockChecksum))
	h.Write([]byte{0})
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:], uint64(e.Block))
	binary.BigEndian.PutUint64(buf[8:], e.Start)
	h.Write(buf[:])
	return hex.EncodeToString(h.Sum(nil))
}

func manifestDigest(m Manifest) string {
	body := struct {
		Magic     string  `json:"magic"`
		Version   int     `json:"version"`
		BlockSize int     `json:"block_size"`
		InputHash string  `json:"input_sha256"`
		Entries   []Entry `json:"entries"`
	}{m.Magic, m.Version, m.BlockSize, m.InputHash, m.Entries}
	b, _ := json.Marshal(body)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// WriteBlock serializes records as a block and commits its entry into the
// manifest. The caller supplies the ordinal range the records cover.
func (s *Store) WriteBlock(n int, start, end uint64, records []Record) (Entry, error) {
	b := Block{Block: n, Records: records}
	payload, err := json.Marshal(b)
	if err != nil {
		return Entry{}, err
	}
	sum := sha256.Sum256(payload)
	checksum := hex.EncodeToString(sum[:])
	if err := os.WriteFile(s.blockPath(n), payload, 0o644); err != nil {
		return Entry{}, err
	}
	e := Entry{Block: n, Start: start, End: end, Records: len(records), Checksum: checksum}
	return e, nil
}

// Commit writes the manifest with chain-linked entries in block order. Entry
// chain values are recomputed here so callers cannot forget them.
func (s *Store) Commit(entries []Entry) error {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Block < entries[j].Block })
	prev := ""
	out := make([]Entry, len(entries))
	for i, e := range entries {
		e.Chain = chainDigest(prev, e.Checksum, e)
		prev = e.Chain
		out[i] = e
	}
	m := Manifest{
		Magic: Magic, Version: 1, BlockSize: s.blockSize,
		InputHash: s.inputHash, Entries: out,
	}
	m.Digest = manifestDigest(m)
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.manifestPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.manifestPath())
}

// BlockStatus reports one block's verification result.
type BlockStatus int

const (
	// BlockOK means the block matches its committed entry.
	BlockOK BlockStatus = iota
	// BlockMissing means the block file is absent.
	BlockMissing
	// BlockCorrupt means the payload does not match its checksum.
	BlockCorrupt
	// BlockChainBroken means the manifest chain is inconsistent here.
	BlockChainBroken
)

// String renders the status.
func (b BlockStatus) String() string {
	switch b {
	case BlockOK:
		return "ok"
	case BlockMissing:
		return "missing"
	case BlockCorrupt:
		return "corrupt"
	case BlockChainBroken:
		return "chain-broken"
	}
	return "unknown"
}

// VerifyResult describes what a restart can trust.
type VerifyResult struct {
	// Manifest describes the committed index. It is nil when the manifest
	// itself is unreadable.
	Manifest *Manifest
	// Trusted is the number of leading blocks whose files and chain links
	// verified.
	Trusted int
	// Statuses has one entry per committed block, in block order.
	Statuses []BlockStatus
	// Recompute lists blocks that must be recomputed, in order, including
	// every block after the first failure.
	Recompute []int
	// ManifestMissing is set when no index exists yet, which is a fresh
	// start rather than a failure.
	ManifestMissing bool
	// ManifestCorrupt is set when index.json is unreadable or fails its
	// own digest.
	ManifestCorrupt bool
	// Reason explains a manifest-level failure.
	Reason string
}

// Verify checks the manifest and every block file, stopping trust at the
// first failure but continuing to classify later blocks.
func (s *Store) Verify() VerifyResult {
	res := VerifyResult{}
	raw, err := os.ReadFile(s.manifestPath())
	if err != nil {
		if os.IsNotExist(err) {
			res.ManifestMissing = true
			res.Reason = "no checkpoint index yet"
			return res
		}
		res.ManifestCorrupt = true
		res.Reason = fmt.Sprintf("manifest unreadable: %v", err)
		return res
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		res.ManifestCorrupt = true
		res.Reason = fmt.Sprintf("manifest invalid: %v", err)
		return res
	}
	if m.Magic != Magic || m.Version != 1 {
		res.ManifestCorrupt = true
		res.Reason = fmt.Sprintf("manifest magic/version %q/%d", m.Magic, m.Version)
		return res
	}
	if got := manifestDigest(m); got != m.Digest {
		res.ManifestCorrupt = true
		res.Reason = "manifest digest mismatch"
		return res
	}
	if m.InputHash != s.inputHash {
		res.ManifestCorrupt = true
		res.Reason = "index belongs to a different input"
		return res
	}
	res.Manifest = &m
	s.blockSize = m.BlockSize

	prev := ""
	failed := false
	for _, e := range m.Entries {
		status := BlockOK
		if want := chainDigest(prev, e.Checksum, e); want != e.Chain {
			status = BlockChainBroken
		} else if data, err := os.ReadFile(s.blockPath(e.Block)); err != nil {
			status = BlockMissing
		} else {
			sum := sha256.Sum256(data)
			if hex.EncodeToString(sum[:]) != e.Checksum {
				status = BlockCorrupt
			}
		}
		prev = e.Chain
		res.Statuses = append(res.Statuses, status)
		if status != BlockOK {
			failed = true
		}
		if failed {
			res.Recompute = append(res.Recompute, e.Block)
		} else {
			res.Trusted++
		}
	}
	return res
}

// LoadBlock reads and decodes a block by number. It does not verify the
// digest; callers use Verify for that.
func (s *Store) LoadBlock(n int) ([]Record, error) {
	data, err := os.ReadFile(s.blockPath(n))
	if err != nil {
		return nil, err
	}
	var b Block
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("block %d: %w", n, err)
	}
	if b.Block != n {
		return nil, fmt.Errorf("block file %d contains block %d", n, b.Block)
	}
	return b.Records, nil
}

// CorruptBlockForTest flips one byte in a block file so the checksum fails.
// It exists so tests and the demo can produce a damaged index without
// hand-writing files.
func (s *Store) CorruptBlockForTest(n int) error {
	p := s.blockPath(n)
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("block %d is empty", n)
	}
	data[len(data)/2] ^= 0x5A
	return os.WriteFile(p, data, 0o644)
}

// Blocks returns the committed block numbers in order.
func (r VerifyResult) Blocks() []int {
	if r.Manifest == nil {
		return nil
	}
	out := make([]int, len(r.Manifest.Entries))
	for i, e := range r.Manifest.Entries {
		out[i] = e.Block
	}
	return out
}

// WriteRawBlock writes an arbitrary payload as block n and returns its
// entry. Records is set to the caller-supplied count for reporting.
func (s *Store) WriteRawBlock(n int, start, end uint64, records int, payload []byte) (Entry, error) {
	sum := sha256.Sum256(payload)
	checksum := hex.EncodeToString(sum[:])
	if err := os.WriteFile(s.blockPath(n), payload, 0o644); err != nil {
		return Entry{}, err
	}
	return Entry{Block: n, Start: start, End: end, Records: records, Checksum: checksum}, nil
}

// LoadRawBlock returns the bytes of block n without verifying its digest.
func (s *Store) LoadRawBlock(n int) ([]byte, error) {
	return os.ReadFile(s.blockPath(n))
}

// RemoveBlocksFrom deletes every block file numbered n or higher so a
// recomputation cannot leave stale results behind.
func (s *Store) RemoveBlocksFrom(n int) error {
	matches, err := filepath.Glob(filepath.Join(s.dir, "block-*.bin"))
	if err != nil {
		return err
	}
	for _, p := range matches {
		var num int
		if _, err := fmt.Sscanf(filepath.Base(p), "block-%06d.bin", &num); err != nil {
			continue
		}
		if num >= n {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	}
	return nil
}

// Blocks lists the block numbers present on disk in numeric order. Gaps are
// legal: a checkpoint may be skipped at a boundary where the parser was
// mid-section.
func (s *Store) Blocks() ([]int, error) {
	matches, err := filepath.Glob(filepath.Join(s.dir, "block-*.bin"))
	if err != nil {
		return nil, err
	}
	var out []int
	for _, p := range matches {
		var num int
		if _, err := fmt.Sscanf(filepath.Base(p), "block-%06d.bin", &num); err != nil {
			continue
		}
		out = append(out, num)
	}
	sort.Ints(out)
	return out, nil
}
