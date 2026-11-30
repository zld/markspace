package ingest

import (
	"encoding/binary"
	"testing"
)

func klv(key [16]byte, payload []byte) []byte {
	out := append([]byte{}, key[:]...)
	out = append(out, EncodeBER(int64(len(payload)))...)
	return append(out, payload...)
}

func buildMXFItem(id uint32, tick uint64, dur uint64, n uint32) []byte {
	p := append(beU32(id), beU64(tick)...)
	p = append(p, beU64(dur)...)
	p = append(p, beU32(n)...)
	return klv(KeyMXFItem, p)
}

func TestParseMXFHappyPath(t *testing.T) {
	var data []byte
	hdr := append(beU32(48000), beU64(7)...)
	data = append(data, klv(KeyMXFHeader, hdr)...)
	trk := append(beU32(1920), beU32(1080)...)
	data = append(data, klv(KeyMXFTrack, trk)...)
	data = append(data, klv(KeyMXFTransform, beU32(90))...)
	crop := []int32{10, 20, 110, 220}
	cb := make([]byte, 16)
	for i, v := range crop {
		binary.BigEndian.PutUint32(cb[i*4:], uint32(v))
	}
	data = append(data, klv(KeyMXFCrop, cb)...)
	col := []byte{0, 9, 0, 16, 0, 9, 1}
	data = append(data, klv(KeyMXFColor, col)...)
	data = append(data, buildMXFItem(1, 100, 50, 20)...)
	data = append(data, buildMXFItem(2, 200, 50, 24)...)

	res, err := ParseMXF(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Damage) != 0 {
		t.Fatalf("unexpected damage: %v", res.Damage)
	}
	if res.Meta.Timescale != 48000 || res.Meta.EpochTick != 7 {
		t.Fatalf("header parsed wrong: %+v", res.Meta)
	}
	if len(res.Items) != 2 || res.Items[0].ItemID != 1 || res.Items[0].Tick != 100 {
		t.Fatalf("items parsed wrong: %+v", res.Items)
	}
	if got := res.Meta.Transforms[0].Degrees; got != 90 {
		t.Fatalf("rotation = %d", got)
	}
	c := res.Meta.Crops[0]
	if c.X != 10 || c.Y != 20 || c.Width != 100 || c.Height != 200 {
		t.Fatalf("crop normalized wrong: %+v", c)
	}
	if res.Meta.Colors[0].Primaries != 9 || !res.Meta.Colors[0].FullRange {
		t.Fatalf("color parsed wrong: %+v", res.Meta.Colors[0])
	}
}

func TestParseMXFBadBERRecovers(t *testing.T) {
	var data []byte
	good := buildMXFItem(1, 100, 50, 20)
	// Garbage 8 bytes (no prefix), then a valid triplet: parser must resync.
	garbage := []byte{0xde, 0xad, 0xbe, 0xef, 0x00, 0x11, 0x22, 0x33}
	after := buildMXFItem(2, 200, 50, 24)
	data = append(data, good...)
	data = append(data, garbage...)
	data = append(data, after...)

	res, err := ParseMXF(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 || res.Items[1].ItemID != 2 {
		t.Fatalf("recovery failed, items: %+v", res.Items)
	}
	if len(res.Damage) != 1 || res.Damage[0].Code != CodeResync {
		t.Fatalf("want one resync damage, got %+v", res.Damage)
	}
	if res.Damage[0].Offset != int64(len(good)) {
		t.Fatalf("damage offset = %d want %d", res.Damage[0].Offset, len(good))
	}
}

func TestParseMXFTruncatedTriplet(t *testing.T) {
	good := buildMXFItem(1, 100, 50, 20)
	// Header claims 24 value bytes but only 4 follow.
	bad := append(KeyMXFItem[:], EncodeBER(24)...)
	bad = append(bad, 1, 2, 3, 4)
	res, err := ParseMXF(append(good, bad...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("good item must survive, got %d", len(res.Items))
	}
	if len(res.Damage) != 1 || res.Damage[0].Code != CodeTruncated {
		t.Fatalf("want truncated damage, got %+v", res.Damage)
	}
}

func TestParseMXFLengthOutOfRange(t *testing.T) {
	bad := append(KeyMXFItem[:], EncodeBER(MaxKLVLength+1)...)
	res, err := ParseMXF(bad)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Damage) == 0 || res.Damage[0].Code != CodeLengthOutOfRange {
		t.Fatalf("want length damage, got %+v", res.Damage)
	}
}

func TestParseMXFNoZeroByteResync(t *testing.T) {
	// An overlong triplet immediately followed by a valid key: recovery lands
	// directly on the next key boundary, so no RESYNC_SKIP should be emitted.
	bad := append(KeyMXFItem[:], EncodeBER(MaxKLVLength+1)...)
	after := buildMXFItem(7, 300, 50, 26)
	res, err := ParseMXF(append(bad, after...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ItemID != 7 {
		t.Fatalf("recovery failed: %+v", res.Items)
	}
	for _, d := range res.Damage {
		if d.Code == CodeResync {
			t.Fatalf("zero-byte resync should not be recorded: %+v", d)
		}
	}
}

func TestDecodeBERRoundTrip(t *testing.T) {
	for _, v := range []int64{0, 1, 0x7f, 0x80, 0xff, 0x100, 0xffff, 1 << 20} {
		enc := EncodeBER(v)
		got, n, err := decodeBER(enc)
		if err != nil || got != v || n != len(enc) {
			t.Fatalf("BER round trip %d: got %d n %d err %v", v, got, n, err)
		}
	}
	if _, _, err := decodeBER([]byte{0x80}); err == nil {
		t.Fatal("indefinite BER must error")
	}
	if _, _, err := decodeBER([]byte{0xff}); err == nil {
		t.Fatal("reserved BER must error")
	}
}

func TestNormalizeRotation(t *testing.T) {
	cases := map[int32]int32{-90: 270, 360: 0, 450: 90, 95: 90}
	for raw, want := range cases {
		if got := normalizeRotation(raw); got != want {
			t.Fatalf("rotation %d -> %d want %d", raw, got, want)
		}
	}
}
