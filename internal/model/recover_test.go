package model_test

import (
	"os"
	"path/filepath"
	"testing"

	"mediakernel/internal/fixture"
	"mediakernel/internal/model"
)

func loadSpec(t *testing.T, paths map[string]string) *model.MappingSpec {
	t.Helper()
	spec, err := model.LoadMapping(paths[fixture.MapFile])
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestStoreCommitLoadUpsert(t *testing.T) {
	dir := t.TempDir()
	s, err := model.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// empty store loads an empty journal
	j, err := s.Load()
	if err != nil || len(j.Products) != 0 {
		t.Fatalf("fresh store not empty: %v %+v", err, j)
	}
	ps := &model.ProductState{DerivedKey: "k1", Status: model.StateCommitted, OutputFile: "a.mov"}
	if err := s.Commit(ps); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get("k1")
	if err != nil || got.Status != model.StateCommitted || got.OutputFile != "a.mov" {
		t.Fatalf("commit/get failed: %+v err=%v", got, err)
	}
	// upsert keeps the same journal coherent
	ps.OutputSHA = "abc"
	if err := s.Commit(ps); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get("k1")
	if got.OutputSHA != "abc" {
		t.Fatal("upsert did not update entry")
	}
	// no temp files left behind
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" && e.Name() != model.StateFile {
			if len(filepath.Ext(e.Name())) == 0 {
				t.Fatalf("leftover temp artifact: %s", e.Name())
			}
		}
	}
}

func TestPipelineCrashThenRecoverThenReuse(t *testing.T) {
	paths := generateFixtures(t)
	spec := loadSpec(t, paths)
	outDir := filepath.Join(t.TempDir(), "out")

	pipe := &model.Pipeline{
		OutDir:     outDir,
		RTP:        model.RTPConfig{SSRC: 7, PayloadType: 96, ClockRate: spec.TargetTimescale},
		CrashPoint: model.CrashAfterPublish,
	}
	// first run: injected crash after publish, before state commit
	_, err := pipe.Run(paths[fixture.GoodFile], spec)
	if !model.IsCrash(err) || model.CrashStage(err) != "after-publish" {
		t.Fatalf("want injected after-publish crash, got %v", err)
	}
	// product exists, state journal does not
	entries, _ := os.ReadDir(outDir)
	var product string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".mov" {
			product = e.Name()
		}
		if e.Name() == model.StateFile {
			t.Fatal("state must not be committed before the crash point")
		}
	}
	if product == "" {
		t.Fatal("published product must survive the crash")
	}

	// rerun without crash: recover, verify, commit state without re-publishing
	pipe.CrashPoint = model.CrashNone
	rep, err := pipe.Run(paths[fixture.GoodFile], spec)
	if err != nil {
		t.Fatalf("recovery run failed: %+v", err)
	}
	if !rep.Recovered || rep.Published != 0 {
		t.Fatalf("recovery must not republish: %+v", rep)
	}
	if rep.Tracks != 2 || rep.Samples != 8 || rep.TimeError != 0 || rep.ByteError != 0 {
		t.Fatalf("recovered counters wrong: %+v", rep)
	}
	if len(rep.DerivedKey) != 64 || len(rep.OutputSHA) != 64 || len(rep.SourceSHA) != 64 {
		t.Fatalf("missing digests in report: %+v", rep)
	}
	if len(rep.RTPRecords) != 8 {
		t.Fatalf("recovered run should still emit RTP records, got %d", len(rep.RTPRecords))
	}

	// third run: fully committed state -> reuse, identical digest
	rep2, err := pipe.Run(paths[fixture.GoodFile], spec)
	if err != nil {
		t.Fatalf("reuse run failed: %+v", err)
	}
	if !rep2.Reused || rep2.Published != 0 {
		t.Fatalf("expected reuse, got %+v", rep2)
	}
	if rep2.OutputSHA != rep.OutputSHA || rep2.DerivedKey != rep.DerivedKey {
		t.Fatal("digests must stay stable across recovery and reuse")
	}
}

func TestPipelineRejectsTruncatedAndBadTable(t *testing.T) {
	paths := generateFixtures(t)
	outDir := filepath.Join(t.TempDir(), "out")
	pipe := &model.Pipeline{OutDir: outDir, RTP: model.RTPConfig{ClockRate: 90000}}

	if _, err := pipe.Run(paths[fixture.TruncatedFile], loadSpec(t, paths)); err == nil {
		t.Fatal("truncated input must fail")
	} else if f := model.AsFault(err); f == nil || f.Code != model.CodeTruncatedBox || f.Offset <= 0 {
		t.Fatalf("truncated fault must carry code and offset: %v", err)
	}
	if _, err := pipe.Run(paths[fixture.BadTableFile], loadSpec(t, paths)); err == nil {
		t.Fatal("bad sample table must fail")
	} else if f := model.AsFault(err); f == nil || f.Code != model.CodeSampleTable {
		t.Fatalf("bad-table fault code wrong: %v", err)
	}
	// nothing published on failure
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Fatalf("failed runs must leave no artifacts, got %v", entries)
	}
}

func TestPipelineDuplicateMappingNoProduct(t *testing.T) {
	paths := generateFixtures(t)
	spec := loadSpec(t, paths)
	spec.Rules[1].TargetTrackID = spec.Rules[0].TargetTrackID // duplicate target
	outDir := filepath.Join(t.TempDir(), "out")
	pipe := &model.Pipeline{OutDir: outDir, RTP: model.RTPConfig{ClockRate: 90000}}
	_, err := pipe.Run(paths[fixture.GoodFile], spec)
	if f := model.AsFault(err); f == nil || f.Code != model.CodeDuplicateTarget {
		t.Fatalf("want E_DUPLICATE_TARGET, got %v", err)
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Fatalf("mapping failure must not publish anything: %v", entries)
	}
}
