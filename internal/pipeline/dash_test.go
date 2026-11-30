package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"continuity/internal/fixture"
)

func TestDASHManifestEndToEnd(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	names := []string{"chunk-00010.m4s", "chunk-00011.m4s", "chunk-00012.m4s"}
	bases := []uint64{0, 6000, 12000}
	for i, name := range names {
		seg := fixture.Build(fixture.Spec{
			SequenceNumber:  uint32(10 + i),
			TrackID:         1,
			BaseMediaTime:   bases[i],
			Timescale:       90000,
			SampleDurations: []uint32{3000, 3000},
		})
		if err := os.WriteFile(filepath.Join(root, name), seg, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mpd := `<?xml version="1.0"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
  <Period><AdaptationSet><Representation id="r0">
    <SegmentTemplate media="chunk-$Number%05d$.m4s" timescale="90000" startNumber="10">
      <SegmentTimeline>
        <S t="0" d="180000" r="2"/>
      </SegmentTimeline>
    </SegmentTemplate>
  </Representation></AdaptationSet></Period>
</MPD>`
	if err := os.WriteFile(filepath.Join(root, "vod.mpd"), []byte(mpd), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(Options{
		Root: root, ManifestName: "vod.mpd", StateDir: stateDir,
		RunID: "dash", FailAfter: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Assets) != 3 || rep.Recomputed != 3 {
		t.Fatalf("DASH assets=%d recomputed=%d", len(rep.Assets), rep.Recomputed)
	}
}

func TestRemuxOnlyInvalidatesOnceThenStabilizes(t *testing.T) {
	root := workspace(t)
	stateDir := filepath.Join(root, "state")
	if _, err := Run(optsFor(root, stateDir, "remux")); err != nil {
		t.Fatal(err)
	}
	// packaging-only change: same mdat payload, extra free box
	orig, err := os.ReadFile(filepath.Join(root, "seg0.m4s"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seg0.m4s"),
		fixture.RemuxOnly(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(optsFor(root, stateDir, "remux"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recomputed != 1 || rep.Reused != 2 {
		t.Fatalf("remux recomputed=%d reused=%d, want 1/2",
			rep.Recomputed, rep.Reused)
	}
	// a third run with no further change must reuse everything
	stable, err := Run(optsFor(root, stateDir, "remux"))
	if err != nil {
		t.Fatal(err)
	}
	if stable.Recomputed != 0 || stable.Reused != 3 {
		t.Fatalf("stabilized run recomputed=%d reused=%d, want 0/3",
			stable.Recomputed, stable.Reused)
	}
}
