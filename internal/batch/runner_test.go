package batch

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pion/rtp"

	"rtrepair/internal/ingest"
	"rtrepair/internal/model"
	"rtrepair/internal/mp4"
)

// buildTrace creates an fMP4 trace with fragCount fragments of samplesPer
// samples, first sample of each fragment a keyframe.
func buildTrace(t *testing.T, fragCount, samplesPer int) *mp4.Scan {
	t.Helper()
	spec := mp4.TraceSpec{TrackID: 1, Timescale: 48000, Handler: "soun"}
	base := uint64(0)
	for f := 0; f < fragCount; f++ {
		frag := mp4.FragmentSpec{Sequence: uint32(f + 1), BaseTime: base}
		for s := 0; s < samplesPer; s++ {
			frag.Samples = append(frag.Samples, mp4.SampleSpec{
				Duration: 960, Size: 4, Keyframe: s == 0,
				Payload: []byte{0x20, byte(f), byte(s), 0x00},
			})
		}
		spec.Fragments = append(spec.Fragments, frag)
		base += uint64(samplesPer) * 960
	}
	var buf bytes.Buffer
	if err := mp4.WriteFragmented(mp4.NewWriteSeeker(&buf), spec); err != nil {
		t.Fatal(err)
	}
	scan, err := mp4.ScanTrace(bytes.NewReader(buf.Bytes()), "trace.mp4")
	if err != nil {
		t.Fatal(err)
	}
	return scan
}

// eventLog renders packetCount in-order 20ms Opus RTP records plus optional
// boundary records. RTP timestamps advance exactly one frame per packet.
func eventLog(t *testing.T, packetCount int) string {
	t.Helper()
	var sb strings.Builder
	for i := 0; i < packetCount; i++ {
		p := &rtp.Packet{
			Header: rtp.Header{
				Version: 2, PayloadType: 96, SSRC: 1,
				SequenceNumber: uint16(i),
				Timestamp:      uint32(i) * 960,
			},
			Payload: []byte{0x20, 0x01, 0x02, 0x03},
		}
		raw, err := p.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		sb.WriteString(ingest.EncodePacket("src-a", 48000, model.CodecOpus, raw))
		sb.WriteByte('\n')
	}
	return sb.String()
}

func TestRunnerFullRunAndDeterminism(t *testing.T) {
	scan := buildTrace(t, 4, 2) // 8 samples / keyframes
	log := eventLog(t, 8)

	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")
	r := NewRunner(RunOptions{IndexPath: path, ChunkSize: 4, ReorderWindow: 8, AACSamples: 1024})
	res, err := r.Execute(strings.NewReader(log), "events.log", scan)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	defer res.Store.Close()
	if res.TotalEntries != 8 || res.ChunksWritten != 2 {
		t.Fatalf("entries=%d chunks=%d", res.TotalEntries, res.ChunksWritten)
	}
	firstHash := res.Store.ContentHash()

	// A second independent run over identical input must reproduce the hash.
	path2 := filepath.Join(dir, "index2.bin")
	r2 := NewRunner(RunOptions{IndexPath: path2, ChunkSize: 4, ReorderWindow: 8})
	res2, err := r2.Execute(strings.NewReader(log), "events.log", scan)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	defer res2.Store.Close()
	if res2.Store.ContentHash() != firstHash {
		t.Fatal("deterministic content hash violated across runs")
	}
}

func TestRunnerInterruptThenResume(t *testing.T) {
	scan := buildTrace(t, 4, 2)
	log := eventLog(t, 16)
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")

	// First invocation stops after one checkpoint.
	r1 := NewRunner(RunOptions{IndexPath: path, ChunkSize: 16, ReorderWindow: 8, StopAfterCheckpt: 1})
	res1, err := r1.Execute(strings.NewReader(log), "events.log", scan)
	if err == nil {
		t.Fatal("expected interruption error")
	}
	if res1 == nil || !res1.Interrupted || res1.ChunksWritten != 1 {
		t.Fatalf("interrupt state wrong: %+v err=%v", res1, err)
	}
	res1.Store.Close()

	// Resume verifies the one committed chunk and finishes the rest.
	r2 := NewRunner(RunOptions{IndexPath: path, ChunkSize: 16, ReorderWindow: 8, Resume: true})
	res2, err := r2.Execute(strings.NewReader(log), "events.log", scan)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	defer res2.Store.Close()
	if res2.ResumedChunks < 1 {
		t.Fatalf("resumed_chunks = %d", res2.ResumedChunks)
	}
	if res2.TotalEntries != 16 {
		t.Fatalf("total after resume = %d", res2.TotalEntries)
	}

	// Compare against a clean single-shot run: final hashes must match.
	cleanPath := filepath.Join(dir, "clean.bin")
	r3 := NewRunner(RunOptions{IndexPath: cleanPath, ChunkSize: 16, ReorderWindow: 8})
	res3, err := r3.Execute(strings.NewReader(log), "events.log", scan)
	if err != nil {
		t.Fatal(err)
	}
	defer res3.Store.Close()
	if res2.Store.ContentHash() != res3.Store.ContentHash() {
		t.Fatal("resumed run hash differs from clean run")
	}
}
