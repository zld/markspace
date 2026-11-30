package fixture

import (
	"mediapipeline/internal/model"
	mp4f "mediapipeline/internal/mp4"
	"mediapipeline/internal/mxf"
)

// buildMP4 synthesizes container bytes per scenario. The damaged case embeds
// an out-of-bounds crop and conflicting colour declarations so the metadata
// resolver surfaces its stable error codes; the byte stream itself stays
// well-formed so parsing succeeds and resolution reports the failure.
func buildMP4(sc Scenario, truncate bool) []byte {
	tracks := []mp4f.TrakSpec{
		{
			ID: 1, Timescale: 24000, Duration: 96000, Width: 1920, Height: 1080,
			Rotation: 90,
			Colors:   [][4]any{{1, 2, 6, false}},
		},
		{ID: 2, Timescale: 48000, Duration: 192000, Audio: true},
	}
	v := &tracks[0]
	switch sc {
	case Damaged:
		// Crop extends beyond the 1920-wide source frame.
		c := [4]uint32{1800, 0, 640, 360}
		v.Crop = &c
		// Two disagreeing nclx declarations force an unresolved colour.
		v.Colors = [][4]any{{1, 2, 6, false}, {9, 16, 9, false}}
	default:
		c := [4]uint32{10, 20, 640, 360}
		v.Crop = &c
	}
	buf := mp4f.BuildFile(tracks)
	if truncate {
		// A separately requested truncation cuts the last box short.
		buf = buf[:len(buf)-12]
	}
	return buf
}

// buildMXF synthesizes an MXF KLV byte stream. The damaged case ends with a
// triplet whose declared length exceeds the remaining bytes.
func buildMXF(sc Scenario) []byte {
	var buf []byte
	buf = append(buf, mxf.EncodeTriplet(mxf.KeyTrackID(), []byte("V"))...)
	buf = append(buf, mxf.EncodeTriplet(mxf.KeyKind(), []byte(model.KindVideo))...)
	buf = append(buf, mxf.EncodeTriplet(mxf.KeyTimescale(), mxf.Encode32(25))...)
	buf = append(buf, mxf.EncodeTriplet(mxf.KeyDuration(), mxf.Encode64(100))...)
	buf = append(buf, mxf.EncodeTriplet(mxf.KeyRotation(), mxf.Encode32(180))...)
	if sc == Damaged {
		// Declare a 16-byte crop payload but provide only 6.
		buf = append(buf, mxf.EncodeTriplet(mxf.KeyCrop(), make([]byte, 16))...)
		buf = buf[:len(buf)-10]
		return buf
	}
	crop := append(append(append(mxf.Encode32(0), mxf.Encode32(0)...),
		mxf.Encode32(640)...), mxf.Encode32(360)...)
	buf = append(buf, mxf.EncodeTriplet(mxf.KeyCrop(), crop)...)
	return buf
}

// Build assembles the full deterministic spec for one scenario.
func (g *Generator) Build(seed int64, sc Scenario) *Spec {
	spec := &Spec{
		Seed:      seed,
		Scenario:  sc,
		Cutpoints: 4,
		MP4:       buildMP4(sc, false),
		MXF:       buildMXF(sc),
	}
	spec.Streams = []RTPStream{
		g.genStream("high", 1000, sc),
		g.genStream("low", 2000, sc),
	}
	return spec
}
