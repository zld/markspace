package media

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"mediad/fixture"
	"mediad/index"
)

// buildVOD writes one representation and returns its path plus the built
// metadata, so tests compare parser output against the exact bytes written.
func buildVOD(t *testing.T, spec fixture.TrackSpec, seed uint64) (string, fixture.Built) {
	t.Helper()
	dir := t.TempDir()
	built := fixture.BuildRepresentation(spec, fixture.NewRNG(seed))
	path, err := fixture.WriteFile(dir, "rep.mp4", built.Data)
	if err != nil {
		t.Fatal(err)
	}
	return path, built
}

func TestParseFileRecoversFragmentsAndSamples(t *testing.T) {
	spec := fixture.TrackSpec{
		Handler: "vide", TrackID: 1, Timescale: 90000,
		FrameDur: 3000, Frames: 8, FragFrames: 2, KeyEvery: 1, Title: "vid",
	}
	path, built := buildVOD(t, spec, 7)
	p, issues, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("unexpected fatal issues: %v", issues.Err())
	}
	if len(p.Tracks) != 1 {
		t.Fatalf("tracks=%d", len(p.Tracks))
	}
	tr := p.Tracks[0]
	if tr.ID != 1 || tr.Timescale != 90000 || tr.Handler != "vide" || tr.Name != "video" {
		t.Fatalf("track header wrong: %+v", tr)
	}
	if len(tr.Fragments) != len(built.Fragments) {
		t.Fatalf("fragments=%d want %d", len(tr.Fragments), len(built.Fragments))
	}
	for i, fr := range tr.Fragments {
		want := built.Fragments[i]
		if fr.MoofOff != want.MoofOff {
			t.Fatalf("fragment %d moof offset %d want %d", i, fr.MoofOff, want.MoofOff)
		}
		if fr.BaseTime != want.Base {
			t.Fatalf("fragment %d base %d want %d", i, fr.BaseTime, want.Base)
		}
		if len(fr.Samples) != want.Frames {
			t.Fatalf("fragment %d samples %d want %d", i, len(fr.Samples), want.Frames)
		}
		if got := fr.Samples[0].Sync; got != want.Sync {
			t.Fatalf("fragment %d sync %v want %v", i, got, want.Sync)
		}
		// Samples must exactly cover the mdat payload.
		var total uint32
		for _, s := range fr.Samples {
			total += s.Size
			if s.Offset < fr.MdatOff || s.Offset+int64(s.Size) > fr.MdatOff+fr.MdatSize {
				t.Fatalf("sample %d offset %d outside mdat [%d,%d)", s.Index, s.Offset, fr.MdatOff, fr.MdatOff+fr.MdatSize)
			}
		}
		if int(total) != len(want.Payload) {
			t.Fatalf("fragment %d sample bytes %d want %d", i, total, len(want.Payload))
		}
		for j := 1; j < len(fr.Samples); j++ {
			prev := fr.Samples[j-1]
			if fr.Samples[j].Decode != prev.Decode+uint64(prev.Duration) {
				t.Fatalf("fragment %d sample %d decode not contiguous", i, j)
			}
		}
	}
	if p.ParseDigest == "" || p.MovieTimescale != 90000 {
		t.Fatalf("digest=%q movie timescale=%d", p.ParseDigest, p.MovieTimescale)
	}
}

func TestParseFileDetectsTruncatedBox(t *testing.T) {
	spec := fixture.TrackSpec{Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000, Frames: 4, FragFrames: 2, KeyEvery: 1}
	path, built := buildVOD(t, spec, 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Cut the file in the middle of the second fragment's mdat.
	cut := len(data) - 10
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "trunc.mp4"), data[:cut], 0o644); err != nil {
		t.Fatal(err)
	}
	_, issues, err := ParseFile(filepath.Join(filepath.Dir(path), "trunc.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if !issues.Fatal() {
		t.Fatal("truncated file must be fatal")
	}
	found := false
	for _, is := range issues {
		if is.Loc.Offset > 0 && is.Loc.Path != "" && is.Loc.Path == filepath.Join(filepath.Dir(path), "trunc.mp4") {
			found = true
		}
	}
	if !found {
		t.Fatalf("truncation must be located in the file: %v", issues)
	}
	_ = built
}

func TestParseFileDetectsIllegalBoxSize(t *testing.T) {
	spec := fixture.TrackSpec{Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000, Frames: 2, FragFrames: 1, KeyEvery: 1}
	path, _ := buildVOD(t, spec, 1)
	data, _ := os.ReadFile(path)
	// Patch the ftyp size to a value smaller than the header.
	data[0], data[1], data[2], data[3] = 0, 0, 0, 4
	bad := filepath.Join(filepath.Dir(path), "bad.mp4")
	if err := os.WriteFile(bad, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, issues, _ := ParseFile(bad)
	if !issues.Has("mp4.invalid_length") {
		t.Fatalf("want invalid_length, got %v", issues)
	}
	if issues[0].Loc.Offset != 0 || issues[0].Loc.Path != bad {
		t.Fatalf("issue must point at offset 0 of %s: %v", bad, issues[0])
	}
}

// TestInPlaceEmsgEditOnlyChangesMetadata pins the fingerprint split: editing
// an emsg message byte in place must not disturb the container digest, so a
// metadata-only change expires only the metadata cache instead of forcing a
// full reparse.
func TestInPlaceEmsgEditOnlyChangesMetadata(t *testing.T) {
	dir := t.TempDir()
	evs := []fixture.EmsgEvent{{Timescale: 1000, Start: 500, Duration: 100, Scheme: "urn:x", Value: "1", Message: []byte("AAAA")}}
	b := fixture.BuildRepresentation(fixture.TrackSpec{Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000, Frames: 8, FragFrames: 1, KeyEvery: 1, Title: "v"}, fixture.NewRNG(1))
	data := fixture.AppendEmsgs(b.Data, evs)
	path, err := fixture.WriteFile(dir, "a.mp4", data)
	if err != nil {
		t.Fatal(err)
	}
	before, err := index.FingerprintFile(path, Scanner{})
	if err != nil {
		t.Fatal(err)
	}
	i := bytes.LastIndex(data, []byte("AAAA"))
	if i < 0 {
		t.Fatal("message not found")
	}
	data[i] = 'B'
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := index.FingerprintFile(path, Scanner{})
	if err != nil {
		t.Fatal(err)
	}
	if before.Container != after.Container {
		t.Fatal("in-place message edit must not change the container digest")
	}
	if before.Metadata == after.Metadata {
		t.Fatal("in-place message edit must change the metadata digest")
	}
	if before.Content == after.Content {
		t.Fatal("content digest must detect the edit")
	}
}
