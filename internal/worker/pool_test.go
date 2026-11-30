package worker

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"
	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/container"
	"github.com/zld/rtx/internal/fixture"
	"github.com/zld/rtx/internal/planner"
)

func parse(t *testing.T, o fixture.Opts) (*container.Asset, []byte) {
	t.Helper()
	raw, err := fixture.Render(o)
	if err != nil {
		t.Fatal(err)
	}
	a, err := container.Read(byteReader(raw), int64(len(raw)), container.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return a, raw
}

func byteReader(b []byte) *os.File {
	f, err := os.CreateTemp("", "rtx-parse-*")
	if err != nil {
		panic(err)
	}
	f.Write(b)
	f.Seek(0, io.SeekStart)
	return f
}

func testParams() planner.Params {
	return planner.Params{TargetBPS: 70000, BudgetMS: 5000, PayloadType: 96, SSRC: 0x01020304,
		ClockRate: 90000, PacketizeMS: 20, Concurrency: 2, MaxPacketLen: 1200}
}

// readPackets frames the length-prefixed trace.
func readPackets(t *testing.T, path string) []rtp.Packet {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var out []rtp.Packet
	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		n := binary.BigEndian.Uint32(lenBuf[:])
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			t.Fatal(err)
		}
		var p rtp.Packet
		if err := p.Unmarshal(buf); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestRunWritesTraceAndMeta(t *testing.T) {
	a, _ := parse(t, fixture.Opts{Durations: []uint32{3000, 3000, 6000, 3000}, FastStart: true})
	dir := filepath.Join(t.TempDir(), "asset")
	res, err := Run(context.Background(), dir, a, testParams())
	if err != nil {
		t.Fatal(err)
	}
	if res.Packets != 4 {
		t.Fatalf("packets=%d", res.Packets)
	}
	if _, err := os.Stat(filepath.Join(dir, MetaName)); err != nil {
		t.Fatal("metadata missing")
	}
	pkts := readPackets(t, filepath.Join(dir, TraceFileName(1)))
	if len(pkts) != 4 {
		t.Fatalf("wire packets=%d", len(pkts))
	}
	// Sequence numbers must be contiguous and PTS order must be respected.
	// Durations 3000,3000,6000,3000 -> PTS 0,3000,6000,12000.
	pts := []uint32{0, 3000, 6000, 12000}
	for i, p := range pkts {
		if p.SequenceNumber != uint16(i) {
			t.Fatalf("seq %d = %d", i, p.SequenceNumber)
		}
		if p.Timestamp != pts[i] {
			t.Fatalf("packet %d ts=%d want %d", i, p.Timestamp, pts[i])
		}
		if !p.Marker {
			t.Fatalf("last packet of sample %d must set marker", i)
		}
	}
	// Payload retention must be exact.
	src := 0
	for _, s := range a.Tracks[0].Samples {
		src += len(s.Data)
	}
	if res.PayloadBytes != int64(src) {
		t.Fatalf("payload %d != source %d", res.PayloadBytes, src)
	}
}

func TestRunIsDeterministic(t *testing.T) {
	a, _ := parse(t, fixture.Opts{Durations: []uint32{3000, 3000, 3000}, FastStart: true})
	dir1 := filepath.Join(t.TempDir(), "a")
	dir2 := filepath.Join(t.TempDir(), "b")
	r1, err := Run(context.Background(), dir1, a, testParams())
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Run(context.Background(), dir2, a, testParams())
	if err != nil {
		t.Fatal(err)
	}
	if len(r1.Digests) != len(r2.Digests) {
		t.Fatalf("artifact count differs")
	}
	for i := range r1.Digests {
		if r1.Digests[i].Name != r2.Digests[i].Name || r1.Digests[i].SHA256 != r2.Digests[i].SHA256 {
			t.Fatalf("artifact %s differs between runs", r1.Digests[i].Name)
		}
	}
}

func TestRunPacketizesLargeSample(t *testing.T) {
	payload := make([][]byte, 3)
	for i := range payload {
		payload[i] = fixture.PayloadFor(1, i, 3000) // > MaxPacketLen
	}
	a, _ := parse(t, fixture.Opts{Durations: []uint32{3000, 3000, 3000}, Payload: payload, FastStart: true})
	dir := filepath.Join(t.TempDir(), "asset")
	res, err := Run(context.Background(), dir, a, testParams())
	if err != nil {
		t.Fatal(err)
	}
	if res.Packets != 9 {
		t.Fatalf("expected 3 packets/sample, got %d total", res.Packets)
	}
	pkts := readPackets(t, filepath.Join(dir, TraceFileName(1)))
	var rebuilt []byte
	for _, p := range pkts {
		if len(p.Payload) > 1200 {
			t.Fatalf("packet exceeds max length")
		}
		rebuilt = append(rebuilt, p.Payload...)
		if p.Marker != (len(rebuilt)%3000 == 0) {
			t.Fatalf("marker mis-set")
		}
	}
	if len(rebuilt) != 9000 {
		t.Fatalf("rebuilt %d bytes", len(rebuilt))
	}
}

func TestRunCancellationLeavesNoArtifact(t *testing.T) {
	a, _ := parse(t, fixture.Opts{Durations: genDurations(500), FastStart: true})
	dir := filepath.Join(t.TempDir(), "asset")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Run(ctx, dir, a, testParams())
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		t.Fatalf("cancelled run left artifact %s", e.Name())
	}
	if _, err := os.Stat(filepath.Join(dir, MetaName)); err == nil {
		t.Fatal("metadata must not exist after cancel")
	}
}

func TestRunTimelineErrorIsStructured(t *testing.T) {
	// Backward raw timestamps must surface a structured error with track and
	// sample location, and leave no artifact.
	a, _ := parse(t, fixture.Opts{
		Timescale:     90000,
		Durations:     []uint32{3000, 3000, 3000, 3000},
		Fragmented:    true,
		WrapBase:      9000,
		Backward:      true,
		BackwardAt:    2,
		BackwardDelta: 9000,
	})
	dir := filepath.Join(t.TempDir(), "asset")
	_, err := Run(context.Background(), dir, a, testParams())
	if err == nil {
		t.Fatal("expected timeline error")
	}
	if !clock.HasKind(err, clock.ErrBackward) {
		t.Fatalf("want backward, got %v", err)
	}
	e, ok := clock.AsError(err)
	if !ok || e.TrackID != 1 || e.Sample != 2 {
		t.Fatalf("bad location: %+v", e)
	}
	if _, err := os.Stat(filepath.Join(dir, MetaName)); err == nil {
		t.Fatal("failed run must not write metadata")
	}
}

func TestTraceFileJSON(t *testing.T) {
	a, _ := parse(t, fixture.Opts{Durations: []uint32{3000, 3000}, FastStart: true})
	dir := filepath.Join(t.TempDir(), "asset")
	if _, err := Run(context.Background(), dir, a, testParams()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, MetaName))
	if err != nil {
		t.Fatal(err)
	}
	var tf TraceFile
	if err := json.Unmarshal(data, &tf); err != nil {
		t.Fatal(err)
	}
	if tf.Version != 1 || len(tf.Tracks) != 1 || len(tf.Tracks[0].Samples) != 2 {
		t.Fatalf("bad trace file %+v", tf)
	}
}

func genDurations(n int) []uint32 {
	out := make([]uint32, n)
	for i := range out {
		out[i] = 3000
	}
	return out
}
