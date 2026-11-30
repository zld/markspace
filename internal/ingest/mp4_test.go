package ingest

import (
	"encoding/binary"
	"testing"
)

func mdhdBox(timescale uint32) []byte {
	body := make([]byte, 24)                           // version/flags + 5 u32 + language + predefined
	binary.BigEndian.PutUint32(body[12:16], timescale) // timescale
	binary.BigEndian.PutUint32(body[16:20], 1000)      // duration
	body[20] = 0x55
	body[21] = 0xc4 // language 'und'
	return WriteBox("mdhd", body)
}

func tkhdBox(matrix [9]int32, w, h uint32) []byte {
	body := make([]byte, 84)
	binary.BigEndian.PutUint32(body[12:16], 1) // track id
	for i, v := range matrix {
		binary.BigEndian.PutUint32(body[40+i*4:], uint32(v))
	}
	binary.BigEndian.PutUint32(body[76:80], w)
	binary.BigEndian.PutUint32(body[80:84], h)
	return WriteBox("tkhd", body)
}

func colrBox(cp, tc, mc uint16, full bool) []byte {
	body := []byte{'n', 'c', 'l', 'x'}
	buf := make([]byte, 7)
	binary.BigEndian.PutUint16(buf[0:2], cp)
	binary.BigEndian.PutUint16(buf[2:4], tc)
	binary.BigEndian.PutUint16(buf[4:6], mc)
	if full {
		buf[6] = 0x80
	}
	return WriteBox("colr", append(body, buf...))
}

func mtimBox(id uint32, tick, dur uint64, n uint32) []byte {
	p := append(beU32(id), beU64(tick)...)
	p = append(p, beU64(dur)...)
	p = append(p, beU32(n)...)
	return WriteBox("mtim", p)
}

func sampleMP4() []byte {
	identity := [9]int32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}
	trak := WriteBox("trak",
		tkhdBox(identity, 1920<<16, 1080<<16))
	mdia := WriteBox("mdia",
		WriteBox("mdia", []byte{}), // nested container test (ignored unknown)
		mdhdBox(90000),
		trak)
	moov := WriteBox("moov", mdia, colrBox(9, 16, 9, false),
		WriteBox("udta", mtimBox(1, 9000, 3000, 18), mtimBox(2, 18000, 3000, 22)))
	return append(WriteBox("ftyp", []byte("isom")), moov...)
}

func TestParseMP4HappyPath(t *testing.T) {
	res, err := ParseMP4(sampleMP4())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Damage) != 0 {
		t.Fatalf("unexpected damage: %v", res.Damage)
	}
	if res.Meta.Timescale != 90000 {
		t.Fatalf("timescale = %d", res.Meta.Timescale)
	}
	if res.Meta.Width != 1920 || res.Meta.Height != 1080 {
		t.Fatalf("dimensions = %dx%d", res.Meta.Width, res.Meta.Height)
	}
	if len(res.Items) != 2 || res.Items[0].ItemID != 1 || res.Items[0].Tick != 9000 {
		t.Fatalf("items wrong: %+v", res.Items)
	}
	if res.Items[0].Source != SourceMP4 || res.Items[0].Offset <= 0 {
		t.Fatalf("source/offset not retained: %+v", res.Items[0])
	}
	if res.Meta.Colors[0].Primaries != 9 || res.Meta.Colors[0].Source != SourceMP4 {
		t.Fatalf("colr wrong: %+v", res.Meta.Colors)
	}
}

func TestParseMP4Rotation90(t *testing.T) {
	m := [9]int32{0, 0x10000, 0, -0x10000, 0, 0, 0, 0, 0x40000000}
	res, err := ParseMP4(WriteBox("moov", WriteBox("trak", tkhdBox(m, 100<<16, 200<<16))))
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Meta.Transforms[0].Degrees; got != 90 {
		t.Fatalf("rotation = %d want 90", got)
	}
	if res.Meta.Transforms[0].Raw != 0x10000 {
		t.Fatalf("raw matrix coefficient not retained")
	}
}

func TestParseMP4ClapNormalization(t *testing.T) {
	m := identityMatrix()
	trak := WriteBox("trak", tkhdBox(m, 1920<<16, 1080<<16),
		WriteBox("clap", []byte{0, 0, 0, 10, 0, 0, 0, 20, 0, 0, 0, 200, 0, 0, 0, 100}))
	res, err := ParseMP4(WriteBox("moov", trak))
	if err != nil {
		t.Fatal(err)
	}
	c := res.Meta.Crops[0]
	if c.X != 10 || c.Y != 20 || c.Width != 190 || c.Height != 80 {
		t.Fatalf("clap normalized wrong: %+v", c)
	}
	if c.Raw[0] != 10 || c.Source != SourceMP4 {
		t.Fatalf("raw clap not retained: %+v", c)
	}
}

func TestParseMP4BadTypeResyncs(t *testing.T) {
	good := mtimBox(1, 9000, 3000, 18)
	// Box with non-printable type and a huge size, followed by a good box.
	bad := make([]byte, 12)
	binary.BigEndian.PutUint32(bad[0:4], 4096)
	copy(bad[4:8], []byte{0x00, 0x01, 0x02, 0x03})
	after := mtimBox(2, 18000, 3000, 22)
	stream := append(WriteBox("moov", good), bad...)
	stream = append(stream, after...)
	res, err := ParseMP4(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 || res.Items[1].ItemID != 2 {
		t.Fatalf("recovery failed: %+v damage %v", res.Items, res.Damage)
	}
	found := false
	for _, d := range res.Damage {
		if d.Code == CodeResync {
			found = true
		}
	}
	if !found {
		t.Fatalf("want resync damage, got %+v", res.Damage)
	}
}

func TestParseMP4TruncatedBox(t *testing.T) {
	good := WriteBox("moov", mtimBox(1, 9000, 3000, 18))
	bad := make([]byte, 8)
	binary.BigEndian.PutUint32(bad[0:4], 500) // claims 500 bytes
	copy(bad[4:8], "free")
	res, err := ParseMP4(append(good, bad...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("good item must survive: %+v", res.Items)
	}
	if len(res.Damage) == 0 || res.Damage[len(res.Damage)-1].Code != CodeTruncated {
		t.Fatalf("want truncation damage, got %+v", res.Damage)
	}
}

func TestParseMP4OversizedBox(t *testing.T) {
	bad := make([]byte, 8)
	binary.BigEndian.PutUint32(bad[0:4], uint32(MaxBoxLength+8))
	copy(bad[4:8], "free")
	bad = append(bad, make([]byte, 16)...)
	res, err := ParseMP4(bad)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range res.Damage {
		if d.Code == CodeLengthOutOfRange {
			found = true
		}
	}
	if !found {
		t.Fatalf("want length damage, got %+v", res.Damage)
	}
}

func identityMatrix() [9]int32 {
	return [9]int32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}
}
