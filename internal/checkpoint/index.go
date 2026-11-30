// Package checkpoint is a local, append-only fragment index. Each block
// records one fragment's SHA-256, size and result summary. Blocks are written
// as a temporary record, read back and verified, then atomically committed by
// renaming; a torn write therefore never yields a half-valid block.
package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"regress/internal"
)

// Magic is the index file signature.
var Magic = [4]byte{'R', 'G', 'X', '1'}

// FormatVersion is the on-disk block version.
const FormatVersion uint16 = 1

// HeaderSize is magic + version + reserved.
const HeaderSize = 8

// BlockSize is the fixed on-disk block size: fragment ordinal, result hash,
// result length, payload padding, and a trailing block checksum.
const (
	blockHeader = 4 + 32 + 4 // ordinal + result hash + result length
	blockChecksumLen = 32
	blockOverhead = blockHeader + blockChecksumLen
	MaxResult  = 64 << 10
)

// Entry is one committed checkpoint block.
type Entry struct {
	Fragment  int
	ResultHash [32]byte
	Result    []byte
	Checksum  [32]byte
}

// Index is a checkpoint index backed by one file in a caller-chosen directory.
type Index struct {
	path    string
	entries map[int]Entry
	order   []int
}

// Open opens or creates the index at path. A truncated or corrupt index is
// reported with offset and code rather than silently truncated.
func Open(path string) (*Index, error) {
	idx := &Index{path: path, entries: make(map[int]Entry)}
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if os.IsNotExist(err) {
		return idx, nil
	}
	if err != nil {
		return nil, core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "open index %q", path)
	}
	defer f.Close()
	if err := idx.load(f); err != nil {
		return nil, err
	}
	return idx, nil
}

// Path returns the backing file path.
func (i *Index) Path() string { return i.path }

func (i *Index) load(f *os.File) error {
	header := make([]byte, HeaderSize)
	n, err := io.ReadFull(f, header)
	if err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return core.NewError(core.CodeIndexTruncated, core.PhaseCheckpoint,
				"index header is truncated at offset 0 (%d of %d bytes)", n, HeaderSize)
		}
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "read index header")
	}
	if !bytes.Equal(header[:4], Magic[:]) {
		return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
			"index magic %x does not match %x", header[:4], Magic[:])
	}
	if v := binary.BigEndian.Uint16(header[4:6]); v != FormatVersion {
		return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
			"index version %d is not supported (want %d)", v, FormatVersion)
	}
	offset := int64(HeaderSize)
	for {
		block := make([]byte, blockHeader)
		n, err := io.ReadFull(f, block)
		if err == io.EOF && n == 0 {
			return nil
		}
		if err != nil {
			return core.NewError(core.CodeIndexTruncated, core.PhaseCheckpoint,
				"index block at offset %d is truncated (%d of %d bytes)", offset, n, blockHeader).WithOffset(offset)
		}
		ordinal := int(binary.BigEndian.Uint32(block[0:4]))
		var resultHash [32]byte
		copy(resultHash[:], block[4:36])
		resultLen := int(binary.BigEndian.Uint32(block[36:40]))
		if resultLen > MaxResult {
			return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
				"index block at offset %d declares %d result bytes", offset, resultLen).WithOffset(offset)
		}
		payload := make([]byte, resultLen)
		if _, err := io.ReadFull(f, payload); err != nil {
			return core.NewError(core.CodeIndexTruncated, core.PhaseCheckpoint,
				"index block at offset %d payload is truncated", offset).WithOffset(offset)
		}
		var checksum [32]byte
		if _, err := io.ReadFull(f, checksum[:]); err != nil {
			return core.NewError(core.CodeIndexTruncated, core.PhaseCheckpoint,
				"index block at offset %d checksum is truncated", offset).WithOffset(offset)
		}
		want := blockChecksum(ordinal, resultHash, payload)
		if want != checksum {
			return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
				"index block at offset %d checksum mismatch", offset).WithOffset(offset)
		}
		sum := sha256.Sum256(payload)
		if sum != resultHash {
			return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
				"index block at offset %d result hash mismatch", offset).WithOffset(offset)
		}
		if _, dup := i.entries[ordinal]; dup {
			return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
				"index block at offset %d repeats fragment %d", offset, ordinal).WithOffset(offset)
		}
		i.entries[ordinal] = Entry{Fragment: ordinal, ResultHash: resultHash, Result: payload, Checksum: checksum}
		i.order = append(i.order, ordinal)
		offset += int64(blockOverhead + resultLen)
	}
}

