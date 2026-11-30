package manifest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zld/rtx/internal/worker"
)

func sampleResult() *worker.Result {
	return &worker.Result{
		Tracks: []worker.TraceMeta{{
			TrackID: 1, Timescale: 90000, SSRC: 7, FirstRTPTS: 0, LastRTPTS: 9000,
			Samples: []worker.SampleRecord{
				{Index: 0, PTS: 0, Duration: 33_333_333, RTPTS: 0},
				{Index: 1, PTS: 33_333_333, Duration: 33_333_333, RTPTS: 3000},
			},
		}},
		Digests: []worker.ArtifactDigest{{Name: "track-1.rtp", Bytes: 10, SHA256: "aa"}},
	}
}

func TestWriteReadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m := Build("/src/in.mp4", 1024, "content", "pkg", "params", 64000, sampleResult())
	dig, err := Write(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if dig.Name != Name || dig.SHA256 == "" {
		t.Fatalf("bad digest %+v", dig)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.InputName != "in.mp4" || got.Content != "content" || len(got.Tracks) != 1 {
		t.Fatalf("bad manifest %+v", got)
	}
	if len(got.Tracks[0].Checkpoints) != 2 || got.Tracks[0].Checkpoints[1].RTPTS != 3000 {
		t.Fatalf("bad checkpoints %+v", got.Tracks[0])
	}
}

func TestWriteDeterministic(t *testing.T) {
	m := Build("/src/in.mp4", 1024, "content", "pkg", "params", 64000, sampleResult())
	d1, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	d2, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatal("manifest digest not stable")
	}
}

func TestReadRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"version":1,"unexpected":true}`)
	if err := os.WriteFile(filepath.Join(dir, Name), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil {
		t.Fatal("expected unknown-field error")
	}
}

func TestReadRejectsVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Name), []byte(`{"version":99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil {
		t.Fatal("expected version error")
	}
}
