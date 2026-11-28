package report

import (
	"testing"

	"archivectl/internal/asset"
)

func sampleManifest() Manifest {
	return Manifest{
		Schema:    SchemaVersion,
		Processor: asset.ProcessorVersion,
		RunID:     "run-a",
		WorkDir:   "/tmp/x",
		Case:      "all",
		Inputs: []InputRecord{
			{Path: "b.mp4", Role: "video", Size: 10},
			{Path: "a.srt", Role: "subtitle", Size: 5},
		},
		Cues: []CueRecord{
			{VersionID: "v2", Index: 2, StartNs: 200, EndNs: 300, Text: []string{"y"}},
			{VersionID: "v1", Index: 1, StartNs: 100, EndNs: 200, Text: []string{"x"}},
		},
		Programs: []ProgramRecord{
			{Key: "p2", SpanStartNs: 0, SpanEndNs: 100},
			{Key: "p1", SpanStartNs: 0, SpanEndNs: 100, Roles: []string{"video", "audio"}},
		},
		Errors: []ErrorRecord{
			{Module: "mp4", Code: "E_MP4_STRUCTURE", Offset: 90, Recovered: true},
			{Module: "subtitle", Code: "E_FIELD_RANGE", Offset: 20, Recovered: true},
		},
		Metrics: MetricsRecord{TargetBps: 2000, ActualBps: 2001.23456, BitrateDeltaPct: 0.0617, PSNRDb: 40.12345, AlignmentErrorMs: 3.3333},
	}
}

func TestDigestStableAcrossOrdering(t *testing.T) {
	a := sampleManifest()
	b := sampleManifest()
	// Reverse every slice; canonicalisation must restore identical digests.
	for i, j := 0, len(b.Inputs)-1; i < j; i, j = i+1, j-1 {
		b.Inputs[i], b.Inputs[j] = b.Inputs[j], b.Inputs[i]
	}
	for i, j := 0, len(b.Cues)-1; i < j; i, j = i+1, j-1 {
		b.Cues[i], b.Cues[j] = b.Cues[j], b.Cues[i]
	}
	da, err := a.Digest()
	if err != nil {
		t.Fatal(err)
	}
	db, err := b.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if da != db {
		t.Fatalf("digests differ: %s vs %s", da, db)
	}
}

func TestDigestIgnoresRunIDAndRecovery(t *testing.T) {
	a := sampleManifest()
	b := sampleManifest()
	b.RunID = "run-b"
	b.Recovery = RecoveryRecord{Resumed: true, ResumeFrom: "merge", PartialCount: 1}
	da, _ := a.Digest()
	db, _ := b.Digest()
	if da != db {
		t.Fatal("run metadata must not affect the core digest")
	}
}

func TestDigestChangesWithContent(t *testing.T) {
	a := sampleManifest()
	b := sampleManifest()
	b.Metrics.PSNRDb = 41
	da, _ := a.Digest()
	db, _ := b.Digest()
	if da == db {
		t.Fatal("content change must change the digest")
	}
}

func TestCanonicaliseSortsNested(t *testing.T) {
	m := Manifest{
		Programs: []ProgramRecord{{
			Key:        "p",
			Roles:      []string{"video", "audio"},
			Selections: []SelectionRecord{{Kind: "video", StartNs: 40}, {Kind: "video", StartNs: 10}, {Kind: "audio", StartNs: 0}},
			Conflicts:  []ConflictRecord{{Kind: "video", StartNs: 30, A: "b"}, {Kind: "video", StartNs: 30, A: "a"}},
			Missing:    []MissingRecord{{Kind: "subtitle", StartNs: 5}, {Kind: "subtitle", StartNs: 1}},
		}},
	}
	m.Canonicalise()
	p := m.Programs[0]
	if p.Roles[0] != "audio" {
		t.Fatalf("roles=%v", p.Roles)
	}
	if p.Selections[0].Kind != "audio" || p.Selections[1].StartNs != 10 || p.Selections[2].StartNs != 40 {
		t.Fatalf("selections=%v", p.Selections)
	}
	if p.Conflicts[0].A != "a" {
		t.Fatalf("conflicts=%v", p.Conflicts)
	}
	if p.Missing[0].StartNs != 1 {
		t.Fatalf("missing=%v", p.Missing)
	}
}

func TestRecount(t *testing.T) {
	m := Manifest{Programs: []ProgramRecord{
		{Missing: []MissingRecord{{}, {}}, Conflicts: []ConflictRecord{{Resolved: true}, {Resolved: false}}},
		{Missing: []MissingRecord{{}}, Conflicts: []ConflictRecord{{Resolved: true}}},
	}}
	m.Recount()
	if m.MissingCount != 3 || m.ConflictCount != 3 || m.Unresolved != 1 {
		t.Fatalf("missing=%d conflicts=%d unresolved=%d", m.MissingCount, m.ConflictCount, m.Unresolved)
	}
}

func TestJSONDeterministic(t *testing.T) {
	a := sampleManifest()
	b := sampleManifest()
	ja, _ := a.JSON()
	jb, _ := b.JSON()
	if string(ja) != string(jb) {
		t.Fatal("JSON must be deterministic")
	}
}
