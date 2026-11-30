package index

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"sync"

	merrors "rtrepair/internal/errors"
)

// Store is a chunked index over one local file. All mutating operations are
// serialized; at most one chunk's worth of entries is ever held in memory.
type Store struct {
	mu          sync.Mutex
	indexPath   string
	ckptPath    string
	f           *os.File
	chunkSize   int
	metas       []ChunkMeta
	total       uint32
	contentHash string
}

// Create opens a fresh index, writing and fsyncing the file magic header.
func Create(indexPath string, chunkSize int) (*Store, error) {
	if chunkSize <= 0 {
		return nil, merrors.New(merrors.StageIndex, merrors.ReasonCheckpoint, indexPath, -1, "chunk size must be positive")
	}
	f, err := os.OpenFile(indexPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, indexPath, -1, "create index", err)
	}
	if _, err := f.Write(fileMagic); err != nil {
		f.Close()
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, indexPath, 0, "write magic", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, indexPath, 0, "sync magic", err)
	}
	s := &Store{indexPath: indexPath, ckptPath: indexPath + ".ckpt", f: f, chunkSize: chunkSize}
	if err := s.saveCheckpoint(); err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

// Open resumes an existing index, validating the magic header. Committed
// chunks are verified separately via VerifyCommitted.
func Open(indexPath string) (*Store, error) {
	ckptPath := indexPath + ".ckpt"
	ck, err := loadCheckpoint(ckptPath)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(indexPath, os.O_RDWR, 0o644)
	if err != nil {
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, indexPath, -1, "open index", err)
	}
	header := make([]byte, len(fileMagic))
	if _, err := io.ReadFull(f, header); err != nil {
		f.Close()
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonBadChecksum, indexPath, 0, "read magic", err)
	}
	if !bytes.Equal(header, fileMagic) {
		f.Close()
		return nil, merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, indexPath, 0, "bad index magic")
	}
	return &Store{
		indexPath:   indexPath,
		ckptPath:    ckptPath,
		f:           f,
		chunkSize:   ck.ChunkSize,
		metas:       ck.Chunks,
		total:       ck.TotalEntries,
		contentHash: ck.ContentHash,
	}, nil
}

// ChunkSize returns the configured packets-per-chunk.
func (s *Store) ChunkSize() int { return s.chunkSize }

// CommittedChunks returns how many chunks have durable checkpoints.
func (s *Store) CommittedChunks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.metas)
}

// TotalEntries returns the number of committed index entries.
func (s *Store) TotalEntries() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}

// WriteChunk serializes one chunk, flushes and fsyncs its bytes, then commits
// the checkpoint. The checkpoint is only written after the data is durable.
func (s *Store) WriteChunk(entries []Entry) (ChunkMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(entries) == 0 {
		return ChunkMeta{}, merrors.New(merrors.StageIndex, merrors.ReasonCheckpoint, s.indexPath, -1, "refuse empty chunk")
	}
	payload := encodeChunkPayload(entries)
	crc, sha := hashPayload(payload)
	idx := uint32(len(s.metas))

	offset, err := s.f.Seek(0, io.SeekEnd)
	if err != nil {
		return ChunkMeta{}, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.indexPath, -1, "seek end", err)
	}
	frame := encodeChunkFrame(idx, uint32(len(entries)), payload, crc, sha)
	if _, err := s.f.Write(frame); err != nil {
		return ChunkMeta{}, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.indexPath, offset, "write chunk", err)
	}
	if err := s.f.Sync(); err != nil {
		return ChunkMeta{}, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.indexPath, offset, "sync chunk", err)
	}

	meta := ChunkMeta{
		Index:      idx,
		Offset:     offset,
		Length:     int64(len(frame)),
		EntryCount: uint32(len(entries)),
		CRC:        crc,
		SHA256:     sha,
	}
	s.metas = append(s.metas, meta)
	s.total += uint32(len(entries))
	s.contentHash = foldHash(s.contentHash, sha)
	// Commit only after data + fsync succeeded.
	if err := s.saveCheckpoint(); err != nil {
		return ChunkMeta{}, err
	}
	return meta, nil
}

// ChunkVerification reports the result of checking one committed chunk.
type ChunkVerification struct {
	Index uint32
	OK    bool
	Meta  ChunkMeta
}

