package migrate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mediad/internal/ledger"
	"mediad/internal/model"
)

func v1JSON() []byte {
	return []byte(`{
  "version": 1,
  "case": "case-corrupt",
  "items": [
    {"id":"AN-000001","track":1,"ssrc":100,"kind":"gap","start":200,"length":12,
     "seq_lo":10,"seq_hi":12,"t_lo":200,"t_hi":212,"crc":"aa"},
    {"id":"AN-000002","track":1,"ssrc":100,"kind":"dup","start":320,"length":8,
     "seq_lo":15,"seq_hi":15,"t_lo":320,"t_hi":328,"crc":"bb"},
    {"id":"AN-000003","track":1,"ssrc":100,"kind":"crc","start":512,"length":20,
     "seq_lo":40,"seq_hi":40,"t_lo":512,"t_hi":532,"crc":"cc"}
  ]
}`)
}

func TestAdaptV1ToV2(t *testing.T) {
	m, err := AdaptV1(v1JSON())
	if err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != ledger.SchemaVersion {
		t.Fatalf("schema = %d, want %d", m.SchemaVersion, ledger.SchemaVersion)
	}
	if len(m.Anomalies) != 3 {
		t.Fatalf("rows = %d", len(m.Anomalies))
	}
	gap := m.Anomalies[0]
	if gap.Type != model.AnomalyGap || gap.OffsetStart != 200 || gap.OffsetEnd != 212 ||
		gap.SeqStart != 10 || gap.SeqEnd != 12 || gap.ID != "AN-000001" {
		t.Fatalf("gap row wrong: %+v", gap)
	}
	crc := m.Anomalies[2]
	if crc.Stage != model.StageIngest {
		t.Fatalf("crc kind should map to ingest stage, got %s", crc.Stage)
	}
	if err := Validate(m); err != nil {
		t.Fatalf("validate failed: %v", err)
	}
}

func TestAdaptRejectsBadV1(t *testing.T) {
	for name, raw := range map[string][]byte{
		"bad version": []byte(`{"version":9,"case":"x","items":[]}`),
		"bad kind":    []byte(`{"version":1,"case":"x","items":[{"kind":"bogus"}]}`),
		"bad json":    []byte(`{not json`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := AdaptV1(raw); err == nil {
				t.Fatal("want adapt error")
			}
		})
	}
}

func TestFullMigrationSwitchesPointerAndRollsBack(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "store"))
	const v1Name = "manifest.v1.json"
	if err := s.SeedLegacyV1(v1Name, v1JSON()); err != nil {
		t.Fatal(err)
	}
	expectedAdapted, err := AdaptV1(v1JSON())
	if err != nil {
		t.Fatal(err)
	}

	res, err := s.MigrateV1ToV2(v1JSON())
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	if len(res.Stages) != 4 || res.Stages[0] != StageAdapt || res.Stages[3] != StageSwitch {
		t.Fatalf("stages wrong: %v", res.Stages)
	}
	ptr, err := s.Pointer()
	if err != nil || ptr != manifestV2Name {
		t.Fatalf("pointer after migrate = %q, want %s", ptr, manifestV2Name)
	}
	cur, err := s.Current()
	if err != nil {
		t.Fatal(err)
	}
	if cur.ContentHash != expectedAdapted.ContentHash {
		t.Fatal("current content hash does not match adapter output")
	}
	if res.PrevHash != expectedAdapted.ContentHash {
		t.Fatalf("rollback-point hash = %s, want %s", res.PrevHash, expectedAdapted.ContentHash)
	}

	// Rollback must restore the previous pointer and match its checksum.
	restoredHash, err := s.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	if restoredHash != expectedAdapted.ContentHash {
		t.Fatalf("post-rollback checksum = %s, want %s", restoredHash, expectedAdapted.ContentHash)
	}
	ptr, _ = s.Pointer()
	if ptr != v1Name {
		t.Fatalf("pointer after rollback = %q, want %s", ptr, v1Name)
	}
}

func TestFailedMigrationLeavesPointerUntouched(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "store"))
	if err := s.SeedLegacyV1("manifest.v1.json", v1JSON()); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Pointer()
	if _, err := s.MigrateV1ToV2([]byte(`{"version":1,"case":"x","items":[{"kind":"nope"}]}`)); err == nil {
		t.Fatal("migration should fail at adapt stage")
	}
	after, _ := s.Pointer()
	if after != before || after != "manifest.v1.json" {
		t.Fatalf("pointer changed on failed migration: %q -> %q", before, after)
	}
	// No rollback point was created before the failed stage.
	if _, err := s.Rollback(); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("want ErrNoRollback, got %v", err)
	}
}

func TestMigrationIdempotent(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "store"))
	if err := s.SeedLegacyV1("manifest.v1.json", v1JSON()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MigrateV1ToV2(v1JSON()); err != nil {
		t.Fatal(err)
	}
	res, err := s.MigrateV1ToV2(v1JSON())
	if err != nil || !res.NoOp {
		t.Fatalf("second migration must be a no-op: %+v err=%v", res, err)
	}
}

func TestNoCurrentPointerError(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, err := s.Pointer(); !errors.Is(err, ErrNoCurrent) {
		t.Fatalf("want ErrNoCurrent, got %v", err)
	}
	if err := s.PutInitial("m.json", mustManifest(t)); err != nil {
		t.Fatal(err)
	}
	if err := s.PutInitial("m2.json", mustManifest(t)); err == nil {
		t.Fatal("PutInitial must refuse to overwrite a pointer")
	}
}

func TestRollbackPointFilesExist(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "store"))
	if err := s.SeedLegacyV1("manifest.v1.json", v1JSON()); err != nil {
		t.Fatal(err)
	}
	res, err := s.MigrateV1ToV2(v1JSON())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(res.RollbackPath); err != nil {
		t.Fatalf("rollback pointer backup missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), res.PrevName+".bak")); err != nil {
		t.Fatalf("rollback manifest backup missing: %v", err)
	}
}

func mustManifest(t *testing.T) *ledger.Manifest {
	t.Helper()
	l := ledger.New("c", 1)
	if err := l.Add(model.Anomaly{
		Type: model.AnomalyGap, Stage: model.StageReorder,
		OffsetStart: 1, OffsetEnd: 2, Checksum: "x",
	}); err != nil {
		t.Fatal(err)
	}
	m, err := l.Finalize(0, 3)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