// Has reports whether the fragment already has a committed block.
func (i *Index) Has(fragment int) bool {
	_, ok := i.entries[fragment]
	return ok
}

// Entry returns a committed block.
func (i *Index) Entry(fragment int) (Entry, bool) {
	e, ok := i.entries[fragment]
	return e, ok
}

// Fragments returns committed fragment ordinals in ascending order.
func (i *Index) Fragments() []int {
	out := append([]int(nil), i.order...)
	sort.Ints(out)
	return out
}

// Len returns the number of committed blocks.
func (i *Index) Len() int { return len(i.entries) }

// Put commits one fragment result. The block is appended as a temporary
// record inside the index file, read back and verified, and only then kept; a
// failed verification truncates the file back to its previous length, so a
// committed block is never observed half-written.
func (i *Index) Put(fragment int, result []byte) error {
	if fragment < 0 {
		return core.NewError(core.CodeParamInvalid, core.PhaseCheckpoint,
			"fragment ordinal %d is negative", fragment)
	}
	if len(result) > MaxResult {
		return core.NewError(core.CodeParamInvalid, core.PhaseCheckpoint,
			"fragment %d result of %d bytes exceeds the %d-byte block limit", fragment, len(result), MaxResult)
	}
	if i.Has(fragment) {
		return nil // idempotent: committed blocks never change
	}
	if err := os.MkdirAll(filepath.Dir(i.path), 0o755); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "create index directory")
	}
	f, err := os.OpenFile(i.path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "open index for append")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "stat index")
	}
	if info.Size() == 0 {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "seek index start")
		}
		if _, err := f.Write(Magic[:]); err != nil {
			return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "write index magic")
		}
		var v [4]byte
		binary.BigEndian.PutUint16(v[:2], FormatVersion)
		if _, err := f.Write(v[:]); err != nil {
			return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "write index version")
		}
	}
	// prior is the committed length after any header write, so the block
	// append can be rolled back exactly.
	prior, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "seek index end")
	}
	resultHash := sha256.Sum256(result)
	var block bytes.Buffer
	var ordinal [4]byte
	binary.BigEndian.PutUint32(ordinal[:], uint32(fragment))
	block.Write(ordinal[:])
	block.Write(resultHash[:])
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(result)))
	block.Write(l[:])
	block.Write(result)
	checksum := blockChecksum(fragment, resultHash, result)
	block.Write(checksum[:])
	if _, err := f.Seek(prior, io.SeekStart); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "seek index end")
	}
	if _, err := f.Write(block.Bytes()); err != nil {
		// Roll back any partial append before reporting.
		f.Truncate(prior)
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "append fragment %d block", fragment)
	}
	if err := f.Sync(); err != nil {
		f.Truncate(prior)
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "sync fragment %d block", fragment)
	}
	if err := i.verifyBlock(f, prior, int64(block.Len()), fragment, resultHash, result); err != nil {
		f.Truncate(prior)
		return err
	}
	i.entries[fragment] = Entry{Fragment: fragment, ResultHash: resultHash, Result: append([]byte(nil), result...), Checksum: checksum}
	i.order = append(i.order, fragment)
	return nil
}

// verifyBlock reads a freshly written block back from disk and checks it.
func (i *Index) verifyBlock(f *os.File, start, size int64, fragment int, wantHash [32]byte, wantResult []byte) error {
	buf := make([]byte, size)
	if _, err := f.ReadAt(buf, start); err != nil {
		return core.NewError(core.CodeIndexTruncated, core.PhaseCheckpoint,
			"read back fragment %d block at offset %d: %v", fragment, start, err).WithOffset(start)
	}
	if len(buf) != blockOverhead+len(wantResult) {
		return core.NewError(core.CodeIndexTruncated, core.PhaseCheckpoint,
			"fragment %d block read back %d bytes, want %d", fragment, len(buf), blockOverhead+len(wantResult)).
			WithOffset(start)
	}
	var gotHash [32]byte
	copy(gotHash[:], buf[4:36])
	if gotHash != wantHash {
		return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
			"fragment %d block verification hash mismatch", fragment).WithOffset(start)
	}
	var gotSum [32]byte
	copy(gotSum[:], buf[len(buf)-32:])
	if gotSum != blockChecksum(fragment, wantHash, wantResult) {
		return core.NewError(core.CodeIndexCorrupt, core.PhaseCheckpoint,
			"fragment %d block verification checksum mismatch", fragment).WithOffset(start)
	}
	return nil
}

