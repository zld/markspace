package mp4probe

import (
	"bytes"
	"os"
	"testing"

	"mediasync/internal/fixture"
)

func TestProbeGeneratedContainer(t *testing.T) {
	spec := fixture.DefaultSpec(17)
	video := spec.Build()
	// Use the fixture package's own writer through a full Generate to avoid
	// duplicating the MP4 layout here.
	dir := t.TempDir()
	m, err := fixture.Generate(dir, spec)
	if err != nil {
		t.Fatal(err)
	}
	data := readFile(t, dir+"/"+fixture.MP4File)
	st, rep := Probe(bytes.NewReader(data))
	if rep.HasErrors() {
		t.Fatalf("probe faults: %+v", rep.Faults)
	}
	if st.MajorBrand != "isom" || len(st.Tracks) != 1 {
		t.Fatalf("struct = %+v", st)
	}
	tr := st.Tracks[0]
	if tr.Kind != "video" || tr.Samples != m.Frames || len(tr.SyncSamples) != m.Frames/m.KeyInterval {
		t.Fatalf("track = %+v", tr)
	}
	if tr.Timescale.Num != fixture.VideoTicksPerSecond || tr.Duration != int64(m.Frames)*spec.FrameDurationTicks() {
		t.Fatalf("track timing = %+v", tr)
	}
	_ = video
}

func TestProbeTruncatedContainer(t *testing.T) {
	dir := t.TempDir()
	if _, err := fixture.Generate(dir, fixture.DefaultSpec(17)); err != nil {
		t.Fatal(err)
	}
	data := readFile(t, dir+"/"+fixture.MP4File)
	if _, rep := Probe(bytes.NewReader(data[:len(data)/2])); !rep.HasErrors() {
		t.Fatal("truncated container not reported")
	}
	if _, rep := Probe(bytes.NewReader([]byte("not an mp4"))); !rep.HasErrors() {
		t.Fatal("garbage container not reported")
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
