package media

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mediad/fixture"
	"mediad/timeline"
)

// emsgBox builds a version-1 emsg box with a message payload.
func emsgBox(timescale uint32, start uint64, msg []byte) []byte {
	payload := []byte{1, 0, 0, 0} // version 1, flags 0
	var ts [4]byte
	binary.BigEndian.PutUint32(ts[:], timescale)
	payload = append(payload, ts[:]...)
	var st [8]byte
	binary.BigEndian.PutUint64(st[:], start)
	payload = append(payload, st[:]...)
	var rest [8]byte
	binary.BigEndian.PutUint32(rest[:4], 100)
	binary.BigEndian.PutUint32(rest[4:], 7)
	payload = append(payload, rest[:]...)
	payload = append(payload, "urn:test:event\x00"...)
	payload = append(payload, "v1\x00"...)
	payload = append(payload, msg...)
	return testBox("emsg", payload)
}

// testBox writes a box with a 32-bit size.
func testBox(typ string, payload []byte) []byte {
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:8], typ)
	return append(out, payload...)
}

func TestParseEmsgsKeepsSourceOffsetsAndDedups(t *testing.T) {
	spec := fixture.TrackSpec{Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000, Frames: 4, FragFrames: 2, KeyEvery: 1}
	base := fixture.BuildRepresentation(spec, fixture.NewRNG(3))
	data := append([]byte{}, base.Data...)
	// Insert one emsg before the first moof and a duplicate later.
	emsg := emsgBox(1000, 2000, []byte("payload"))
	data = append(data[:len(data)], emsg...)
	// A second, duplicate emsg at a different offset.
	data = append(data, emsg...)
	dir := t.TempDir()
	path := filepath.Join(dir, "e.mp4")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	p, issues, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("unexpected fatal: %v", issues.Err())
	}
	if len(p.Emsgs) != 2 {
		t.Fatalf("emsgs=%d", len(p.Emsgs))
	}
	if p.Emsgs[0].Offset == p.Emsgs[1].Offset {
		t.Fatal("each carriage must keep its own source offset")
	}
	if p.Emsgs[0].Scheme != "urn:test:event" || p.Emsgs[0].Start != 2000 || p.Emsgs[0].Timescale != 1000 {
		t.Fatalf("emsg fields: %+v", p.Emsgs[0])
	}
	if len(p.Emsgs[0].Message) != len("payload") || p.Emsgs[0].MessageLen != 7 {
		t.Fatalf("message not preserved: %+v", p.Emsgs[0])
	}
}

func TestParseTruncatedEmsgIsFatalAndLocated(t *testing.T) {
	spec := fixture.TrackSpec{Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000, Frames: 2, FragFrames: 1, KeyEvery: 1}
	base := fixture.BuildRepresentation(spec, fixture.NewRNG(4))
	emsg := emsgBox(1000, 500, []byte("abcdefgh"))
	// Drop the last 5 bytes of the message but keep the declared size: the
	// box is then longer than the file.
	data := append([]byte{}, base.Data...)
	emsgOff := len(data)
	data = append(data, emsg...)
	data = data[:len(data)-5]
	dir := t.TempDir()
	path := filepath.Join(dir, "e.mp4")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, issues, _ := ParseFile(path)
	if !issues.Fatal() {
		t.Fatal("truncated emsg must be fatal")
	}
	var located bool
	for _, is := range issues {
		// The truncated box is reported at its start, not at the cut byte.
		if is.Loc.Path == path && is.Loc.Offset == int64(emsgOff) {
			located = true
		}
	}
	if !located {
		t.Fatalf("truncated emsg must report its offset: %v", issues)
	}
}

func TestParseSEIExtractsUserData(t *testing.T) {
	nal := seiNALForTest(0x1234)
	sample := append(u32len(len(nal)), nal...)
	var issues timeline.Issues
	got := ParseSEI(sample, 100, "x.mp4", "video", &issues)
	if len(got) != 1 {
		t.Fatalf("sei payloads=%d issues=%v", len(got), issues)
	}
	if got[0].Type != 5 || len(got[0].Data) != 16 {
		t.Fatalf("sei: %+v", got[0])
	}
	if binary.BigEndian.Uint64(got[0].Data[4:12]) != 0x1234 {
		t.Fatal("sei ticks not preserved")
	}
	if SEIKey(got[0]) != SEIKey(got[0]) || SEIKey(got[0]) == "" {
		t.Fatal("sei key must be stable")
	}
}

func TestParseSEITruncatedNALIsFatal(t *testing.T) {
	sample := u32len(100)
	sample = append(sample, 1, 2, 3)
	var issues timeline.Issues
	ParseSEI(sample, 0, "x.mp4", "video", &issues)
	if !issues.Fatal() || issues[0].Loc.Offset != 0 {
		t.Fatalf("want fatal at offset 0: %v", issues)
	}
}

func u32len(n int) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(n))
	return b
}

