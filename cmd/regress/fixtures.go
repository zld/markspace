package main

import (
	"os"
	"path/filepath"

	"mediarepair/internal/fixture"
)

// generateFixtures writes the three synthetic sample sets:
//   - valid.m3u8: two continuous TS segments
//   - boundary.mpd: two representations with a forward jump plus a
//     wrapping 32-bit RTP reference clock (ref.rtp)
//   - truncated.m3u8: references a truncated TS segment
func generateFixtures(dir string) error {
	w := func(name string, data []byte) error {
		return os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}

	// valid.m3u8
	seg0 := fixture.MarshalTS([]fixture.TSSample{{PTS: 90000, DTS: 90000}, {PTS: 93600, DTS: 93600}, {PTS: 97200, DTS: 97200}})
	seg1 := fixture.MarshalTS([]fixture.TSSample{{PTS: 100800, DTS: 100800}, {PTS: 104400, DTS: 104400}, {PTS: 108000, DTS: 108000}})
	if err := w("valid-seg0.ts", seg0); err != nil {
		return err
	}
	if err := w("valid-seg1.ts", seg1); err != nil {
		return err
	}
	if err := w("valid.m3u8", []byte("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:0.12,\nvalid-seg0.ts\n#EXTINF:0.12,\nvalid-seg1.ts\n")); err != nil {
		return err
	}

	// boundary.mpd
	for _, rep := range []string{"v1", "v2"} {
		s1, err := fixture.MarshalFMP4(fixture.FMP4Params{Timescale: 90000, TrackID: 1, Tfdt: 0, Durations: []uint32{45000, 45000}})
		if err != nil {
			return err
		}
		s2, err := fixture.MarshalFMP4(fixture.FMP4Params{Timescale: 90000, TrackID: 1, Tfdt: 900000, Durations: []uint32{45000, 45000}})
		if err != nil {
			return err
		}
		if err := w("boundary-"+rep+"-1.m4s", s1); err != nil {
			return err
		}
		if err := w("boundary-"+rep+"-2.m4s", s2); err != nil {
			return err
		}
	}
	ref, err := fixture.MarshalRTPRef([]uint32{0xfffffff0, 0x00000010, 0x00000030})
	if err != nil {
		return err
	}
	if err := w("ref.rtp", ref); err != nil {
		return err
	}
	if err := w("boundary.mpd", []byte(`<MPD type="static"><Period><AdaptationSet>
<Representation id="v1"><SegmentTemplate timescale="90000" media="boundary-$RepresentationID$-$Number$.m4s" startNumber="1">
<SegmentTimeline><S t="0" d="90000" r="1"/></SegmentTimeline></SegmentTemplate></Representation>
<Representation id="v2"><SegmentTemplate timescale="90000" media="boundary-$RepresentationID$-$Number$.m4s" startNumber="1">
<SegmentTimeline><S t="0" d="90000" r="1"/></SegmentTimeline></SegmentTemplate></Representation>
</AdaptationSet></Period></MPD>`)); err != nil {
		return err
	}

	// truncated.m3u8: segment cut mid-packet.
	full := fixture.MarshalTS([]fixture.TSSample{{PTS: 90000, DTS: 90000}, {PTS: 93600, DTS: 93600}})
	if err := w("truncated-seg0.ts", full[:len(full)-37]); err != nil {
		return err
	}
	return w("truncated.m3u8", []byte("#EXTM3U\n#EXTINF:0.08,\ntruncated-seg0.ts\n"))
}
