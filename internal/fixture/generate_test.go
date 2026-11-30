package fixture

import (
	"os"
	"path/filepath"
	"testing"
)

func baseSpec(name string) Spec {
	return Spec{
		Name:          name,
		FragmentCount: 3,
		Tracks: []Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 640, Height: 360,
				Color:          &Color{Primaries: 1, Transfer: 1, Matrix: 1},
				SampleDuration: 3000, SampleSize: 100, SyncEvery: 1, SamplesPerFragment: 2},
			{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 2, SampleRate: 48000,
				SampleDuration: 1024, SampleSize: 40, SamplesPerFragment: 2},
		},
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	a, ra, err := Build(baseSpec("x"))
	if err != nil {
		t.Fatal(err)
	}
	b, rb, err := Build(baseSpec("x"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("fixture bytes differ across builds")
	}
	if ra.RecoveredFragments != 3 || ra.CorruptFragments != 0 || rb.Fragments != 3 {
		t.Fatalf("result %+v", ra)
	}
	if ra.Timescale != 90000 || ra.VideoFragmentTicks != 6000 {
		t.Fatalf("anchor metadata %+v", ra)
	}
}

func TestBuildCorruptMdatReportsRecovered(t *testing.T) {
	spec := baseSpec("c")
	spec.CorruptMdat = true
	_, res, err := Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	if res.CorruptFragments != 1 || res.RecoveredFragments != 2 {
		t.Fatalf("result %+v", res)
	}
}

func TestGenerateFileAndReport(t *testing.T) {
	dir := t.TempDir()
	res, err := GenerateFile(dir, baseSpec("f"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(res.Path)
	if err != nil || info.Size() == 0 {
		t.Fatalf("stat %v: %v", res.Path, err)
	}
	rep := Report{Representations: []Result{res}}
	if err := WriteReport(dir, rep); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil || len(data) == 0 {
		t.Fatalf("report: %v", err)
	}
}

func TestBuildRejectsBadSpec(t *testing.T) {
	if _, _, err := Build(Spec{}); err == nil {
		t.Fatal("empty spec accepted")
	}
	spec := baseSpec("x")
	spec.FragmentCount = 0
	if _, _, err := Build(spec); err == nil {
		t.Fatal("zero fragments accepted")
	}
}