// VerifyCommitted re-reads every committed chunk and recomputes its hashes.
func (s *Store) VerifyCommitted() ([]ChunkVerification, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ChunkVerification, 0, len(s.metas))
	for _, m := range s.metas {
		raw := make([]byte, m.Length)
		if _, err := s.f.ReadAt(raw, m.Offset); err != nil {
			return out, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.indexPath, m.Offset, "read chunk", err)
		}
		crc, sha, err := decodeAndHashFrame(raw, m.Index)
		ok := err == nil && crc == m.CRC && sha == m.SHA256
		out = append(out, ChunkVerification{Index: m.Index, OK: ok, Meta: m})
	}
	return out, nil
}

// TruncateToChunks drops every chunk at or after n, resets the file tail and
// commits the reduced checkpoint. Used to discard corrupt/uncommitted work.
func (s *Store) TruncateToChunks(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 0 || n > len(s.metas) {
		return merrors.New(merrors.StageIndex, merrors.ReasonCheckpoint, s.indexPath, -1, "truncate range")
	}
	var newEnd int64 = int64(len(fileMagic))
	if n > 0 {
		newEnd = s.metas[n-1].Offset + s.metas[n-1].Length
	}
	if err := s.f.Truncate(newEnd); err != nil {
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.indexPath, newEnd, "truncate", err)
	}
	var total uint32
	var folded string
	for i := 0; i < n; i++ {
		total += s.metas[i].EntryCount
		folded = foldHash(folded, s.metas[i].SHA256)
	}
	s.metas = s.metas[:n]
	s.total = total
	s.contentHash = folded
	return s.saveCheckpoint()
}

// LookupByOrder finds and decodes the entry with the given order index, also
// returning the chunk that contains it for traceback.
func (s *Store) LookupByOrder(order uint32) (Entry, uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var base uint32
	for _, m := range s.metas {
		if order < base+m.EntryCount {
			entries, err := s.readChunkEntries(m)
			if err != nil {
				return Entry{}, m.Index, err
			}
			return entries[order-base], m.Index, nil
		}
		base += m.EntryCount
	}
	return Entry{}, 0, merrors.New(merrors.StageIndex, merrors.ReasonOutOfRange, s.indexPath, -1, "order index not found")
}

// ReadAllEntries decodes every committed chunk in order (used by the report;
// bounded per call by chunk size, not by total stream length).
func (s *Store) ReadAllEntries() ([][]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]Entry, 0, len(s.metas))
	for _, m := range s.metas {
		entries, err := s.readChunkEntries(m)
		if err != nil {
			return nil, err
		}
		out = append(out, entries)
	}
	return out, nil
}

// ContentHash returns the deterministic whole-index digest.
func (s *Store) ContentHash() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contentHash
}

// ChunkHashes returns committed chunk SHA-256 hashes in order.
func (s *Store) ChunkHashes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.metas))
	for i, m := range s.metas {
		out[i] = m.SHA256
	}
	return out
}

// Close releases the underlying file.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	err := s.f.Close()
	s.f = nil
	if err != nil {
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.indexPath, -1, "close", err)
	}
	return nil
}

func (s *Store) readChunkEntries(m ChunkMeta) ([]Entry, error) {
	raw := make([]byte, m.Length)
	if _, err := s.f.ReadAt(raw, m.Offset); err != nil {
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.indexPath, m.Offset, "read chunk", err)
	}
	payload, err := decodeChunkPayload(raw, m.Index, m.CRC, m.SHA256)
	if err != nil {
		return nil, err
	}
	return decodeChunkEntries(payload, m.EntryCount)
}

func encodeChunkPayload(entries []Entry) []byte {
	var b bytes.Buffer
	for _, e := range entries {
		raw := MarshalEntry(e)
		putU32(&b, uint32(len(raw)))
		b.Write(raw)
	}
	return b.Bytes()
}

func decodeChunkEntries(payload []byte, count uint32) ([]Entry, error) {
	out := make([]Entry, 0, count)
	for i := uint32(0); i < count; i++ {
		// Entries are length-prefixed sub-buffers; scan via a framing reader.
		if len(payload) < 4 {
			return nil, merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "truncated chunk entries")
		}
		n := binary.LittleEndian.Uint32(payload[:4])
		payload = payload[4:]
		if uint32(len(payload)) < n {
			return nil, merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "entry overruns chunk")
		}
		e, err := UnmarshalEntry(payload[:n])
		if err != nil {
			return nil, err
		}
		out = append(out, e)
		payload = payload[n:]
	}
	return out, nil
}

// foldHash chains a new chunk hash into the running content digest.
func foldHash(prev, chunkSHA string) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte(chunkSHA))
	return hex.EncodeToString(h.Sum(nil))
}
