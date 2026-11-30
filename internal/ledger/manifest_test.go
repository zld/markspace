package ledger

import (
	"errors"
	"path/filepath"
	"testing"

	"mediad/internal/model"
)

func sampleAnomaly(off int64, seq uint16, kind model.AnomalyType) model.Anomaly {
	return model.Anomaly{
		TrackID: 1, SourceSSRC: 100, Type: kind, Stage: model.StageReorder,
		OffsetStart: off, OffsetEnd: off + 10,
		SeqStart: seq, SeqEnd: seq, TimeStart: off, TimeEnd: off + 10,
		Checksum: "abc",
	}
}

func TestDeterministicManifest(t *testing.T) {
	build := func() *Manifest {
		l := New("case-x", 1)
		// Insert deliberately out of order.
		for _, a := range []model.Anomaly{
			sampleAnomaly(300, 5, model.AnomalyGap),
			sampleAnomaly(100, 1, model.AnomalyDuplicate),
			sampleAnomaly(200, 3, model.AnomalyChecksum),
		} {
			if err := l.Add(a); err != nil {
				t.Fatal(err)
			}
		}
		m, err := l.Finalize(0, 400)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m1, m2 := build(), build()
	if m1.ContentHash != m2.ContentHash {
		t.Fatal("same input must hash identically")
	}
	b1, err := Marshal(m1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := Marshal(m2)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatal("same input must serialize byte-identically")
	}
	// Entries must be ordered by raw offset.
	if m1.Anomalies[0].OffsetStart != 100 || m1.Anomalies[2].OffsetStart != 300 {
		t.Fatal("anomalies not ordered by offset")
	}
	// IDs auto-assigned and unique.
	if m1.Anomalies[0].ID == "" || m1.Anomalies[0].ID == m1.Anomalies[1].ID {
		t.Fatal("anomaly IDs missing or duplicated")
	}
}

func TestInvalidIntervalsRejected(t *testing.T) {
	l := New("c", 1)
	bad := sampleAnomaly(10, 1, model.AnomalyGap)
	bad.OffsetEnd = 5 // end < start
	if err := l.Add(bad); err == nil {
		t.Fatal("inverted interval must be rejected")
	}
	neg := sampleAnomaly(-1, 1, model.AnomalyGap)
	if err := l.Add(neg); err == nil {
		t.Fatal("negative offset must be rejected")
	}
	if _, err := l.Finalize(10, 5); err == nil {
		t.Fatal("inverted finalize interval must be rejected")
	}
}

func TestRowCapEnforced(t *testing.T) {
	l := New("c", 1)
	a := sampleAnomaly(0, 0, model.AnomalyGap)
	if err := l.Add(a); err != nil {
		t.Fatal(err)
	}
	// Forge the ledger to its limit without allocating 100k rows here.
	l.entries = make([]model.Anomaly, model.MaxManifestRows)
	if err := l.Add(a); err == nil {
		t.Fatal("manifest row cap must be enforced")
	}
}

func TestSaveLoadVerifyRoundTrip(t *testing.T) {
	l := New("case-f", 1)
	if err := l.Add(sampleAnomaly(77, 2, model.AnomalyTruncated)); err != nil {
		t.Fatal(err)
	}
	m, err := l.Finalize(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "nested", "manifest.json")
	if err := SaveFile(path, m); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(loaded); err != nil {
		t.Fatalf("round-trip verify failed: %v", err)
	}
	if loaded.SchemaVersion != SchemaVersion || loaded.ContentHash != m.ContentHash {
		t.Fatal("loaded manifest differs")
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	l := New("case-t", 1)
	if err := l.Add(sampleAnomaly(1, 1, model.AnomalyGap)); err != nil {
		t.Fatal(err)
	}
	m, _ := l.Finalize(0, 10)
	m.Anomalies[0].OffsetStart = 999 // mutate content without updating hash
	if err := Verify(m); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("want ErrHashMismatch, got %v", err)
	}
}
