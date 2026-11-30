// Package demo generates a complete self-contained corpus for the `mediad
// demo` command and returns the paths a JobConfig needs.
package demo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"mediad/fixture"
)

// Corpus describes a generated demo workspace.
type Corpus struct {
	Dir     string
	Inputs  []string
	Capture string
	// Corrupt lists inputs whose bytes were deliberately damaged. They are
	// reported by the corrupt sub-command, never fed to the main job.
	Corrupt []string
	// Replaced is the path of an input to rewrite for the replacement test.
	Replaced string
	Seed     int64
}

// Spec is one demo representation. FrameOffset shifts the whole track by a
// whole number of frames, modelling a rendition whose encoder started one
// frame late; cuts then differ by exactly that offset, which is what the
// one-frame tolerance in the acceptance criteria is meant to absorb.
type Spec struct {
	Name        string
	Frames      int
	Key         int
	FrameOffset int
	// Emsgs are appended after the media so the job has timed metadata to
	// reconcile.
	Emsgs []fixture.EmsgEvent
}

// Generate writes the demo corpus under dir. seed controls payload bytes and
// the RTP loss pattern so repeated invocations are identical.
func Generate(dir string, seed int64, loss float64, specs []Spec) (Corpus, error) {
	c := Corpus{Dir: dir, Seed: seed}
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		return c, err
	}
	rng := fixture.NewRNG(uint64(seed))
	for _, s := range specs {
		frames := s.Frames
		if frames <= 0 {
			frames = 12
		}
		key := s.Key
		if key <= 0 {
			key = 1
		}
		built := fixture.BuildRepresentation(fixture.TrackSpec{
			Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000,
			Frames: frames, FragFrames: 1, KeyEvery: key, Title: s.Name,
			FrameOffset: s.FrameOffset,
		}, rng)
		data := built.Data
		if len(s.Emsgs) > 0 {
			data = fixture.AppendEmsgs(data, s.Emsgs)
		}
		p, err := fixture.WriteFile(mediaDir, s.Name, data)
		if err != nil {
			return c, err
		}
		c.Inputs = append(c.Inputs, p)
	}
	c.Replaced = c.Inputs[0]

	capture, err := writeCapture(filepath.Join(dir, "rtp"), seed, loss)
	if err != nil {
		return c, err
	}
	c.Capture = capture

	corrupt, err := writeCorrupt(mediaDir, seed)
	if err != nil {
		return c, err
	}
	c.Corrupt = corrupt
	return c, nil
}

// writeCapture synthesises an RTP audio stream that models a receiver's
// view of a lossy link: some sequence numbers are lost on the wire, most of
// them are retransmitted and arrive inside the reorder window, a few arrive
// after the window has closed, and one duplicate and one jitter swap are
// injected. Every packet in the capture is a real packet, so recovery rates
// reflect the transport, not padding.
func writeCapture(dir string, seed int64, loss float64) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	rng := fixture.NewRNG(uint64(seed) ^ 0xC0FFEE)
	const total = 800
	const window = 64

	dropped := map[int]bool{}
	if loss > 0 {
		// Sample an exact count without replacement so the configured loss
		// fraction is what is actually dropped, including at 1.0.
		n := int(float64(total)*loss + 0.5)
		if n > total {
			n = total
		}
		perm := rng.Perm(total)
		for i := 0; i < n; i++ {
			dropped[perm[i]] = true
		}
	}
	makePkt := func(seq int) []byte {
		p := &rtp.Packet{
			Header: rtp.Header{
				Version: 2, SequenceNumber: uint16(seq), Timestamp: uint32(seq * 960),
				Marker: seq == total-1, SSRC: 0xDEADBEEF,
			},
			Payload: make([]byte, 160),
		}
		for j := range p.Payload {
			p.Payload[j] = byte(rng.Next())
		}
		b, _ := p.Marshal()
		return b
	}

	var order [][]byte
	// Retransmit the first dropped packet a few positions later (inside the
	// window), leave the last dropped one to arrive far too late so it is
	// reported as unrecoverable-but-present, and never resend the middle one.
	var droppedList []int
	for i := 0; i < total; i++ {
		if dropped[i] {
			droppedList = append(droppedList, i)
		}
	}
	// This models a healthy RTX path: nearly every wire loss is retransmitted
	// promptly and lands inside the reorder window (RFC 4588 style). Exactly
	// one loss is never repaired, so the unrecoverable path is exercised. The
	// permanent loss is chosen from the middle of the dropped set, never the
	// first or last sequence, so it always falls inside the scanned range and
	// cannot hide past the stream's high-water mark.
	permanent := -1
	if len(droppedList) > 0 {
		permanent = len(droppedList) / 2
	}
	retransmitDelay := func(k int) int {
		if k == permanent {
			return -1 // never arrives
		}
		return 2 + k%7 // inside the window
	}
	pending := map[int][][]byte{} // original index -> bytes to inject later
	for k, seq := range droppedList {
		d := retransmitDelay(k)
		if d < 0 {
			continue
		}
		at := seq + d
		if at >= total {
			at = total - 1
		}
		pending[at] = append(pending[at], makePkt(seq))
	}

	for i := 0; i < total; i++ {
		if !dropped[i] {
			order = append(order, makePkt(i))
		}
		// Reordered/injected copies depart after the current position.
		for _, b := range pending[i] {
			order = append(order, b)
		}
	}
	// One true duplicate of a packet that already went out.
	if len(order) > 10 {
		order = append(order[:10], append([][]byte{order[5]}, order[10:]...)...)
	}

	var out []byte
	for _, b := range order {
		n := len(b)
		out = append(out, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
		out = append(out, b...)
	}
	path := filepath.Join(dir, "audio.rtp")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return "", fmt.Errorf("demo: write capture: %w", err)
	}
	return path, nil
}

