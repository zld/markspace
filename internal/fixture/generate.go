// Package fixture generates the deterministic local HLS/DASH + fMP4 + RTP
// sample workspace used by the demo command and the end-to-end tests.
// Everything is derived from an integer seed so two runs with the same
// seed produce byte-identical inputs.
package fixture

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"mediad/internal/media"
)

// Layout describes a generated workspace.
type Layout struct {
	Root           string
	ManifestHLS    string
	ManifestDASH   string
	SegmentPaths   []string
	RTPCapturePath string
	Segments       int
	Timescale      uint32
	SamplesPerSeg  uint32
	TargetBps      int
}

// Spec controls generation.
type Spec struct {
	Root          string
	Seed          int64
	Segments      int
	Timescale     uint32
	SampleDur     uint32 // timescale units per sample
	SamplesPerSeg uint32
	SampleBytes   uint32
	TargetBps     int
	// Case injects one named corruption: "", "truncated-box",
	// "time-regress", "partial-manifest", "duplicate-rtp".
	Case string
}

// Generate writes the full workspace and returns its layout.
func Generate(spec Spec) (*Layout, error) {
	if spec.Segments <= 0 {
		spec.Segments = 4
	}
	if spec.Timescale == 0 {
		spec.Timescale = 1000
	}
	if spec.SampleDur == 0 {
		spec.SampleDur = 1000
	}
	if spec.SamplesPerSeg == 0 {
		spec.SamplesPerSeg = 25
	}
	if spec.SampleBytes == 0 {
		// 25 samples x 100000 B = 2.5 MB over 25 s = 800 kbps exactly.
		spec.SampleBytes = 100000
	}
	if spec.TargetBps == 0 {
		spec.TargetBps = 800_000
	}
	mediaDir := filepath.Join(spec.Root, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		return nil, err
	}
	lay := &Layout{
		Root: spec.Root, ManifestHLS: filepath.Join(spec.Root, "master.m3u8"),
		ManifestDASH: filepath.Join(spec.Root, "master.mpd"),
		Timescale:    spec.Timescale, SamplesPerSeg: spec.SamplesPerSeg,
		TargetBps: spec.TargetBps, Segments: spec.Segments,
	}

	for i := 0; i < spec.Segments; i++ {
		seq := uint32(i + 1)
		baseTime := uint64(i) * uint64(spec.SampleDur) * uint64(spec.SamplesPerSeg)
		sizes := make([]uint32, spec.SamplesPerSeg)
		for j := range sizes {
			// Deterministic +/-2% size jitter keyed by seed/segment/sample.
			sizes[j] = spec.SampleBytes + uint32(int64(spec.Seed)%3) - 1
		}
		data, err := media.WriteFMp4Segment(media.FragmentSpec{
			SequenceNumber: seq,
			BaseDecodeTime: baseTime,
			Timescale:      spec.Timescale,
			SampleDuration: spec.SampleDur,
			SampleSizes:    sizes,
		})
		if err != nil {
			return nil, err
		}
		name := fmt.Sprintf("seg-%d.m4s", i+1)
		path := filepath.Join(mediaDir, name)
		if spec.Case == "truncated-box" && i == spec.Segments-1 {
			data = media.TruncateBox(data, 20)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return nil, err
		}
		lay.SegmentPaths = append(lay.SegmentPaths, path)
	}

	if err := writeRTP(lay, spec); err != nil {
		return nil, err
	}
	if err := writeHLS(lay, spec); err != nil {
		return nil, err
	}
	if err := writeDASH(lay, spec); err != nil {
		return nil, err
	}
	return lay, nil
}

func writeRTP(lay *Layout, spec Spec) error {
	pkts := make([]*rtp.Packet, 0, spec.Segments*3)
	var seq uint16 = 1000
	ts := uint32(0)
	for i := 0; i < spec.Segments; i++ {
		for j := 0; j < 3; j++ {
			pkts = append(pkts, &rtp.Packet{
				Header: rtp.Header{
					Version: 2, PayloadType: 96,
					SequenceNumber: seq, Timestamp: ts, SSRC: 7,
					Marker: j == 2,
				},
				Payload: []byte{byte(i), byte(j), byte(spec.Seed % 251)},
			})
			seq++
			ts += 3000
		}
	}
	if spec.Case == "duplicate-rtp" {
		pkts[len(pkts)-1].SequenceNumber = pkts[len(pkts)-2].SequenceNumber
	}
	data, err := media.WriteRTPCapture(90000, pkts)
	if err != nil {
		return err
	}
	lay.RTPCapturePath = filepath.Join(spec.Root, "capture.rtp")
	return os.WriteFile(lay.RTPCapturePath, data, 0o644)
}

func writeHLS(lay *Layout, spec Spec) error {
	durSec := float64(spec.SampleDur*spec.SamplesPerSeg) / float64(spec.Timescale)
	b := []byte("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:25\n#EXT-X-MEDIA-SEQUENCE:1\n")
	count := spec.Segments
	if spec.Case == "partial-manifest" {
		count-- // manifest references one fewer segment than exist on disk
	}
	for i := 0; i < count; i++ {
		if i > 0 && i%2 == 0 {
			b = append(b, "#EXT-X-DISCONTINUITY\n"...)
		}
		// Time regression: at the last entry redeclare an already-used
		// media sequence number so the monotonic check fires.
		if spec.Case == "time-regress" && i == count-1 {
			b = append(b, fmt.Sprintf("#EXT-X-MEDIA-SEQUENCE:%d\n", i)...)
		}
		b = append(b, fmt.Sprintf("#EXTINF:%.3f,\nmedia/seg-%d.m4s\n", durSec, i+1)...)
	}
	b = append(b, "#EXT-X-ENDLIST\n"...)
	return os.WriteFile(lay.ManifestHLS, b, 0o644)
}

func writeDASH(lay *Layout, spec Spec) error {
	durUnits := int(spec.SampleDur * spec.SamplesPerSeg)
	count := spec.Segments
	if spec.Case == "partial-manifest" {
		count--
	}
	b := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
 <Period id="0">
  <AdaptationSet contentType="video">
   <Representation id="video-800" bandwidth="`)
	b = append(b, fmt.Appendf(nil, "%d", spec.TargetBps)...)
	b = append(b, []byte(`">
    <SegmentTemplate timescale="`)...)
	b = append(b, fmt.Appendf(nil, "%d", spec.Timescale)...)
	b = append(b, []byte(`" startNumber="1" media="media/seg-$Number$.m4s">
     <SegmentTimeline>`+"\n")...)
	for i := 0; i < count; i++ {
		t := i * durUnits
		if spec.Case == "time-regress" && i == count-1 {
			t = (i - 1) * durUnits // explicit backwards t attribute
		}
		b = append(b, fmt.Appendf(nil, `      <S t="%d" d="%d"/>`+"\n", t, durUnits)...)
	}
	b = append(b, `     </SegmentTimeline>
    </SegmentTemplate>
   </Representation>
  </AdaptationSet>
 </Period>
</MPD>`+"\n"...)
	return os.WriteFile(lay.ManifestDASH, b, 0o644)
}
