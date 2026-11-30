package probe

import (
	"bytes"
	"strings"
	"testing"

	"continuity/internal/fault"
	"continuity/internal/testmp4"
)

func buildFile(t *testing.T, specs ...testmp4.TrackSpec) []byte {
	t.Helper()
	b := testmp4.New()
	for _, s := range specs {
		if err := b.AddTrack(s); err != nil {
			t.Fatalf("add track: %v", err)
		}
	}
	raw, err := b.Build()
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return raw
}

func videoSpec() testmp4.TrackSpec {
	return testmp4.TrackSpec{
		Timescale: 1000,
		Handler:   "vide",
		Deltas:    []uint32{100, 100, 100, 100},
		Sizes:     []uint32{50, 60, 70, 80},
	}
}

func TestOpenValidSingleTrack(t *testing.T) {
	raw := buildFile(t, videoSpec())
	f, err := Reader(bytes.NewReader(raw), int64(len(raw)), "mem://a.mp4")
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if f.Brand != "isom" || len(f.Tracks) != 1 {
		t.Fatalf("unexpected file view: %+v", f)
	}
	tr := f.Tracks[0]
	if tr.Timescale != 1000 || tr.Handler != "vide" || tr.Codec != "avc1" {
		t.Fatalf("track metadata wrong: %+v", tr)
	}
	if len(tr.Samples) != 4 {
		t.Fatalf("want 4 samples, got %d", len(tr.Samples))
	}
	// Offsets must form a contiguous payload run.
	want := int64(0)
	for i, s := range tr.Samples {
		if i > 0 {
			prev := tr.Samples[i-1]
			if s.DataOffset != prev.DataOffset+prev.Size {
				t.Fatalf("sample %d not contiguous: %+v", i, s)
			}
		}
		if s.DecodeTime != want {
			t.Fatalf("sample %d decode time %d want %d", i, s.DecodeTime, want)
		}
		want += s.Delta
	}
	if tr.Duration != 400 {
		t.Fatalf("mdhd duration wrong: %d", tr.Duration)
	}
	if err := f.VerifyPayloadBounds(); err != nil {
		t.Fatalf("bounds: %v", err)
	}
}

func TestOpenTwoTracks(t *testing.T) {
	audio := testmp4.TrackSpec{
		Timescale: 48000, Handler: "soun",
		Deltas: []uint32{1024, 1024}, Sizes: []uint32{120, 130},
	}
	raw := buildFile(t, videoSpec(), audio)
	f, err := Reader(bytes.NewReader(raw), int64(len(raw)), "mem://two.mp4")
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if len(f.Tracks) != 2 {
		t.Fatalf("want 2 tracks, got %d", len(f.Tracks))
	}
	if f.Tracks[1].Handler != "soun" || f.Tracks[1].Codec != "mp4a" {
		t.Fatalf("second track wrong: %+v", f.Tracks[1])
	}
	// Audio payload starts exactly after the video chunk.
	v := f.Tracks[0].Samples
	a := f.Tracks[1].Samples
	if a[0].DataOffset != v[len(v)-1].DataOffset+v[len(v)-1].Size {
		t.Fatal("audio chunk must follow video chunk")
	}
}

func TestTruncatedPayloadDetected(t *testing.T) {
	raw := buildFile(t, videoSpec())
	// Cut the file inside mdat, after all headers but before payload end.
	cut := len(raw) - 40
	_, err := Reader(bytes.NewReader(raw[:cut]), int64(cut), "mem://cut.mp4")
	if err == nil {
		t.Fatal("truncated payload must error")
	}
	var fe *fault.Error
	if !asFault(err, &fe) || fe.Code != fault.CodeTruncated {
		t.Fatalf("want truncated_sample, got %v", err)
	}
	if fe.Path != "mem://cut.mp4" || fe.Track != 1 || fe.Offset < 0 {
		t.Fatalf("location fields missing: %+v", fe)
	}
}

func TestZeroDeltaRejected(t *testing.T) {
	spec := videoSpec()
	spec.Deltas[2] = 0
	raw := buildFile(t, spec)
	_, err := Reader(bytes.NewReader(raw), int64(len(raw)), "mem://zero.mp4")
	if err == nil || fault.CodeOf(err) != fault.CodeZeroDuration {
		t.Fatalf("want zero_duration, got %v", err)
	}
}

func TestMissingMoovRejected(t *testing.T) {
	// A bare ftyp cannot contain any trak.
	raw := buildFile(t, videoSpec())
	// Keep ftyp only: ftyp is the first box; find moov start.
	moovAt := indexOf(raw, "moov") - 4
	_, err := Reader(bytes.NewReader(raw[:moovAt]), int64(moovAt), "mem://ftyp.mp4")
	if err == nil || fault.CodeOf(err) != fault.CodeBadContainer {
		t.Fatalf("want bad_container, got %v", err)
	}
}

func TestLimitRejectsOversizedFile(t *testing.T) {
	spec := videoSpec()
	raw := buildFile(t, spec)
	// Pretend the logical size exceeds the limit without allocating.
	_, err := Reader(bytes.NewReader(raw), MaxFileSize+1, "mem://big.mp4")
	_ = err // Reader trusts size for bound checks; enforce via Open path:
	if err := checkSize("mem://big.mp4", MaxFileSize+1); err == nil ||
		fault.CodeOf(err) != fault.CodeLimit {
		t.Fatalf("want limit error, got %v", err)
	}
}

func TestOffsetIsCarriedInError(t *testing.T) {
	spec := videoSpec()
	spec.Sizes[0] = 0
	raw := buildFile(t, spec)
	_, err := Reader(bytes.NewReader(raw), int64(len(raw)), "mem://zs.mp4")
	if err == nil {
		t.Fatal("zero-size sample must error")
	}
	if !strings.Contains(err.Error(), "offset=") {
		t.Fatalf("error must carry offset: %v", err)
	}
}

func asFault(err error, target **fault.Error) bool {
	for err != nil {
		if fe, ok := err.(*fault.Error); ok {
			*target = fe
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func indexOf(haystack []byte, needle string) int {
	n := []byte(needle)
	for i := 0; i+4 <= len(haystack); i++ {
		if bytes.Equal(haystack[i:i+4], n) {
			return i
		}
	}
	return -1
}
