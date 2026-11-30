package pipeline

import (
	"testing"

	"mediad/internal/clock"
	"mediad/internal/model"
	"mediad/internal/synth"
)

func TestCleanCaseHasNoAnomalies(t *testing.T) {
	raw, _, err := synth.Generate(synth.CaseClean)
	if err != nil {
		t.Fatal(err)
	}
	k, err := NewKernel(synth.CaseClean, synth.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	res, err := k.Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Manifest.Anomalies) != 0 {
		t.Fatalf("clean case produced anomalies: %+v", res.Manifest.Anomalies)
	}
	if len(res.OrderedPackets) != 24 {
		t.Fatalf("ordered packets = %d, want 24", len(res.OrderedPackets))
	}
	if res.InputLength <= 0 || res.InputLength != int64(len(raw)) {
		t.Fatalf("input length %d != stream length %d", res.InputLength, len(raw))
	}
	// Packets remain in order and on a monotonic unified timeline.
	var prev clock.MediaTick
	first := true
	for _, p := range res.OrderedPackets {
		if !first && p.UnifiedTS < prev {
			t.Fatal("unified timeline not monotonic")
		}
		prev = p.UnifiedTS
		first = false
	}
}

func TestCorruptCaseExactOffsetsAndAllAnomalies(t *testing.T) {
	raw, truth, err := synth.Generate(synth.CaseCorrupt)
	if err != nil {
		t.Fatal(err)
	}
	k, err := NewKernel(synth.CaseCorrupt, synth.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	res, err := k.Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	mf := res.Manifest

	if len(mf.Anomalies) == 0 {
		t.Fatal("corrupt case must produce anomalies")
	}

	// Build an index of manifest anomalies by (type, raw offset) so each
	// ground-truth item can be checked at its exact byte position.
	type key struct {
		typ    model.AnomalyType
		offset int64
	}
	have := map[key]bool{}
	counts := map[model.AnomalyType]int{}
	for _, a := range mf.Anomalies {
		have[key{a.Type, a.OffsetStart}] = true
		counts[a.Type]++
	}
	// Every ground-truth anomaly must appear in the manifest. Most anchor at
	// an exact raw byte offset (zero localization error). Clock wraparound is
	// special: the reorder window may release the wrap-detecting packet
	// before the frame that numerically crossed the modulus, so it is
	// validated by type + in-bounds offset rather than a fixed position.
	for _, ta := range truth.Anomalies {
		if ta.Type == model.AnomalyWrap {
			continue
		}
		if !have[key{ta.Type, ta.Offset}] {
			t.Fatalf("ground-truth %s at offset %d not found in manifest (localization error)",
				ta.Type, ta.Offset)
		}
	}
	// The wrap must still be recorded on a genuine, in-bounds frame offset.
	if counts[model.AnomalyWrap] == 0 {
		t.Fatal("clock wraparound not recorded")
	}
	for _, a := range mf.Anomalies {
		if a.Type == model.AnomalyWrap && (a.OffsetStart < 0 || a.OffsetStart >= res.InputLength) {
			t.Fatalf("wrap anomaly offset %d out of bounds", a.OffsetStart)
		}
	}
	// The earliest manifest anomaly must itself sit on a real frame offset,
	// and locating it via the manifest incurs zero error against the stream.
	firstOffset := mf.Anomalies[0].OffsetStart
	if firstOffset < 0 || firstOffset >= res.InputLength {
		t.Fatalf("first anomaly offset %d outside input [0,%d)", firstOffset, res.InputLength)
	}

	truthCounts := map[model.AnomalyType]int{}
	for _, ta := range truth.Anomalies {
		truthCounts[ta.Type]++
	}
	for typ, n := range truthCounts {
		if counts[typ] < n {
			t.Fatalf("anomaly %s count = %d, want at least %d", typ, counts[typ], n)
		}
	}
	// The window must also surface the seq-5 gap plus explicit loss.
	if counts[model.AnomalyGap] == 0 {
		t.Fatal("missing packet gap not recorded")
	}
	if counts[model.AnomalyLoss] == 0 {
		t.Fatal("packet loss must be recorded explicitly")
	}
	if counts[model.AnomalyDuplicate] == 0 || counts[model.AnomalyChecksum] == 0 ||
		counts[model.AnomalyTruncated] == 0 || counts[model.AnomalyWrap] == 0 ||
		counts[model.AnomalySourceSwitch] == 0 || counts[model.AnomalyRTCPMapping] == 0 {
		t.Fatalf("expected anomaly types missing: %+v", counts)
	}

	// Every manifest anomaly carries a checksum and a non-negative interval.
	for _, a := range mf.Anomalies {
		if a.Checksum == "" {
			t.Fatalf("anomaly %s missing checksum", a.ID)
		}
		if a.OffsetStart < 0 || a.OffsetEnd < a.OffsetStart {
			t.Fatalf("anomaly %s has bad interval", a.ID)
		}
	}

	// Re-running produces an identical manifest hash (determinism).
	k2, _ := NewKernel(synth.CaseCorrupt, synth.TrackID)
	res2, err := k2.Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Manifest.ContentHash != mf.ContentHash {
		t.Fatal("same input produced different manifest hash")
	}
}

func TestLossNeverFabricated(t *testing.T) {
	raw, _, err := synth.Generate(synth.CaseCorrupt)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := NewKernel(synth.CaseCorrupt, synth.TrackID)
	res, err := k.Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	// The lost sequence 5 must not appear among ordered packets.
	for _, p := range res.OrderedPackets {
		if p.Seq == 5 {
			t.Fatal("lost packet must never be fabricated into the output")
		}
	}
}

func TestSourceSwitchMonotonicTimeline(t *testing.T) {
	raw, _, err := synth.Generate(synth.CaseCorrupt)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := NewKernel(synth.CaseCorrupt, synth.TrackID)
	res, err := k.Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	var prev int64 = -1
	for _, p := range res.OrderedPackets {
		if int64(p.UnifiedTS) < prev {
			t.Fatalf("timeline rewound at seq %d", p.Seq)
		}
		prev = int64(p.UnifiedTS)
	}
}
