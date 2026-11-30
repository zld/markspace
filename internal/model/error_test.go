package model

import (
	"errors"
	"strings"
	"testing"
)

func TestStructuredError(t *testing.T) {
	base := errors.New("crc mismatch")
	e := NewOffsetError(StageIngest, 4242, "bad crc", base)
	if e.Offset != 4242 || e.Stage != StageIngest {
		t.Fatal("fields not preserved")
	}
	if !errors.Is(e, base) {
		t.Fatal("Unwrap chain broken")
	}
	s := e.Error()
	if !strings.Contains(s, "ingest") || !strings.Contains(s, "4242") || !strings.Contains(s, "bad crc") {
		t.Fatalf("Error() missing context: %q", s)
	}
	g := NewError(StageLedger, "manifest too large", nil)
	if g.Offset != -1 {
		t.Fatal("offsetless error should carry -1")
	}
}

func TestAnomalyCodesStable(t *testing.T) {
	// Pin the wire codes; changing these breaks old manifests.
	want := []AnomalyType{
		AnomalyGap, AnomalyDuplicate, AnomalyTruncated, AnomalyChecksum,
		AnomalyWrap, AnomalySourceSwitch, AnomalyRTCPMapping,
		AnomalyOverflow, AnomalyLoss,
	}
	got := []string{
		"packet_gap", "duplicate_packet", "truncated_packet", "checksum_mismatch",
		"clock_wraparound", "source_switch", "rtcp_mapping_failed",
		"tick_overflow", "loss_unrecovered",
	}
	for i, w := range want {
		if string(w) != got[i] {
			t.Fatalf("code %d drifted: %q", i, w)
		}
	}
}

func TestLimitsSane(t *testing.T) {
	if MaxRecordBytes <= 0 || MaxManifestRows <= 0 || MaxInputBytes <= 0 {
		t.Fatal("limits must be positive")
	}
	if MaxInputBytes > 1<<62 {
		t.Fatal("input limit must stay inside int64")
	}
}