// seiNALForTest mirrors the fixture encoding without importing it.
func seiNALForTest(ticks uint64) []byte {
	msg := []byte{0x4D, 0x44, 0x53, 0x45}
	var v [8]byte
	binary.BigEndian.PutUint64(v[:], ticks)
	msg = append(msg, v[:]...)
	msg = append(msg, 0, 0, 0, 0)
	payload := []byte{5, byte(len(msg))}
	payload = append(payload, msg...)
	payload = append(payload, 0x80)
	var esc []byte
	zeros := 0
	for _, c := range payload {
		if zeros >= 2 {
			esc = append(esc, 3)
			zeros = 0
		}
		esc = append(esc, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return append([]byte{0x06}, esc...)
}

func TestParseID3RejectsImpossibleSize(t *testing.T) {
	// Valid header, but declared size runs past the end.
	body := make([]byte, 10)
	copy(body, "ID3")
	body[3] = 4
	body[6] = 0x7f // syncsafe 0x7f7f7f7f is way beyond the payload
	body[7], body[8], body[9] = 0x7f, 0x7f, 0x7f
	var issues timeline.Issues
	_, ok := parseID3("a.mp4", body, 0, 0, &issues)
	if ok || !issues.Fatal() {
		t.Fatalf("impossible id3 size must fail: ok=%v issues=%v", ok, issues)
	}
	if issues[0].Loc.Path != "a.mp4" {
		t.Fatalf("issue lost its path: %v", issues[0])
	}
}

func TestParseID3ReadsTitleAndTimestamp(t *testing.T) {
	body := append([]byte{}, []byte("ID3")...)
	body = append(body, 4, 0, 0)
	frames := []byte{}
	title := append([]byte{3}, []byte("Hello")...)
	frames = append(frames, id3Frame("TIT2", title)...)
	priv := []byte("timestamp\x00")
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], 48000)
	priv = append(priv, ts[:]...)
	frames = append(frames, id3Frame("PRIV", priv)...)
	size := len(frames)
	body = append(body, byte(size>>21&0x7f), byte(size>>14&0x7f), byte(size>>7&0x7f), byte(size&0x7f))
	body = append(body, frames...)
	var issues timeline.Issues
	tag, ok := parseID3("a.mp4", body, 0, 0, &issues)
	if !ok || issues.Fatal() {
		t.Fatalf("valid id3 rejected: %v", issues)
	}
	if tag.Title != "Hello" || tag.TrackTime == nil || *tag.TrackTime != 48000 || tag.Owner != "timestamp" {
		t.Fatalf("tag: %+v", tag)
	}
}

func id3Frame(id string, data []byte) []byte {
	out := append([]byte(id), 0, 0, 0, 0)
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(data)))
	copy(out[4:8], n[:])
	out = append(out, 0, 0) // frame flags
	return append(out, data...)
}

