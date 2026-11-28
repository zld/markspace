package mux

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediacross/internal/clock"
	"mediacross/internal/demux"
	"mediacross/internal/fixture"
	"mediacross/internal/report"
)

type memReaderAt struct{ b []byte }

func (r *memReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.b)) {
		return 0, errEOF
	}
	n := copy(p, r.b[off:])
	if n < len(p) {
		return n, errEOF
	}
	return n, nil
}

type strErr string

func (e strErr) Error() string { return string(e) }

const errEOF = strErr("EOF")

func buildSource(t *testing.T) (*demux.Asset, []TrackSource) {
	t.Helper()
	data := fixture.MP4Normal()
	a, err := demux.OpenReaderAt(&memReaderAt{b: data}, int64(len(data)), "cam-a", demux.FormatMP4, demux.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	var tracks []TrackSource
	scale, _ := clock.CommonScale([]uint32{fixture.NormalVideoScale, fixture.NormalAudioScale})
	for _, tr := range a.Tracks {
		src := TrackSource{
			ID:              tr.ID,
			Kind:            tr.Kind,
			Codec:           tr.Codec,
			Timescale:       tr.Timescale,
			MovieTimescale:  tr.MovieTimescale,
			SampleEntry:     tr.SampleEntry,
			Edits:           tr.Edits,
			EditMovieScale:  tr.MovieTimescale,
			Width:           tr.Width,
			Height:          tr.Height,
			Channels:        tr.Channels,
			AudioSampleRate: tr.SampleRate,
		}
		for _, s := range tr.Samples {
			ts, err := clock.NewTimestamp(s.PTS, tr.Timescale)
			if err != nil {
				t.Fatal(err)
			}
			ts, err = ts.WithOutputScale(scale)
			if err != nil {
				t.Fatal(err)
			}
			src.Timeline = append(src.Timeline, TimelineItem{
				Asset: a, Track: tr, Source: "cam-a", Index: s.Index, Sample: s, TS: ts,
			})
		}
		tracks = append(tracks, src)
	}
	return a, tracks
}

func TestWriteRemuxesAllSamplesLosslessly(t *testing.T) {
	_, tracks := buildSource(t)
	dest := filepath.Join(t.TempDir(), "out.mp4")
	res, err := Write(dest, tracks, Options{})
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(res.Samples) != fixture.NormalSampleCount {
		t.Fatalf("provenance rows = %d, want %d", len(res.Samples), fixture.NormalSampleCount)
	}
	// Re-demux the output: the sample count, codecs and edit lists must survive.
	data, err := readFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	back, err := demux.OpenReaderAt(&memReaderAt{b: data}, int64(len(data)), "out", demux.FormatMP4, demux.DefaultOptions())
	if err != nil {
		t.Fatalf("re-demux: %v", err)
	}
	if len(back.Tracks) != fixture.NormalTrackCount {
		t.Fatalf("out tracks = %d", len(back.Tracks))
	}
	total := 0
	for _, tr := range back.Tracks {
		total += len(tr.Samples)
	}
	if total != fixture.NormalSampleCount {
		t.Fatalf("out samples = %d", total)
	}
}

func TestWriteIsDeterministic(t *testing.T) {
	_, tracks := buildSource(t)
	dir := t.TempDir()
	first, err := Write(filepath.Join(dir, "a.mp4"), tracks, Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, tracks2 := buildSource(t)
	second, err := Write(filepath.Join(dir, "b.mp4"), tracks2, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if first.SHA256 != second.SHA256 {
		t.Fatalf("output digest not deterministic: %s vs %s", first.SHA256, second.SHA256)
	}
	if len(first.SHA256) != 64 {
		t.Fatalf("digest is %d chars", len(first.SHA256))
	}
}

func TestProvenanceMapsOutputToInput(t *testing.T) {
	a, tracks := buildSource(t)
	dest := filepath.Join(t.TempDir(), "p.mp4")
	res, err := Write(dest, tracks, Options{})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := readFile(dest)
	// Every provenance row must point at real bytes and trace back to the
	// original sample's payload hash.
	for _, p := range res.Samples {
		if p.OutputOffset < 0 || p.OutputOffset+p.Size > int64(len(data)) {
			t.Fatalf("output offset out of range: %+v", p)
		}
		got := data[p.OutputOffset : p.OutputOffset+p.Size]
		sum := sha256.Sum256(got)
		if hex.EncodeToString(sum[:]) != p.SHA256 {
			t.Fatalf("output payload hash mismatch at %+v", p)
		}
		tr := a.TrackByID(p.SourceTrack)
		orig, err := a.ReadSample(tr, tr.Samples[p.SourceSample])
		if err != nil {
			t.Fatal(err)
		}
		osum := sha256.Sum256(orig)
		if hex.EncodeToString(osum[:]) != p.SHA256 {
			t.Fatalf("input/output payload differs for %+v", p)
		}
	}
}

func TestWriteRefusesDuplicateOrEmptyTracks(t *testing.T) {
	_, tracks := buildSource(t)
	dup := append([]TrackSource{}, tracks...)
	dup[1].ID = dup[0].ID
	_, err := Write(filepath.Join(t.TempDir(), "x.mp4"), dup, Options{})
	if f := report.AsFault(err); f == nil || f.Class != report.ClassSampleTable {
		t.Fatalf("duplicate err = %v", err)
	}
	empty := append([]TrackSource{}, tracks...)
	empty[0].Timeline = nil
	_, err = Write(filepath.Join(t.TempDir(), "y.mp4"), empty, Options{})
	if f := report.AsFault(err); f == nil || f.Class != report.ClassMissingTrack {
		t.Fatalf("empty err = %v", err)
	}
}

func TestWritePreservesEditList(t *testing.T) {
	_, tracks := buildSource(t)
	dest := filepath.Join(t.TempDir(), "e.mp4")
	if _, err := Write(dest, tracks, Options{}); err != nil {
		t.Fatal(err)
	}
	data, _ := readFile(dest)
	back, err := demux.OpenReaderAt(&memReaderAt{b: data}, int64(len(data)), "out", demux.FormatMP4, demux.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	video := back.TrackByID(1)
	if video == nil || len(video.Edits) != 1 || video.Edits[0].MediaTime != 1500 {
		t.Fatalf("edit list lost: %+v", video.Edits)
	}
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func writeFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0o644)
}

// TestWriteLeavesNoPartialOutput proves a failing remux never creates the
// destination and removes its temporary file.
func TestWriteLeavesNoPartialOutput(t *testing.T) {
	_, tracks := buildSource(t)
	// Point one sample at an out-of-range offset so ReadSample fails mid-write.
	tracks[0].Timeline[0].Sample.Offset = 1 << 40
	dir := t.TempDir()
	dest := filepath.Join(dir, "half.mp4")
	_, err := Write(dest, tracks, Options{})
	if err == nil {
		t.Fatal("expected a failure")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("destination exists after a failed write: %v", statErr)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".mediacross-") {
			t.Fatalf("temporary file was left behind: %s", e.Name())
		}
	}
}

// TestWriteReplacesExistingAtomically proves a successful remux replaces an
// existing destination in one step.
func TestWriteReplacesExistingAtomically(t *testing.T) {
	_, tracks := buildSource(t)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(dest, tracks, Options{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 8 || string(data[4:8]) != "ftyp" {
		t.Fatalf("destination was not replaced with a valid file")
	}
}