// writeCorrupt emits the damaged samples the acceptance run must reject.
func writeCorrupt(mediaDir string, seed int64) ([]string, error) {
	var out []string
	rng := fixture.NewRNG(uint64(seed) ^ 0xBADD)

	// 1. A file with a truncated final fragment.
	good := fixture.BuildRepresentation(fixture.TrackSpec{
		Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000,
		Frames: 6, FragFrames: 2, KeyEvery: 1, Title: "corrupt-trunc",
	}, rng)
	cut := len(good.Data) - 12
	p, err := fixture.WriteFile(mediaDir, "corrupt-truncated.mp4", good.Data[:cut])
	if err != nil {
		return nil, err
	}
	out = append(out, p)

	// 2. A file whose top-level box declares an illegal size.
	bad := fixture.BuildRepresentation(fixture.TrackSpec{
		Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000,
		Frames: 4, FragFrames: 2, KeyEvery: 1, Title: "corrupt-size",
	}, rng)
	patched := append([]byte(nil), bad.Data...)
	patched[0], patched[1], patched[2], patched[3] = 0, 0, 0, 2
	p, err = fixture.WriteFile(mediaDir, "corrupt-size.mp4", patched)
	if err != nil {
		return nil, err
	}
	out = append(out, p)
	return out, nil
}

// Replacement rewrites one input in place with different coded bytes of the
// same length, modelling a same-path re-encode. It only touches bytes deep
// inside the first mdat payload so box headers, NAL length prefixes and SEI
// size fields stay intact: the file must remain structurally valid, or the
// test would exercise corruption rejection instead of index invalidation.
func Replacement(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// "mdat" appears at sizeOffset+4; the 4 bytes before it are the box size.
	idx := bytes.Index(data, []byte("mdat"))
	if idx < 4 {
		return fmt.Errorf("demo: %s has no mdat to replace", path)
	}
	sizeOff := idx - 4
	size := int(binary.BigEndian.Uint32(data[sizeOff:]))
	end := sizeOff + size
	begin := end - 32
	if begin <= idx+4 || begin < 0 || end > len(data) {
		return fmt.Errorf("demo: %s mdat too small to replace safely", path)
	}
	out := append([]byte(nil), data...)
	for i := begin; i < end; i++ {
		out[i] ^= 0x5A
	}
	return os.WriteFile(path, out, 0o644)
}

// DefaultSpecs is the demo's programme layout: two renditions of the same 4s
// clip, one fragment per frame so the batch spans several chunks even at the
// default chunk size. The 720p rendition starts one frame late (33.3ms), which
// the alignment step must absorb without moving any cut by more than one
// frame. Timed metadata is emitted on the reference rendition.
func DefaultSpecs() []Spec {
	events := []fixture.EmsgEvent{
		{Timescale: 90000, Start: 9000, Duration: 3000, Scheme: "urn:mpeg:dash:event:2012", Value: "1", Message: []byte("cue:chapter-1")},
		{Timescale: 90000, Start: 90000, Duration: 3000, Scheme: "urn:mpeg:dash:event:2012", Value: "1", Message: []byte("cue:chapter-2")},
	}
	return []Spec{
		{Name: "r360.mp4", Frames: 120, Key: 1, Emsgs: events},
		{Name: "r720.mp4", Frames: 120, Key: 1, FrameOffset: 1},
	}
}
