package scan_test

import (
	"os"
	"path/filepath"
	"testing"

	"avpipe/internal/fixture"
	"avpipe/internal/scan"
)

func gen(t *testing.T, c fixture.Case) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixture.Generate(fixture.Options{Case: c, Out: dir}); err != nil {
		t.Fatalf("generate %s: %v", c, err)
	}
	return dir
}

func TestIndexCountsAndOrdering(t *testing.T) {
	for _, c := range []fixture.Case{fixture.CaseNormal, fixture.CaseDamaged} {
		t.Run(string(c), func(t *testing.T) {
			idx, err := scan.Load(scan.Options{InputDir: gen(t, c)})
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if len(idx.Tracks) != 3 {
				t.Fatalf("tracks = %d, want 3", len(idx.Tracks))
			}
			if got := idx.Boundaries(); got != 6 {
				t.Fatalf("boundaries = %d, want 6", got)
			}
			for _, tr := range idx.Tracks {
				if !tr.Complete {
					t.Errorf("track %d not marked complete", tr.ID)
				}
				if tr.Digest == "" || len(tr.Samples) == 0 {
					t.Errorf("track %d missing digest or samples", tr.ID)
				}
				// Stable key ordering: sample index ascends and keys are unique.
				seen := map[string]bool{}
				for i, s := range tr.Samples {
					if s.Index != i {
						t.Fatalf("track %d sample %d has index %d", tr.ID, i, s.Index)
					}
					if s.InputOffset < 0 {
						t.Fatalf("track %d sample %d negative offset", tr.ID, s.Index)
					}
					key := s.Key.String()
					if seen[key] {
						t.Fatalf("track %d duplicate key %s", tr.ID, key)
					}
					seen[key] = true
					if s.DurationTicks == 0 {
						t.Errorf("track %d sample %d has no duration ticks", tr.ID, s.Index)
					}
				}
			}
		})
	}
}

func TestIndexRecordsClockEvidence(t *testing.T) {
	idx, err := scan.Load(scan.Options{InputDir: gen(t, fixture.CaseDamaged)})
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range idx.Tracks {
		for _, s := range tr.Samples {
			if s.RawTicks < 0 || s.RawTicks > 0xFFFFFFFF {
				t.Fatalf("track %d sample %d raw ticks out of 32-bit range: %d", tr.ID, s.Index, s.RawTicks)
			}
			if s.Key.TrackID != tr.ID || s.Key.SampleIndex != s.Index || s.Key.InputOffset != s.InputOffset {
				t.Fatalf("track %d sample %d key mismatch: %+v", tr.ID, s.Index, s.Key)
			}
			if s.RawNS != -1 && s.Key.RawNS != s.RawNS {
				t.Fatalf("track %d sample %d key raw mismatch", tr.ID, s.Index)
			}
		}
	}
}

func TestCompleteIndexIsReused(t *testing.T) {
	dir := gen(t, fixture.CaseNormal)
	first, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	second, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if second.Digest != first.Digest {
		t.Fatalf("digest changed on unchanged input")
	}
	for i := range first.Tracks {
		if len(second.Tracks[i].Samples) != len(first.Tracks[i].Samples) {
			t.Fatalf("reused index sample count changed for track %d", first.Tracks[i].ID)
		}
	}
}

func TestIncompleteIndexIsNotReused(t *testing.T) {
	dir := gen(t, fixture.CaseNormal)
	first, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the cached index: mark incomplete and drop samples.
	cache := filepath.Join(dir, "index", "track-1.json")
	if err := os.WriteFile(cache, []byte(`{"id":1,"complete":false,"digest":"`+first.Tracks[0].Digest+`","samples":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Tracks[0].Samples) == 0 {
		t.Fatal("incomplete index was reused; expected a rescan")
	}
}

func TestDigestChangeForcesRescan(t *testing.T) {
	dir := gen(t, fixture.CaseNormal)
	first, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	// Modify one media byte. The digest must change and samples must be
	// re-read rather than taken from the stale cache.
	media := filepath.Join(dir, "media", "track1.mp4")
	blob, err := os.ReadFile(media)
	if err != nil {
		t.Fatal(err)
	}
	blob[len(blob)-1] ^= 0xFF
	if err := os.WriteFile(media, blob, 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if second.Tracks[0].Digest == first.Tracks[0].Digest {
		t.Fatal("track digest did not change after media edit")
	}
	if second.Digest == first.Digest {
		t.Fatal("index digest did not change after media edit")
	}
}

func TestSampleLimitRejectsTrack(t *testing.T) {
	dir := gen(t, fixture.CaseNormal)
	_, err := scan.Load(scan.Options{InputDir: dir, MaxSamples: 2})
	if err == nil {
		t.Fatal("expected an index-limit error")
	}
}

func TestDamagedTrackReportsOffsets(t *testing.T) {
	idx, err := scan.Load(scan.Options{InputDir: gen(t, fixture.CaseDamaged)})
	if err != nil {
		t.Fatal(err)
	}
	tr := idx.TrackByID(2)
	if tr == nil {
		t.Fatal("track 2 missing")
	}
	if tr.TruncatedAt < 0 {
		t.Fatal("track 2 should report a truncated tail")
	}
	found := false
	for _, s := range tr.Samples {
		if s.Truncated {
			found = true
			if s.InputOffset <= 0 {
				t.Errorf("truncated sample %d lacks an input offset", s.Index)
			}
			if s.AvailSize >= s.Size {
				t.Errorf("truncated sample %d reports %d/%d bytes available", s.Index, s.AvailSize, s.Size)
			}
		}
	}
	if !found {
		t.Fatal("no truncated sample flagged on track 2")
	}
	if len(tr.Issues) == 0 {
		t.Fatal("truncated track emitted no structured issue")
	}
}
