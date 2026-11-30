package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"

	"media-check/internal/codec"
	"media-check/internal/container"
	"media-check/internal/fault"
)

// writeContainer builds a single-video-track MP4 from a raw elementary stream
// using the kernel's own container writer. Samples are cut at keyframe
// boundaries of the raw stream, so sample boundaries and stream unit
// boundaries are intentionally different granularities, which is the
// correspondence the pipeline trains on real files.
func writeContainer(c Codec, rawPath, outPath string) error {
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		return fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err, "read raw")
	}
	kind := codec.H264
	switch c {
	case H265:
		kind = codec.H265
	case AV1:
		kind = codec.AV1
	}
	st, err := codec.Parse(raw, kind, codec.Limit{})
	if err != nil {
		return err
	}
	spec := container.BuildSpec{
		Codec: kind, Timescale: 10240, Width: 96, Height: 54,
		NALLength: 4, SampleDelta: 1024,
	}
	if kind == codec.AV1 {
		spec.NALLength = 0
		spec.ConfigBox = "av1C"
		spec.Config = av1Config(st)
	}
	var keyUnits []int
	for _, u := range st.Units {
		if u.Keyframe {
			keyUnits = append(keyUnits, u.Index)
		}
	}
	if len(keyUnits) == 0 {
		return fault.New(fault.CodeStreamBadHeader, 0, "raw stream has no keyframes")
	}
	// Sample 0 starts at unit 0 (parameter sets plus the first keyframe) so the
	// sample is independently decodable; later samples start on keyframes.
	mkSample := func(from, to int) ([]byte, error) {
		start := st.Units[from].Offset
		end := st.Units[to].End()
		units, err := splitSampleUnits(raw[start:end], kind)
		if err != nil {
			return nil, err
		}
		if kind == codec.AV1 {
			return append([]byte(nil), raw[start:end]...), nil
		}
		var buf bytes.Buffer
		for _, nal := range units {
			var lenBuf [4]byte
			binary.BigEndian.PutUint32(lenBuf[:], uint32(len(nal)))
			buf.Write(lenBuf[:])
			buf.Write(nal)
		}
		return buf.Bytes(), nil
	}
	// Parameter sets for the config box.
	switch kind {
	case codec.H264:
		spec.ConfigBox = "avcC"
		spec.Config = avcConfig(st, raw)
	case codec.H265:
		spec.ConfigBox = "hvcC"
		spec.Config = hvcConfig(st, raw)
	}
	if _, err := os.Stat(outPath); err == nil {
		_ = os.Remove(outPath)
	}
	// One sample per coded picture. A sample starts immediately after the
	// previous picture, so parameter sets, SEI and access unit delimiters that
	// precede a keyframe travel with it. This keeps container sample counts in
	// step with raw-stream keyframe counts and makes each picture decodable
	// from a keyframe cut.
	var cuts []int
	if kind == codec.AV1 {
		// AV1 temporal units are delimited by temporal delimiter OBUs and fall
		// back to shown frame OBUs when a delimiter is absent.
		cuts = []int{0}
		for i := 1; i < len(st.Units); i++ {
			if st.Units[i].Code == 2 { // temporal delimiter
				cuts = append(cuts, i)
			}
		}
		if len(cuts) < 2 {
			cuts = []int{0}
			for i := 1; i < len(st.Units); i++ {
				if st.Units[i-1].Type == codec.UnitKeyframe || st.Units[i-1].Type == codec.UnitDelta {
					cuts = append(cuts, i)
				}
			}
		}
	} else {
		cuts = []int{0}
		for i := 1; i < len(st.Units); i++ {
			if st.Units[i-1].Type == codec.UnitKeyframe || st.Units[i-1].Type == codec.UnitDelta {
				cuts = append(cuts, i)
			}
		}
	}
	var samples [][]byte
	var keys []bool
	for i, from := range cuts {
		to := len(st.Units) - 1
		if i+1 < len(cuts) {
			to = cuts[i+1] - 1
		}
		s, err := mkSample(from, to)
		if err != nil {
			return err
		}
		samples = append(samples, s)
		key := false
		for ui := from; ui <= to; ui++ {
			if st.Units[ui].Keyframe {
				key = true
				break
			}
		}
		keys = append(keys, key)
	}
	spec.Samples = samples
	spec.KeySample = keys
	data, err := container.Build(spec)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err, "write container")
	}
	return nil
}

// splitSampleUnits splits a byte range into NAL payloads without start codes
// by reusing the stream parser, which handles three- and four-byte codes.
func splitSampleUnits(b []byte, kind codec.Kind) ([][]byte, error) {
	// AV1 fragments are length-delimited OBUs already; they are used verbatim.
	if kind == codec.AV1 {
		return [][]byte{append([]byte(nil), b...)}, nil
	}
	st, err := codec.Parse(b, kind, codec.Limit{})
	if err != nil {
		return nil, err
	}
	out := make([][]byte, 0, len(st.Units))
	for _, u := range st.Units {
		payload := b[u.Offset+u.HeaderSize : u.End()]
		// A four-byte start code's trailing zero is not part of the NAL.
		for len(payload) > 0 && payload[len(payload)-1] == 0 && u.HeaderSize == 4 {
			break
		}
		out = append(out, append([]byte(nil), payload...))
	}
	return out, nil
}

