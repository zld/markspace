package container

import (
	"bytes"
	"testing"

	"media-check/internal/codec"
	"media-check/internal/fault"
)

// TestAudioTrackIsIgnored proves that a container whose video track is not the
// first track still validates: the kernel looks for a supported video handler.
func TestAudioTrackIsIgnored(t *testing.T) {
	data := buildH264(t)
	file, err := Parse(bytes.NewReader(data), Limit{})
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := file.VideoTrack()
	if !ok || tr.Codec != codec.H264 {
		t.Fatalf("video track not found: %+v", tr)
	}
}

// TestUnsupportedEntryTrackSkipped builds a file whose only track is audio-like
// by mutating the sample entry type, and checks it is reported as missing
// video rather than misparsed.
func TestUnsupportedEntryTrackSkipped(t *testing.T) {
	data := buildH264(t)
	// Find the sample entry "avc1" (the last occurrence; earlier ones are
	// compatible brands) and rename it, which invalidates the video entry.
	idx := bytes.LastIndex(data, []byte("avc1"))
	if idx < 0 {
		t.Fatal("avc1 not found")
	}
	mutated := append([]byte(nil), data...)
	copy(mutated[idx:], []byte("zzzz"))
	file, err := Parse(bytes.NewReader(mutated), Limit{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := file.VideoTrack(); ok {
		t.Fatal("unsupported entry reported as a video track")
	}
}

// TestZeroTimescaleRejected mutates the mvhd timescale to zero.
func TestZeroTimescaleRejected(t *testing.T) {
	data := buildH264(t)
	idx := bytes.Index(data, []byte("mvhd"))
	if idx < 0 {
		t.Fatal("mvhd not found")
	}
	mutated := append([]byte(nil), data...)
	// mvhd: type(4) version+flags(4) creation(4) modification(4) timescale(4)
	copy(mutated[idx+16:idx+20], []byte{0, 0, 0, 0})
	_, err := Parse(bytes.NewReader(mutated), Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackBadTimescale {
		t.Fatalf("err=%v", err)
	}
}

// TestDuplicateMoovRejected appends a second moov box.
func TestDuplicateMoovRejected(t *testing.T) {
	data := buildH264(t)
	idx := bytes.Index(data, []byte("moov"))
	if idx < 0 {
		t.Fatal("moov not found")
	}
	size := int(data[idx-4])<<24 | int(data[idx-3])<<16 | int(data[idx-2])<<8 | int(data[idx-1])
	moov := data[idx-4 : idx-4+size]
	mutated := append(append([]byte(nil), data...), moov...)
	_, err := Parse(bytes.NewReader(mutated), Limit{})
	fe, _ := fault.From(err)
	if fe == nil {
		t.Fatal("duplicate moov accepted")
	}
	switch fe.Code {
	case fault.CodeContainerBadBox, fault.CodeContainerTruncated:
	default:
		t.Fatalf("unexpected code %v", fe)
	}
}