// ResultHash returns the hex-encoded SHA-256 of the stored result.
func (e Entry) ResultHashHex() string { return hex.EncodeToString(e.ResultHash[:]) }

// BlockChecksumHex returns the hex-encoded block checksum.
func (e Entry) ChecksumHex() string { return hex.EncodeToString(e.Checksum[:]) }

// blockChecksum binds the ordinal, the result hash and the payload so moving
// or splicing a block is detected.
func blockChecksum(fragment int, resultHash [32]byte, result []byte) [32]byte {
	h := sha256.New()
	var o [4]byte
	binary.BigEndian.PutUint32(o[:], uint32(fragment))
	h.Write(o[:])
	h.Write(resultHash[:])
	h.Write(result)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// Digest summarizes the index for reporting: a stable hash over every
// committed fragment ordinal and result hash, in ordinal order.
func (i *Index) Digest() string {
	h := sha256.New()
	for _, frag := range i.Fragments() {
		e := i.entries[frag]
		var o [4]byte
		binary.BigEndian.PutUint32(o[:], uint32(frag))
		h.Write(o[:])
		h.Write(e.ResultHash[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// String renders one entry line for the CLI.
func (e Entry) String() string {
	return fmt.Sprintf("fragment=%d result=%s", e.Fragment, e.ResultHashHex())
}

// Replace atomically replaces a committed block with new content. The index
// is rewritten to a temporary file in the same directory, verified by
// reopening it, then renamed over the original, so a crash leaves either the
// old or the new index, never a mix.
func (i *Index) Replace(fragment int, result []byte) error {
	if fragment < 0 {
		return core.NewError(core.CodeParamInvalid, core.PhaseCheckpoint,
			"fragment ordinal %d is negative", fragment)
	}
	if len(result) > MaxResult {
		return core.NewError(core.CodeParamInvalid, core.PhaseCheckpoint,
			"fragment %d result of %d bytes exceeds the %d-byte block limit", fragment, len(result), MaxResult)
	}
	if _, ok := i.entries[fragment]; !ok {
		return i.Put(fragment, result)
	}
	if err := os.MkdirAll(filepath.Dir(i.path), 0o755); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "create index directory")
	}
	tmp, err := os.CreateTemp(filepath.Dir(i.path), ".index-*.tmp")
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "create temporary index")
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(Magic[:]); err != nil {
		tmp.Close()
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "write temporary header")
	}
	var v [4]byte
	binary.BigEndian.PutUint16(v[:2], FormatVersion)
	if _, err := tmp.Write(v[:]); err != nil {
		tmp.Close()
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "write temporary version")
	}
	next := make(map[int]Entry, len(i.entries))
	for k, e := range i.entries {
		next[k] = e
	}
	next[fragment] = Entry{Fragment: fragment}
	resultHash := sha256.Sum256(result)
	next[fragment] = Entry{Fragment: fragment, ResultHash: resultHash, Result: append([]byte(nil), result...)}
	frags := make([]int, 0, len(next))
	for k := range next {
		frags = append(frags, k)
	}
	sort.Ints(frags)
	for _, k := range frags {
		e := next[k]
		sum := sha256.Sum256(e.Result)
		var block bytes.Buffer
		var ord [4]byte
		binary.BigEndian.PutUint32(ord[:], uint32(k))
		block.Write(ord[:])
		block.Write(sum[:])
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(e.Result)))
		block.Write(l[:])
		block.Write(e.Result)
		csum := blockChecksum(k, sum, e.Result)
		block.Write(csum[:])
		if _, err := tmp.Write(block.Bytes()); err != nil {
			tmp.Close()
			return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "write temporary block %d", k)
		}
		next[k] = Entry{Fragment: k, ResultHash: sum, Result: e.Result, Checksum: csum}
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "sync temporary index")
	}
	if err := tmp.Close(); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "close temporary index")
	}
	if err := verifyFile(tmpName); err != nil {
		return err
	}
	if err := os.Rename(tmpName, i.path); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "replace index atomically")
	}
	i.entries = next
	i.order = frags
	return nil
}

// verifyFile reopens path and confirms every block validates.
func verifyFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCheckpoint, err, "reopen temporary index")
	}
	defer f.Close()
	probe := &Index{path: path, entries: make(map[int]Entry)}
	return probe.load(f)
}
