package demux_test

import (
	"os"
	"path/filepath"
	"testing"

	"mediarc/internal/demux"
	"mediarc/internal/fixture"
	"mediarc/internal/media"
)

func buildContainer(t *testing.T, brand string) (*fixture.MP4Result, string) {
	t.Helper()
	spec := fixture.MP4Spec{
		Brand:     brand,
		MovieTime: 1000,
		Tracks: []fixture.TrackSpec{
			{Handler: "vide", Codec4CC: "msyn", Timescale: 1000, Samples: 12, SampleLen: 24, KeyEvery: 4, HasCTTS: true},
			{Handler: "soun", Codec4CC: "syna", Timescale: 8000, Samples: 8, SampleLen: 16},
		},
	}
	res, err := fixture.BuildMP4(spec, 17)
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	dir := t.TempDir()
	ext := ".mp4"
	if brand == "qt  " {
		ext = ".mov"
	}
	path := filepath.Join(dir, "input"+ext)
	if err := os.WriteFile(path, res.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	return res, path
}

func TestParseMP4RoundTrip(t *testing.T) {
	res, path := buildContainer(t, "isom")
	c, err := demux.ParseMP4(path)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if c.Brand != "isom" || c.MovieScale != 1000 {
		t.Fatalf("brand/timescale wrong: %s %d", c.Brand, c.MovieScale)
	}
	if c.SampleCount() != res.SampleCount || res.SampleCount != 20 {
		t.Fatalf("sample count %d want %d", c.SampleCount(), res.SampleCount)
	}
	if len(c.Tracks) != 2 {
		t.Fatalf("tracks=%d", len(c.Tracks))
	}
	video := c.Tracks[0]
	if video.TrackID != 1 || video.Kind != media.KindVideo || video.Timescale != 1000 {
		t.Fatalf("video metadata wrong: %+v", video)
	}
	if video.CodecType != "msyn" || len(video.CodecConfig) == 0 {
		t.Fatalf("codec config not captured: %s", video.CodecType)
	}
	if len(video.Samples) != 12 {
		t.Fatalf("video samples=%d", len(video.Samples))
	}
	// Sample byte ranges must be half-open, in-order and inside mdat.
	for i, s := range video.Samples {
		if s.SrcRange.End-s.SrcRange.Start != int64(24) {
			t.Fatalf("sample %d size range wrong: %+v", i, s.SrcRange)
		}
		if !c.MdatRange.Contains(s.SrcRange.Start) {
			t.Fatalf("sample %d outside mdat", i)
		}
		if i > 0 && s.SrcRange.Start < video.Samples[i-1].SrcRange.End {
			t.Fatalf("sample ranges out of order at %d", i)
		}
		if s.Composition != 2 {
			t.Fatalf("ctts offset lost: %d", s.Composition)
		}
	}
	// Keyframe cadence from KeyEvery=4: indices 0,4,8 are sync.
	for i, s := range video.Samples {
		wantSync := i%4 == 0
		if s.Sync != wantSync {
			t.Fatalf("sample %d sync=%v want %v", i, s.Sync, wantSync)
		}
	}
	// Audio defaults to all-sync without stss.
	for _, s := range c.Tracks[1].Samples {
		if !s.Sync {
			t.Fatal("audio sample should default to sync")
		}
	}
}

func TestParseMOV(t *testing.T) {
	_, path := buildContainer(t, "qt  ")
	c, err := demux.ParseMOV(path)
	if err != nil {
		t.Fatalf("mov parse: %v", err)
	}
	if c.Brand != "qt  " || len(c.Tracks) != 2 {
		t.Fatalf("mov parse wrong: brand=%s tracks=%d", c.Brand, len(c.Tracks))
	}
}

func TestTruncatedBoxReportsOffset(t *testing.T) {
	res, _ := buildContainer(t, "isom")
	dir := t.TempDir()
	path := filepath.Join(dir, "trunc.mp4")
	// Cut the file in the middle of the mdat so a box header runs past EOF.
	cut := len(res.Data) - 7
	if err := os.WriteFile(path, res.Data[:cut], 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := demux.ParseMP4(path)
	me := media.AsError(err)
	if me == nil {
		t.Fatal("expected structured error on truncated input")
	}
	if me.Code != media.CodeTruncatedBox {
		t.Fatalf("code=%s want %s", me.Code, media.CodeTruncatedBox)
	}
	if me.Stage != media.StageParse || me.Offset < 0 {
		t.Fatalf("stage/offset missing: %+v", me)
	}
}

func TestBadOffsetSampleOutsideMdat(t *testing.T) {
	res, _ := buildContainer(t, "isom")
	data := append([]byte(nil), res.Data...)
	// Corrupt the stco absolute offset (the fixture leaves stco early in moov)
	// so the chunk points beyond the file. Locate "stco" and patch its offset.
	idx := indexOf(data, []byte("stco"))
	if idx < 0 {
		t.Fatal("stco not found")
	}
	offField := idx + 4 + 4 + 4 // box type + version/flags + entry count
	// Set an offset guaranteed beyond EOF.
	data[offField+0] = 0x7F
	data[offField+1] = 0xFF
	data[offField+2] = 0xFF
	data[offField+3] = 0xFF
	dir := t.TempDir()
	path := filepath.Join(dir, "badoff.mp4")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := demux.ParseMP4(path)
	me := media.AsError(err)
	if me == nil || me.Code != media.CodeBadOffset {
		t.Fatalf("expected BAD_OFFSET, got %v", err)
	}
	if me.Offset != 0x7FFFFFFF {
		t.Fatalf("offset not pinned to injected value: %d", me.Offset)
	}
}

func TestUnsupportedTrackWithoutSampleTable(t *testing.T) {
	res, _ := buildContainer(t, "isom")
	data := append([]byte(nil), res.Data...)
	// Rename the stbl box so its sizes stay valid but no sample table is found.
	idx := indexOf(data, []byte("stbl"))
	if idx < 0 {
		t.Fatal("stbl not found")
	}
	copy(data[idx:idx+4], []byte("zzzz"))
	dir := t.TempDir()
	path := filepath.Join(dir, "nostbl.mp4")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := demux.ParseMP4(path)
	me := media.AsError(err)
	if me == nil || me.Code != media.CodeUnsupportedTrack {
		t.Fatalf("expected UNSUPPORTED_TRACK, got %v", err)
	}
	if me.Stage != media.StageParse {
		t.Fatalf("wrong stage: %s", me.Stage)
	}
}

func TestMissingMoovRejected(t *testing.T) {
	// A file containing only an ftyp has no moov and must fail at parse.
	res, _ := buildContainer(t, "isom")
	ftypEnd := 0
	for i := 0; i+8 <= len(res.Data); i++ {
		if string(res.Data[i+4:i+8]) == "moov" {
			ftypEnd = i
			break
		}
	}
	if ftypEnd == 0 {
		t.Fatal("moov position not found")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ftyponly.mp4")
	if err := os.WriteFile(path, res.Data[:ftypEnd], 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := demux.ParseMP4(path)
	if media.AsError(err) == nil {
		t.Fatal("expected structured error for moov-less file")
	}
}

func indexOf(haystack, needle []byte) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