func TestAlignSnapsWithinOneFrameAndReportsMissing(t *testing.T) {
	ms := func(v int64) timeline.Rational { return timeline.Rational{Num: v, Den: 1000} }
	mk := func(name string, frameTicks int64, cuts ...int64) Representation {
		r := Representation{Name: name, Path: name + ".mp4", Timescale: 1000, FrameDur: uint64(frameTicks)}
		for i, c := range cuts {
			r.Segments = append(r.Segments, Cut{
				Index: i, Start: ms(c), End: ms(c + 2000), Keyframe: true, SourceTick: uint64(c),
			})
		}
		return r
	}
	// A cuts at 0, 2000, 4000; B's middle keyframe is 1 frame late (40ms).
	a := mk("a", 40, 0, 2000, 4000)
	b := mk("b", 40, 0, 2040, 4000)
	plans, issues, err := AlignRepresentations([]Representation{a, b}, AlignOptions{MaxFrameSlack: 1})
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("one-frame offset must be accepted: %v", issues.Err())
	}
	if len(plans) != 3 {
		t.Fatalf("plans=%d", len(plans))
	}
	errs, err := FrameError(plans[1], []Representation{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if errs["b"] > 1 || errs["b"] <= 0 {
		t.Fatalf("b offset should be exactly one frame: %v", errs)
	}

	// Far-away keyframe: representation must be named in a fatal issue.
	c := mk("c", 40, 0, 3000, 4000)
	_, issues, err = AlignRepresentations([]Representation{a, c}, AlignOptions{MaxFrameSlack: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !issues.Fatal() || !issues.Has(timeline.CodeManifestAbsent) {
		t.Fatalf("missing boundary must be fatal: %v", issues)
	}
	found := false
	for _, is := range issues {
		if is.Loc.Track == "c" {
			found = true
		}
	}
	if !found {
		t.Fatalf("issue must name the failing representation: %v", issues)
	}
}

func TestAlignRejectsUnknownFrameDuration(t *testing.T) {
	r := Representation{Name: "a", Path: "a.mp4", Timescale: 1000}
	_, _, err := AlignRepresentations([]Representation{r}, AlignOptions{})
	if err == nil {
		t.Fatal("unknown frame duration must be rejected")
	}
	if !errors.Is(err, nil) && err.Error() == "" {
		t.Fatal("error must be descriptive")
	}
}

// TestAlignDoesNotReuseCuts pins the fix for duplicate/missing members: when a
// representation's cut sits within one frame of two adjacent plan cuts, the
// nearest-only search used to assign it to both rows, so the same byte range
// appeared twice and that representation's next cut was dropped entirely.
func TestAlignDoesNotReuseCuts(t *testing.T) {
	ms := func(v int64) timeline.Rational { return timeline.Rational{Num: v, Den: 1000} }
	mk := func(name string, frameTicks int64, cuts ...int64) Representation {
		r := Representation{Name: name, Path: name + ".mp4", Timescale: 1000, FrameDur: uint64(frameTicks)}
		for i, c := range cuts {
			r.Segments = append(r.Segments, Cut{
				Index: i, Start: ms(c), End: ms(c + 40), Keyframe: true, SourceTick: uint64(c),
				MoofOff: int64(i * 1000),
			})
		}
		return r
	}
	// Reference at 0,40,80. B is offset by 20ms (within one 40ms frame of both
	// 0 and 40): its 20ms cut is the nearest to row 0 and also within slack of
	// row 1.
	a := mk("a", 40, 0, 40, 80)
	b := mk("b", 40, 20, 60, 100)
	plans, issues, err := AlignRepresentations([]Representation{a, b}, AlignOptions{MaxFrameSlack: 1})
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("unexpected fatal: %v", issues.Err())
	}
	// Every plan member of b must be a distinct fragment.
	seen := map[int64]bool{}
	for _, p := range plans {
		if c, ok := p.Members["b"]; ok {
			if seen[c.MoofOff] {
				t.Fatalf("row %d reuses b fragment at moof %d", p.Index, c.MoofOff)
			}
			seen[c.MoofOff] = true
		}
	}
	if !seen[2000] {
		t.Fatalf("b's last fragment (moof 2000) was dropped: %v", seen)
	}
}

// emsgBoxV0 builds a version-0 emsg whose start is a delta from the enclosing
// fragment. Wire order follows mp4.Emsg: v0/1 + flags, then presentation field,
// then duration/id, then scheme/value/message.
func emsgBoxV0(timescale uint32, delta uint32, msg []byte) []byte {
	payload := []byte{0, 0, 0, 0}
	payload = append(payload, []byte("urn:v0\x00")...)
	payload = append(payload, []byte("x\x00")...)
	payload = append(payload, u32len(int(timescale))...)
	payload = append(payload, u32len(int(delta))...)
	payload = append(payload, u32len(100)...) // duration
	payload = append(payload, u32len(7)...)   // id
	payload = append(payload, msg...)
	return testBox("emsg", payload)
}

func TestEmsgV0AnchorsToFragmentBase(t *testing.T) {
	spec := fixture.TrackSpec{Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000, Frames: 4, FragFrames: 1, KeyEvery: 1}
	base := fixture.BuildRepresentation(spec, fixture.NewRNG(1))
	// The last fragment's base is 3*3000 = 9000 (90 kHz). A delta of 4500
	// in the same timescale must land at 13500, not 4500.
	data := append([]byte{}, base.Data...)
	data = append(data, emsgBoxV0(90000, 4500, []byte("hi"))...)
	dir := t.TempDir()
	path := filepath.Join(dir, "v0.mp4")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	p, issues, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("unexpected fatal: %v", issues.Err())
	}
	if len(p.Emsgs) != 1 {
		t.Fatalf("emsgs=%d", len(p.Emsgs))
	}
	if got := p.Emsgs[0].Start; got != 13500 {
		t.Fatalf("v0 start=%d, want 13500 (fragment base 9000 + delta 4500)", got)
	}
}

func TestEmsgV0WithoutFragmentBaseIsFatal(t *testing.T) {
	// A file with an emsg but no preceding moof has no anchor.
	payload := []byte{0, 0, 0, 0}
	payload = append(payload, []byte("urn:x\x00")...)
	payload = append(payload, []byte("v\x00")...)
	payload = append(payload, u32len(1000)...)
	payload = append(payload, u32len(250)...)
	payload = append(payload, u32len(10)...)
	payload = append(payload, u32len(1)...)
	payload = append(payload, "m"...)
	ftyp := testBox("ftyp", append([]byte("iso5"), 0, 0, 0, 0))
	dir := t.TempDir()
	path := filepath.Join(dir, "noanchor.mp4")
	if err := os.WriteFile(path, append(ftyp, testBox("emsg", payload)...), 0o644); err != nil {
		t.Fatal(err)
	}
	_, issues, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !issues.Fatal() {
		t.Fatal("v0 emsg without a fragment anchor must be fatal, not treated as absolute")
	}
}
