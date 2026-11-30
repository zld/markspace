package index

import (
	"encoding/binary"
	"testing"

	"media-check/internal/codec"
	"media-check/internal/fault"
)

func fixtureStream() []byte {
	sc := []byte{0, 0, 0, 1}
	var b []byte
	b = append(b, sc...)
	b = append(b, 0x67, 0x42, 0x00, 0x1e) // SPS, offset 0
	b = append(b, sc...)
	b = append(b, 0x65, 0x88, 0x84, 0x21) // IDR at 8
	b = append(b, sc...)
	b = append(b, 0x41, 0x9a, 0x22, 0x11) // delta at 16
	b = append(b, sc...)
	b = append(b, 0x65, 0x88, 0x84, 0x22) // IDR at 24
	return b
}

func parse(t *testing.T) *codec.Stream {
	t.Helper()
	st, err := codec.Parse(fixtureStream(), codec.H264, codec.Limit{})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestBuildMatchesStream(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	if len(ix.Entries) != 2 {
		t.Fatalf("entries=%d", len(ix.Entries))
	}
	if ix.Entries[0].Offset != 8 || ix.Entries[1].Offset != 24 {
		t.Fatalf("entries=%+v", ix.Entries)
	}
	if err := Validate(ix, st); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTrip(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	decoded, err := Decode(Encode(ix))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.UnitCount != ix.UnitCount || len(decoded.Entries) != len(ix.Entries) {
		t.Fatalf("decoded=%+v", decoded)
	}
	if err := Validate(decoded, st); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeEmpty(t *testing.T) {
	_, err := Decode(nil)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexEmpty || fe.Offset != 0 {
		t.Fatalf("err=%v", err)
	}
}

func TestDecodeBadMagic(t *testing.T) {
	buf := Encode(Build(parse(t)))
	buf[0] = 'X'
	_, err := Decode(buf)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexBadHeader || fe.Offset != 0 {
		t.Fatalf("err=%v", err)
	}
}

func TestDecodeBadVersion(t *testing.T) {
	buf := Encode(Build(parse(t)))
	buf[4] = 9
	_, err := Decode(buf)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexBadHeader || fe.Offset != 4 {
		t.Fatalf("err=%v", err)
	}
}

func TestDecodeTruncated(t *testing.T) {
	buf := Encode(Build(parse(t)))
	_, err := Decode(buf[:len(buf)-4])
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexBadHeader {
		t.Fatalf("err=%v", err)
	}
	if fe.Offset != int64(len(buf)-4) {
		t.Fatalf("offset=%d want %d", fe.Offset, len(buf)-4)
	}
}

func TestDecodeTrailingBytes(t *testing.T) {
	buf := append(Encode(Build(parse(t))), 0, 0)
	_, err := Decode(buf)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexBadHeader || fe.Offset != int64(len(buf)-2) {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateOutOfRange(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.Entries[1].UnitIndex = 99
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexOutOfRange {
		t.Fatalf("err=%v", err)
	}
	if fe.Offset != HeaderSize+RecordSize {
		t.Fatalf("offset=%d want %d", fe.Offset, HeaderSize+RecordSize)
	}
}

func TestValidateOffsetPastStream(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.Entries[0].Size = uint64(st.Size)
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexOutOfRange || fe.Offset != HeaderSize+4 {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateNotKeyframe(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.Entries[0] = Entry{UnitIndex: 2, Offset: 16, Size: 8}
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexNotKeyframe || fe.Offset != HeaderSize {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateDuplicate(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.Entries[1] = ix.Entries[0]
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexDuplicate || fe.Offset != HeaderSize+RecordSize {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateNotMonotonic(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.Entries[0], ix.Entries[1] = ix.Entries[1], ix.Entries[0]
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexNotMonotonic || fe.Offset != HeaderSize+RecordSize {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateMissingKeyframe(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.Entries = ix.Entries[:1]
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexOutOfRange || fe.Offset != HeaderSize {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateCodecMismatch(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.Codec = codec.H265
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexBadHeader || fe.Offset != 5 {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateUnitCountMismatch(t *testing.T) {
	st := parse(t)
	ix := Build(st)
	ix.UnitCount++
	err := Validate(ix, st)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexBadHeader || fe.Offset != 6 {
		t.Fatalf("err=%v", err)
	}
}

func TestDecodeZeroEntries(t *testing.T) {
	buf := Encode(Index{Codec: codec.H264, UnitCount: 1})
	binary.BigEndian.PutUint32(buf[10:], 0)
	_, err := Decode(buf)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexEmpty || fe.Offset != 10 {
		t.Fatalf("err=%v", err)
	}
}