// splitAnnexBUnits returns NAL payloads with start codes stripped.
func splitAnnexBUnits(b []byte) [][]byte {
	var out [][]byte
	i := 0
	for i+3 <= len(b) {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			start := i + 3
			j := start
			for j+3 <= len(b) && !(b[j] == 0 && b[j+1] == 0 && b[j+2] == 1) {
				j++
			}
			end := j
			if end > start && b[end-1] == 0 && j+3 <= len(b) {
				end--
			}
			if end > start {
				out = append(out, b[start:end])
			}
			i = j
			continue
		}
		i++
	}
	return out
}

func avcConfig(st *codec.Stream, raw []byte) []byte {
	var sps, pps [][]byte
	for _, u := range st.Units {
		switch {
		case u.Code == 7:
			sps = append(sps, raw[u.Offset+u.HeaderSize:u.End()])
		case u.Code == 8:
			pps = append(pps, raw[u.Offset+u.HeaderSize:u.End()])
		}
	}
	buf := []byte{0x01, 0x42, 0x00, 0x1e, 0xff, 0xe0 | byte(len(sps))}
	for _, s := range sps {
		buf = append(buf, byte(len(s)>>8), byte(len(s)))
		buf = append(buf, s...)
	}
	buf = append(buf, byte(len(pps)))
	for _, p := range pps {
		buf = append(buf, byte(len(p)>>8), byte(len(p)))
		buf = append(buf, p...)
	}
	if len(sps) > 0 && len(sps[0]) >= 4 {
		buf[1] = sps[0][1]
		buf[2] = sps[0][2]
		buf[3] = sps[0][3]
	}
	return buf
}

func hvcConfig(st *codec.Stream, raw []byte) []byte {
	var vps, sps, pps []byte
	for _, u := range st.Units {
		payload := raw[u.Offset+u.HeaderSize : u.End()]
		switch u.Code {
		case 32:
			vps = payload
		case 33:
			sps = payload
		case 34:
			pps = payload
		}
	}
	var arrays [][2]any // type, bytes
	for _, a := range [][2]any{{32, vps}, {33, sps}, {34, pps}} {
		if len(a[1].([]byte)) > 0 {
			arrays = append(arrays, a)
		}
	}
	buf := []byte{
		0x01,                   // configurationVersion
		0x01,                   // profile_space=0, tier=0, profile_idc=1
		0x60, 0x00, 0x00, 0x00, // general_profile_compatibility_flags
		0x90, 0x00, 0x00, 0x00, 0x00, 0x00, // constraint indicator flags
		0x78,       // general_level_idc (120 = level 4.0)
		0xf0, 0x00, // min_spatial_segmentation_idc
		0xfc,       // parallelismType
		0xfd,       // chromaFormat 4:2:0
		0xf8,       // bitDepthLumaMinus8
		0xf8,       // bitDepthChromaMinus8
		0x00, 0x00, // avgFrameRate
		0x0f, // numTemporalLayers=1, lengthSizeMinusOne=3
		byte(len(arrays)),
	}
	for _, a := range arrays {
		typ := byte(a[0].(int))
		nal := a[1].([]byte)
		buf = append(buf, 0x80|typ, 0x00, 0x01, byte(len(nal)>>8), byte(len(nal)))
		buf = append(buf, nal...)
	}
	return buf
}

// av1Config builds an av1C payload from the stream's sequence header.
func av1Config(st *codec.Stream) []byte {
	// The marker/version byte is fixed by the spec; the config OBUs are the
	// sequence header the stream already carries.
	buf := []byte{0x81, 0x00, 0x00, 0x00}
	if len(st.SeqHeader) > 0 {
		buf = append(buf, st.SeqHeader...)
	}
	return buf
}

// losslessWAV writes a 16-bit PCM WAV holding a fixed 440 Hz tone. It is a
// standard-library-only stand-in for the audio track so loudness is measured
// on real samples.
func losslessWAV(seconds float64, rate int) []byte {
	n := int(seconds * float64(rate))
	buf := new(bytes.Buffer)
	buf.WriteString("RIFF")
	dataLen := n * 2
	binary.Write(buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	buf.Write([]byte{16, 0, 0, 0}) // fmt chunk size
	binary.Write(buf, binary.LittleEndian, uint16(1))
	binary.Write(buf, binary.LittleEndian, uint16(1))
	binary.Write(buf, binary.LittleEndian, uint32(rate))
	binary.Write(buf, binary.LittleEndian, uint32(rate*2))
	binary.Write(buf, binary.LittleEndian, uint16(2))
	binary.Write(buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(buf, binary.LittleEndian, uint32(dataLen))
	for i := 0; i < n; i++ {
		v := math.Sin(2 * math.Pi * 440 * float64(i) / float64(rate))
		binary.Write(buf, binary.LittleEndian, int16(v*0.25*math.MaxInt16))
	}
	return buf.Bytes()
}

var _ = fmt.Sprintf
