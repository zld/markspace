package verify_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"medialab/internal/clock"
	"medialab/internal/fixtures"
	"medialab/internal/manifest"
	"medialab/internal/mp4"
	"medialab/internal/plan"
	"medialab/internal/verify"
)

func TestHashBytesAndFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.bin")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := verify.HashBytes([]byte("hello"))
	got, err := verify.HashFile(path)
	if err != nil || got != want {
		t.Fatalf("HashFile = %q, %v; want %q", got, err, want)
	}
	if want != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Errorf("unexpected sha256 %q", want)
	}
}

func TestHashSamplesMatchesConcatenation(t *testing.T) {
	data := []byte("abcdefghij")
	r := newReaderAt(data)
	samples := []mp4.Sample{
		{Index: 0, Offset: 0, Size: 3},
		{Index: 1, Offset: 3, Size: 4},
	}
	got, err := verify.HashSamples(r, samples)
	if err != nil {
		t.Fatal(err)
	}
	if got != verify.HashBytes([]byte("abcdefg")) {
		t.Fatalf("hash = %q", got)
	}
	if _, err := verify.HashSamples(r, []mp4.Sample{{Index: 2, Offset: 8, Size: 0}}); err == nil {
		t.Fatal("non-positive size must fail")
	}
}

type readerAt []byte

func newReaderAt(b []byte) *readerAt { r := readerAt(b); return &r }

func (r *readerAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(*r)) {
		return 0, errors.New("eof")
	}
	n := copy(p, (*r)[off:])
	return n, nil
}

func TestSegmentSamplesWindow(t *testing.T) {
	samples := []mp4.Sample{
		{Index: 0, DTS: 0}, {Index: 1, DTS: 100}, {Index: 2, DTS: 200}, {Index: 3, DTS: 300},
	}
	got, err := verify.SegmentSamples(samples, 100, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Index != 1 || got[1].Index != 2 {
		t.Fatalf("window = %+v", got)
	}
	if _, err := verify.SegmentSamples(samples, 0, -1); err == nil {
		t.Fatal("negative duration must fail")
	}
	if _, err := verify.SegmentSamples(samples, 1<<62, 1<<62); err == nil {
		t.Fatal("overflow must fail")
	}
}

func TestAggregateIsOrderIndependent(t *testing.T) {
	a := []verify.SegmentResult{{TrackID: 1, Name: "a", Got: "x"}, {TrackID: 1, Name: "b", Got: "y"}}
	b := []verify.SegmentResult{a[1], a[0]}
	if verify.Aggregate(a) != verify.Aggregate(b) {
		t.Fatal("aggregate must be order independent")
	}
	if verify.Aggregate(a) == verify.Aggregate([]verify.SegmentResult{{TrackID: 1, Name: "a", Got: "x"}}) {
		t.Fatal("aggregate must depend on members")
	}
}

func verifyFixture(t *testing.T, dir, manifestFile string) (*verify.Report, *manifest.Manifest) {
	t.Helper()
	m, err := manifest.Load(filepath.Join(dir, manifestFile))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := verify.Verify(m, verify.Options{
		ManifestPath: filepath.Join(dir, manifestFile),
		Metrics:      plan.Metrics{QualityFloor: 0.95, MaxBitrate: 12_000_000, BudgetMs: 300_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep, m
}

func fixtureDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixtures.Generate(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestVerifyValidFixture(t *testing.T) {
	dir := fixtureDir(t)
	rep, _ := verifyFixture(t, dir, "v1.json")
	if len(rep.Failures) != 0 {
		t.Fatalf("failures: %v", rep.Failures)
	}
	if rep.RoundTripRate != 1 {
		t.Errorf("roundtrip_rate = %.3f", rep.RoundTripRate)
	}
	if rep.KeyframeHitRate != 1 {
		t.Errorf("keyframe_hit_rate = %.3f", rep.KeyframeHitRate)
	}
	if rep.SegmentHashMatch != 1 {
		t.Errorf("segment_hash_match = %d", rep.SegmentHashMatch)
	}
	if rep.SegmentHashCount == 0 {
		t.Error("no segment hashes compared")
	}
	if rep.PlanErr != nil {
		t.Errorf("plan error: %v", rep.PlanErr)
	}
	if len(rep.RTP) != 1 || !rep.RTP[0].HasCaptureTime {
		t.Errorf("rtp observations = %+v", rep.RTP)
	}
}

func TestVerifyDetectsOutOfRangeSample(t *testing.T) {
	dir := fixtureDir(t)
	rep, _ := verifyFixture(t, dir, "corrupt.json")
	if len(rep.Failures) == 0 {
		t.Fatal("expected a located failure")
	}
	locatable := false
	for _, f := range rep.Failures {
		track, offset, stage, ok := clock.Fields(f)
		if ok && track == 9 && offset > 0 && stage == clock.StageParse {
			locatable = true
		}
	}
	if !locatable {
		t.Fatalf("failure is not locatable: %v", rep.Failures)
	}
}

func TestVerifyExplainsMetadataConflict(t *testing.T) {
	dir := fixtureDir(t)
	rep, _ := verifyFixture(t, dir, "conflict.json")
	if rep.PlanErr != nil {
		t.Fatalf("plan: %v", rep.PlanErr)
	}
	var explains []string
	for _, tp := range rep.Plan.Tracks {
		explains = append(explains, tp.Explanation...)
	}
	joined := ""
	for _, e := range explains {
		joined += e + "\n"
	}
	if !contains(joined, "metadata conflict on channel_count") {
		t.Fatalf("conflict not explained:\n%s", joined)
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestVerifyReportsUntrackedManifestTrack(t *testing.T) {
	dir := fixtureDir(t)
	m, err := manifest.Load(filepath.Join(dir, "v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.Files[0].Tracks[0].ID = 99
	m.Files[0].Tracks[0].Segments[0].SHA256 = verify.HashBytes([]byte("nope"))
	rep, _ := verify.Verify(m, verify.Options{ManifestPath: filepath.Join(dir, "v1.json")})
	if len(rep.Failures) == 0 {
		t.Fatal("expected failures for missing track")
	}
}

func TestSegmentMismatchIsAFailure(t *testing.T) {
	dir := fixtureDir(t)
	m, err := manifest.Load(filepath.Join(dir, "v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.Files[0].Tracks[0].Segments[0].SHA256 = verify.HashBytes([]byte("tampered"))
	rep, err := verify.Verify(m, verify.Options{ManifestPath: filepath.Join(dir, "v1.json")})
	if err != nil {
		t.Fatal(err)
	}
	if rep.SegmentHashMatch != 0 {
		t.Errorf("segment_hash_match = %d, want 0", rep.SegmentHashMatch)
	}
	if len(rep.Failures) == 0 {
		t.Fatal("a segment mismatch must produce a located failure")
	}
}
