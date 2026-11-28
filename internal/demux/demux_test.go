package demux

import (
	"testing"

	"mediacross/internal/fixture"
	"mediacross/internal/report"
)

func openBytes(t *testing.T, data []byte, format Format) (*Asset, error) {
	t.Helper()
	return OpenReaderAt(newBytesReaderAt(data), int64(len(data)), "src-test", format, DefaultOptions())
}

func TestMP4DemuxReadsAllTracksAndPreservesOffsets(t *testing.T) {
	data := fixture.MP4Normal()
	asset, err := openBytes(t, data, FormatMP4)
	if err != nil {
		t.Fatalf("demux: %v", err)
	}
	if len(asset.Tracks) != 3 {
		t.Fatalf("tracks = %d, want 3", len(asset.Tracks))
	}
	total := 0
	for _, tr := range asset.Tracks {
		total += len(tr.Samples)
		for i, s := range tr.Samples {
			if s.Index != i {
				t.Fatalf("track %d sample %d has index %d", tr.ID, i, s.Index)
			}
			if s.Offset < 0 || s.Offset+s.Size > int64(len(data)) {
				t.Fatalf("sample offset out of range: %+v", s)
			}
			payload, err := asset.ReadSample(tr, s)
			if err != nil {
				t.Fatalf("read sample: %v", err)
			}
			if int64(len(payload)) != s.Size {
				t.Fatalf("payload size = %d, table says %d", len(payload), s.Size)
			}
			if payload[0] != fixture.SampleMagic {
				t.Fatalf("payload does not carry the fixture magic: %x", payload[:4])
			}
		}
	}
	if total != 12 {
		t.Fatalf("total samples = %d, want 12", total)
	}
	// The moov is placed after mdat in the fixture; chunk offsets must point at
	// the absolute file position of the sample body.
	if got, want := asset.Tracks[0].Samples[0].Offset, int64(fixture.FirstSampleOffset); got != want {
		t.Fatalf("first sample offset = %d, want %d", got, want)
	}
}

func TestMP4EditListAndSparseSyncPreserved(t *testing.T) {
	asset, err := openBytes(t, fixture.MP4Normal(), FormatMP4)
	if err != nil {
		t.Fatal(err)
	}
	video := asset.TrackByID(1)
	if video == nil {
		t.Fatal("track 1 missing")
	}
	if len(video.Edits) != 1 || video.Edits[0].MediaTime != fixture.NormalMediaTime {
		t.Fatalf("edit list not preserved: %+v", video.Edits)
	}
	sync := 0
	for _, s := range video.Samples {
		if s.Sync {
			sync++
		}
	}
	if sync != 2 {
		t.Fatalf("video track 1 sync samples = %d, want 2", sync)
	}
	// Composition offsets from ctts must be applied.
	if video.Samples[0].PTS == video.Samples[0].DTS {
		t.Fatal("expected a non-zero composition offset on sample 0")
	}
}

func TestDemuxRejectsUnsupportedCodec(t *testing.T) {
	data := fixture.MP4UnsupportedCodec()
	_, err := openBytes(t, data, FormatMP4)
	f := report.AsFault(err)
	if f == nil || f.Class != report.ClassUnsupportedCodec {
		t.Fatalf("err = %v, want unsupported_codec", err)
	}
	if f.Source != "src-test" || f.Track == 0 {
		t.Fatalf("fault must locate source and track: %+v", f)
	}
}

func TestDemuxLocatesTruncatedInput(t *testing.T) {
	data := fixture.MP4Normal()
	cut := len(data) - 200
	_, err := openBytes(t, data[:cut], FormatMP4)
	f := report.AsFault(err)
	if f == nil {
		t.Fatalf("expected a fault, got %v", err)
	}
	var multi *report.Multi
	if report.AsMulti(err, &multi) {
		f = multi.Faults[0]
	}
	if f.Class != report.ClassTruncated {
		t.Fatalf("class = %v, want truncated_input (%v)", f.Class, err)
	}
	if f.Offset.Value <= 0 {
		t.Fatalf("fault must carry a non-zero offset: %+v", f)
	}
}

func TestDemuxUnknownTrackHandler(t *testing.T) {
	_, err := openBytes(t, fixture.MP4UnknownTrack(), FormatMP4)
	f := report.AsFault(err)
	if f == nil || (f.Class != report.ClassUnknownTrack && f.Class != report.ClassSampleTable) {
		t.Fatalf("err = %v", err)
	}
}

func TestTSDemux(t *testing.T) {
	data := fixture.TSNormal()
	asset, err := openBytes(t, data, FormatTS)
	if err != nil {
		t.Fatalf("ts demux: %v", err)
	}
	if len(asset.Tracks) != 2 {
		t.Fatalf("tracks = %d, want 2", len(asset.Tracks))
	}
	for _, tr := range asset.Tracks {
		if len(tr.Samples) == 0 {
			t.Fatalf("track %d has no samples", tr.ID)
		}
		if tr.Timescale != 90000 {
			t.Fatalf("track timescale = %d", tr.Timescale)
		}
	}
}

func TestTSDemuxReportsCorruptPacketOffset(t *testing.T) {
	data := fixture.TSCorrupt()
	_, err := openBytes(t, data, FormatTS)
	if err == nil {
		t.Fatal("expected a fault")
	}
	var multi *report.Multi
	if !report.AsMulti(err, &multi) {
		t.Fatalf("expected multi-fault, got %v", err)
	}
	found := false
	for _, f := range multi.Faults {
		if f.Class == report.ClassCorruptPacket && f.Offset.Value%188 == 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("no packet-aligned corrupt fault in %v", multi.Faults)
	}
}

func TestRTPTimestampsValidatedAndWrapped(t *testing.T) {
	data := fixture.RTPWrapped()
	asset, err := openBytes(t, data, FormatRTPTS)
	if err != nil {
		t.Fatalf("rtp demux: %v", err)
	}
	if len(asset.Tracks) != 1 {
		t.Fatalf("tracks = %d", len(asset.Tracks))
	}
	tr := asset.Tracks[0]
	last := int64(-1)
	for _, s := range tr.Samples {
		if s.PTS <= last {
			t.Fatalf("timestamps not expanded: %d after %d", s.PTS, last)
		}
		last = s.PTS
	}
}

func TestRTPCorruptPacketIsLocated(t *testing.T) {
	data := fixture.RTPCorrupt()
	_, err := openBytes(t, data, FormatRTPTS)
	f := report.AsFault(err)
	if f == nil || f.Class != report.ClassCorruptPacket {
		t.Fatalf("err = %v", err)
	}
}
