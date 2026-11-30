package synth

import (
	"bytes"
	"testing"

	"mediad/internal/ingest"
	"mediad/internal/model"
)

func TestGenerateDeterministic(t *testing.T) {
	a, _, err := Generate(CaseCorrupt)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := Generate(CaseCorrupt)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("corrupt case must be byte-identical across runs")
	}
	c, _, err := Generate(CaseClean)
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := Generate(CaseClean)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(c, d) {
		t.Fatal("clean case must be byte-identical across runs")
	}
}

func TestUnknownCaseRejected(t *testing.T) {
	if _, _, err := Generate("nope"); err == nil {
		t.Fatal("unknown case must error")
	}
}

func TestCleanStreamParsesCleanly(t *testing.T) {
	raw, truth, err := Generate(CaseClean)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := ingest.ReadAll(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	// 24 RTP + 1 RTCP.
	if len(recs) != cleanPacketCount+1 {
		t.Fatalf("record count = %d", len(recs))
	}
	rtpCount, rtcpCount := 0, 0
	for _, r := range recs {
		if !r.CRCValid || r.Truncated {
			t.Fatalf("clean stream has a bad record at %d", r.Offset)
		}
		if r.IsRTCP {
			rtcpCount++
		} else {
			rtpCount++
		}
	}
	if rtpCount != cleanPacketCount || rtcpCount != 1 {
		t.Fatalf("rtp=%d rtcp=%d", rtpCount, rtcpCount)
	}
	if truth.FirstAnomalyOffset() != -1 {
		t.Fatal("clean case must report no anomalies")
	}
	// Offsets must be strictly increasing and the first one zero.
	if recs[0].Offset != 0 {
		t.Fatal("first record offset must be zero")
	}
	for i := 1; i < len(recs); i++ {
		if recs[i].Offset <= recs[i-1].Offset {
			t.Fatal("offsets must strictly increase")
		}
	}
}

func TestCorruptStreamCarriesExactGroundTruth(t *testing.T) {
	raw, truth, err := Generate(CaseCorrupt)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := ingest.ReadAll(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	byOffset := map[int64]*ingest.Record{}
	for _, r := range recs {
		byOffset[r.Offset] = r
	}

	// Every ground-truth anomaly offset must exist in the parsed stream.
	for _, ta := range truth.Anomalies {
		rec, ok := byOffset[ta.Offset]
		if !ok {
			t.Fatalf("ground-truth anomaly offset %d not in parsed records", ta.Offset)
		}
		switch ta.Type {
		case model.AnomalyTruncated:
			if !rec.Truncated {
				t.Fatalf("offset %d expected truncated", ta.Offset)
			}
		case model.AnomalyChecksum:
			if rec.CRCValid {
				t.Fatalf("offset %d expected bad CRC", ta.Offset)
			}
		case model.AnomalyRTCPMapping:
			if !rec.IsRTCP {
				t.Fatalf("offset %d expected an RTCP record", ta.Offset)
			}
		default:
			if !rec.CRCValid {
				t.Fatalf("offset %d unexpected bad CRC", ta.Offset)
			}
		}
	}

	// The specific defect sequences are present in the truth set.
	if len(truth.LossSeqs) != 1 || truth.LossSeqs[0] != 5 {
		t.Fatalf("loss seqs wrong: %v", truth.LossSeqs)
	}
	if len(truth.TruncatedSeqs) != 1 || truth.TruncatedSeqs[0] != 9 {
		t.Fatalf("truncated seqs wrong: %v", truth.TruncatedSeqs)
	}
	if len(truth.BadCRCSeqs) != 1 || truth.BadCRCSeqs[0] != 10 {
		t.Fatalf("bad crc seqs wrong: %v", truth.BadCRCSeqs)
	}
	if len(truth.WrapSeqs) != 1 || truth.WrapSeqs[0] != 8 {
		t.Fatalf("wrap seqs wrong: %v", truth.WrapSeqs)
	}
	if truth.SwitchSeq != 12 || truth.BadRTCPSrc != UnknownSrc {
		t.Fatal("switch/rtcp ground truth wrong")
	}
	if truth.FirstAnomalyOffset() < 0 {
		t.Fatal("corrupt case must have a first anomaly offset")
	}
}

func TestFrameBuilderOffsetsAccumulate(t *testing.T) {
	fb := newFrameBuilder()
	o0, err := fb.rtp([]byte("aaaa"), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	o1, err := fb.rtp([]byte("bbbbbb"), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if o0 != 0 || o1 <= o0 {
		t.Fatalf("offsets did not accumulate: %d then %d", o0, o1)
	}
	// Re-reading yields two records at those exact offsets.
	recs, err := ingest.ReadAll(bytes.NewReader(fb.bytes()))
	if err != nil || len(recs) != 2 || recs[1].Offset != o1 {
		t.Fatalf("round-trip offsets wrong: %+v err=%v", recs, err)
	}
}
