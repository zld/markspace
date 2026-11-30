package rtcp

import (
	"testing"

	stdrtcp "github.com/pion/rtcp"

	"mediad/internal/boundary"
	"mediad/internal/clock"
	"mediad/internal/model"
)

func mappersWith(t *testing.T, ssrc uint32, startRaw uint32) map[uint32]*boundary.Mapper {
	t.Helper()
	m, err := boundary.NewMapper(1, clock.Rational{Num: clock.MediaRate, Den: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Begin(ssrc, startRaw, 0); err != nil {
		t.Fatal(err)
	}
	return map[uint32]*boundary.Mapper{ssrc: m}
}

func compoundSR(t *testing.T) []byte {
	t.Helper()
	sr := &stdrtcp.SenderReport{
		SSRC:        100,
		RTPTime:     1090,
		PacketCount: 7,
		OctetCount:  700,
		Reports: []stdrtcp.ReceptionReport{
			{SSRC: 200, FractionLost: 10, TotalLost: 3, Jitter: 5},
		},
	}
	raw, err := sr.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestProjectSenderReport(t *testing.T) {
	mappers := mappersWith(t, 100, 1000)
	batch, anomalies, err := Project(compoundSR(t), 4242, mappers)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 0 {
		t.Fatalf("unexpected anomalies: %d", len(anomalies))
	}
	if len(batch.Senders) != 1 || batch.Senders[0].UnifiedTS != 90 {
		t.Fatalf("sender projection wrong: %+v", batch.Senders)
	}
	if batch.Senders[0].Offset != 4242 || batch.Senders[0].PacketCount != 7 {
		t.Fatal("sender metadata not preserved")
	}
	if len(batch.Receptions) != 1 {
		t.Fatalf("want 1 reception block, got %d", len(batch.Receptions))
	}
	rb := batch.Receptions[0]
	if rb.SourceSSRC != 200 || rb.ReporterSSRC != 100 || rb.PacketsLost != 3 || rb.Offset != 4242 {
		t.Fatalf("reception block wrong: %+v", rb)
	}
}

func TestProjectMappingFailureIsAnomalyWithOffset(t *testing.T) {
	// Mapper only knows SSRC 100; the report references a different source.
	mappers := mappersWith(t, 999, 0)
	_, anomalies, err := Project(compoundSR(t), 555, mappers)
	if err != nil {
		t.Fatalf("mapping failure must be an anomaly, not a fatal error: %v", err)
	}
	if len(anomalies) != 1 {
		t.Fatalf("want 1 mapping anomaly, got %d", len(anomalies))
	}
	a := anomalies[0]
	if a.Type != model.AnomalyRTCPMapping || a.Stage != model.StageRTCP ||
		a.OffsetStart != 555 || a.SourceSSRC != 100 {
		t.Fatalf("mapping anomaly wrong: %+v", a)
	}
	if a.Checksum == "" {
		t.Fatal("anomaly must carry a checksum")
	}
}

func TestMalformedRTCPIsStructuredError(t *testing.T) {
	_, _, err := Project([]byte{0x80, 0x00}, 7, nil)
	if err == nil {
		t.Fatal("malformed RTCP must error")
	}
	var se *model.Error
	se, ok := err.(*model.Error)
	if !ok || se.Stage != model.StageRTCP || se.Offset != 7 {
		t.Fatalf("want structured rtcp error at offset 7, got %v", err)
	}
}

func TestReceiverReportBlocks(t *testing.T) {
	rr := &stdrtcp.ReceiverReport{
		SSRC: 300,
		Reports: []stdrtcp.ReceptionReport{
			{SSRC: 100, TotalLost: 2, Jitter: 1},
			{SSRC: 101, TotalLost: 0, Jitter: 0},
		},
	}
	raw, err := rr.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	batch, _, err := Project(raw, 9, map[uint32]*boundary.Mapper{})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Receptions) != 2 || batch.Receptions[0].ReporterSSRC != 300 {
		t.Fatalf("RR blocks wrong: %+v", batch.Receptions)
	}
}

func TestDigestStable(t *testing.T) {
	if digestOf("abc") != digestOf("abc") {
		t.Fatal("digest must be deterministic")
	}
	if digestOf("abc") == digestOf("abd") {
		t.Fatal("distinct inputs must hash differently")
	}
}
