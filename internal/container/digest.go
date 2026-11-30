package container

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"

	"github.com/zld/rtx/internal/clock"
)

// Digest separates what the media *is* from how the file *wraps* it. A
// content change forces recomputation of the asset; a packaging-only change
// (remux) forces re-parsing and comparison but may reuse results when the
// decoded sample map is identical.
type Digest struct {
	// Container is the digest of the raw file bytes plus its size.
	Container string `json:"container"`
	// Content is the digest of track identity, timebase and decoded sample
	// payloads in decode order. It is independent of byte layout.
	Content string `json:"content"`
	// TrackContent holds the per-track content digest, keyed by track ID.
	TrackContent map[uint32]string `json:"track_content"`
	// TrackLayout maps track ID -> layout fingerprint (sizes/offsets/timing).
	TrackLayout map[uint32]string `json:"track_layout"`
	// TrackTiming maps track ID -> timing fingerprint (timebase/ticks).
	TrackTiming map[uint32]string `json:"track_timing"`
	Bytes       int64             `json:"bytes"`
}

// FileContainerDigest hashes the whole file. It changes whenever the bytes on
// disk change, including a pure remux.
func FileContainerDigest(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Compute builds the full digest for a parsed asset and the raw file bytes.
// The asset must already carry sample payloads (as Read produces them).
func Compute(a *Asset, raw []byte) (*Digest, error) {
	if a == nil {
		return nil, &clock.Error{Kind: clock.ErrTrack, Sample: -1, Offset: 0, Detail: "nil asset"}
	}
	if len(raw) > 0 {
		h := sha256.New()
		h.Write(raw)
		d := &Digest{Container: hex.EncodeToString(h.Sum(nil)), Bytes: int64(len(raw)),
			TrackContent: map[uint32]string{}, TrackLayout: map[uint32]string{}, TrackTiming: map[uint32]string{}}
		content, tc, err := contentDigest(a)
		if err != nil {
			return nil, err
		}
		d.Content = content
		d.TrackContent = tc
		for _, tr := range a.Tracks {
			d.TrackLayout[tr.TrackID] = tr.LayoutFingerprint
			d.TrackTiming[tr.TrackID] = tr.TimingFingerprint
		}
		return d, nil
	}
	// Without raw bytes the container digest falls back to the per-track
	// layout so callers still get a stable, comparable value.
	h := sha256.New()
	for _, tr := range a.Tracks {
		io.WriteString(h, tr.LayoutFingerprint)
	}
	d := &Digest{Container: hex.EncodeToString(h.Sum(nil)), Bytes: a.FileBytes,
		TrackContent: map[uint32]string{}, TrackLayout: map[uint32]string{}, TrackTiming: map[uint32]string{}}
	content, tc, err := contentDigest(a)
	if err != nil {
		return nil, err
	}
	d.Content = content
	d.TrackContent = tc
	for _, tr := range a.Tracks {
		d.TrackLayout[tr.TrackID] = tr.LayoutFingerprint
		d.TrackTiming[tr.TrackID] = tr.TimingFingerprint
	}
	return d, nil
}

func contentDigest(a *Asset) (string, map[uint32]string, error) {
	overall := sha256.New()
	perTrack := map[uint32]string{}
	for _, tr := range a.Tracks {
		th := sha256.New()
		writeHeader(th, tr)
		for _, s := range tr.Samples {
			if s.DurationTicks < 0 {
				return "", nil, &clock.Error{Kind: clock.ErrTrack, TrackID: tr.TrackID, Sample: s.Index,
					Offset: s.DurationTicks, Detail: "negative sample duration"}
			}
			writeSample(th, s)
		}
		sum := hex.EncodeToString(th.Sum(nil))
		perTrack[tr.TrackID] = sum
		io.WriteString(overall, sum)
	}
	return hex.EncodeToString(overall.Sum(nil)), perTrack, nil
}

func writeHeader(h hash.Hash, tr Track) {
	io.WriteString(h, "track=")
	writeUint32(h, tr.TrackID)
	io.WriteString(h, "scale=")
	writeUint32(h, tr.Timescale)
	io.WriteString(h, "handler=")
	io.WriteString(h, tr.Handler)
	io.WriteString(h, "n=")
	writeUint32(h, uint32(len(tr.Samples)))
}

func writeSample(h hash.Hash, s SampleMap) {
	writeUint32(h, uint32(s.Size))
	writeUint32(h, uint32(s.DurationTicks))
	writeUint32(h, uint32(s.CompositionTicks))
	writeUint32(h, uint32(s.RawDTSTicks))
	if s.IsSync {
		io.WriteString(h, "S")
	} else {
		io.WriteString(h, "N")
	}
	h.Write(s.Data)
}

func writeUint32(h hash.Hash, v uint32) {
	var b [8]byte
	for i := 0; i < 4; i++ {
		b[i] = byte(v >> (8 * i))
	}
	h.Write(b[:4])
}
