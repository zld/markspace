package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"

	"github.com/abema/go-mp4"

	"avpipe/internal/model"
)

// boxBytes prepends an ISO-BMFF box header to an already-marshalled payload.
func boxBytes(typ mp4.BoxType, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ[:])
	copy(out[8:], payload)
	return out
}

func container(typ mp4.BoxType, children ...[]byte) []byte {
	var body bytes.Buffer
	for _, c := range children {
		body.Write(c)
	}
	return boxBytes(typ, body.Bytes())
}

func fullBoxPayload(version byte, flags uint32, rest []byte) []byte {
	out := make([]byte, 4+len(rest))
	out[0] = version
	out[1] = byte(flags >> 16)
	out[2] = byte(flags >> 8)
	out[3] = byte(flags)
	copy(out[4:], rest)
	return out
}

func leaf(box mp4.IImmutableBox) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := mp4.Marshal(&buf, box, mp4.Context{}); err != nil {
		return nil, fmt.Errorf("marshal %s: %w", box.GetType(), err)
	}
	return boxBytes(box.GetType(), buf.Bytes()), nil
}

// writeMedia lays out one fragmented MP4. Samples are grouped one moof+mdat
// pair each; the tail group is shortened when fault.truncateAt is set.
func writeMedia(path string, t model.PlanTrack, plan model.Plan, samples []sample, f fault) error {
	var file bytes.Buffer
	ftyp, err := leaf(&mp4.Ftyp{
		MajorBrand:       [4]byte{'i', 's', 'o', 'm'},
		MinorVersion:     512,
		CompatibleBrands: []mp4.CompatibleBrandElem{{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}}},
	})
	if err != nil {
		return err
	}
	file.Write(ftyp)
	moov, err := buildMoov(t, plan, samples)
	if err != nil {
		return err
	}
	file.Write(moov)

	for i, s := range samples {
		if f.truncateAt >= 0 && i > f.truncateAt {
			break
		}
		raw := rawTicks(s, plan, f)
		payload := make([]byte, s.size)
		for j := range payload {
			payload[j] = byte((t.ID*31 + i*17 + j*7) % 251)
		}
		writeLen := len(payload)
		if f.truncateAt >= 0 && i == f.truncateAt {
			writeLen = len(payload) / 2
		}
		moof, err := buildMoof(t, s, i, raw, writeLen)
		if err != nil {
			return err
		}
		file.Write(moof)
		file.Write(boxBytes(mp4.BoxTypeMdat(), payload[:writeLen]))
	}
	if err := os.WriteFile(path, file.Bytes(), 0o644); err != nil {
		return fmt.Errorf("fixture: write media %s: %w", path, err)
	}
	return nil
}

// invalidTicks is the deliberately unmappable clock reading injected by the
// damaged fixture: a large forward jump that no 32-bit wrap explains.
const invalidTicks uint32 = 0xFFFFFF00

// rawTicks computes the 32-bit source clock reading for a sample.
func rawTicks(s sample, plan model.Plan, f fault) uint32 {
	if f.invalidAt >= 0 && s.index == f.invalidAt {
		return invalidTicks
	}
	if f.switchAtSample >= 0 && s.index >= f.switchAtSample {
		// The replacement source starts its own clock near zero.
		return uint32(700 + (s.index-f.switchAtSample)*int(s.durationTS))
	}
	base := uint64(0)
	if f.wrapAtSample >= 0 {
		// Place the wrap exactly at the fault sample: sample wrapAtSample-1 is
		// just below 2^32 and sample wrapAtSample reads zero after rollover.
		span := uint64(f.wrapAtSample) * uint64(s.durationTS)
		if span <= 1<<32 {
			base = (uint64(1) << 32) - span
		}
	}
	return uint32((base + uint64(s.index)*uint64(s.durationTS)) & 0xffffffff)
}

func buildMoov(t model.PlanTrack, plan model.Plan, samples []sample) ([]byte, error) {
	mv := &mp4.Mvhd{Timescale: plan.Timescale, Rate: 0x00010000, Volume: 0x0100, NextTrackID: uint32(len(plan.Tracks) + 1)}
	mv.Matrix = [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
	mvhdBox, err := leaf(mv)
	if err != nil {
		return nil, err
	}

	trak, err := buildTrak(t, plan, samples)
	if err != nil {
		return nil, err
	}
	trex, err := leaf(&mp4.Trex{TrackID: uint32(t.ID), DefaultSampleDescriptionIndex: 1, DefaultSampleDuration: plan.SampleDuration})
	if err != nil {
		return nil, err
	}
	mvex := container(mp4.BoxTypeMvex(), trex)
	return container(mp4.BoxTypeMoov(), mvhdBox, trak, mvex), nil
}

func buildTrak(t model.PlanTrack, plan model.Plan, samples []sample) ([]byte, error) {
	tkhd := &mp4.Tkhd{TrackID: uint32(t.ID), DurationV0: 0, Volume: 0x0100}
	tkhd.Matrix = [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
	if t.Kind == "video" {
		tkhd.Width = 640 << 16
		tkhd.Height = 360 << 16
	}
	tkhdBox, err := leaf(tkhd)
	if err != nil {
		return nil, err
	}

	edts, err := buildEdts(t, plan, samples)
	if err != nil {
		return nil, err
	}

	mdhdBox, err := leaf(&mp4.Mdhd{Timescale: plan.Timescale, DurationV0: 0, Language: [3]byte{'u', 'n', 'd'}})
	if err != nil {
		return nil, err
	}
	handler := [4]byte{'v', 'i', 'd', 'e'}
	if t.Kind == "audio" {
		handler = [4]byte{'s', 'o', 'u', 'n'}
	}
	hdlrBox, err := leaf(&mp4.Hdlr{HandlerType: handler, Name: "avpipe"})
	if err != nil {
		return nil, err
	}

	stbl, err := buildStbl(t, plan)
	if err != nil {
		return nil, err
	}
	urlBox := boxBytes(mp4.BoxTypeUrl(), fullBoxPayload(0, 1, nil))
	dref := boxBytes(mp4.BoxTypeDref(), fullBoxPayload(0, 0, append(u32(1), urlBox...)))
	dinf := container(mp4.BoxTypeDinf(), dref)

	var mediaHeader []byte
	if t.Kind == "video" {
		mh, err := leaf(&mp4.Vmhd{})
		if err != nil {
			return nil, err
		}
		mediaHeader = mh
	} else {
		mh, err := leaf(&mp4.Smhd{})
		if err != nil {
			return nil, err
		}
		mediaHeader = mh
	}
	minf := container(mp4.BoxTypeMinf(), mediaHeader, dinf, stbl)
	mdia := container(mp4.BoxTypeMdia(), mdhdBox, hdlrBox, minf)
	return container(mp4.BoxTypeTrak(), tkhdBox, edts, mdia), nil
}

func buildEdts(t model.PlanTrack, plan model.Plan, samples []sample) ([]byte, error) {
	elst := &mp4.Elst{}
	elst.SetVersion(1)
	movieTS := uint64(plan.Timescale)
	mediaTS := uint64(plan.Timescale)
	sampleIdx := 0
	for _, e := range t.Edits {
		if sampleIdx >= len(samples) {
			break
		}
		startRaw := actualRaw(samples[sampleIdx], plan)
		segMedia := uint64(e.Samples) * uint64(samples[sampleIdx].durationTS)
		segMovie := segMedia * movieTS / mediaTS
		elst.Entries = append(elst.Entries, mp4.ElstEntry{
			SegmentDurationV1: segMovie,
			MediaTimeV1:       int64(startRaw),
		})
		sampleIdx += e.Samples
	}
	elst.EntryCount = uint32(len(elst.Entries))
	box, err := leaf(elst)
	if err != nil {
		return nil, err
	}
	return container(mp4.BoxTypeEdts(), box), nil
}

// actualRaw is the raw clock reading without fault injection.
func actualRaw(s sample, plan model.Plan) uint32 {
	return uint32((uint64(s.index) * uint64(s.durationTS)) & 0xffffffff)
}

func buildStbl(t model.PlanTrack, plan model.Plan) ([]byte, error) {
	var entry []byte
	var err error
	if t.Kind == "video" {
		vse := &mp4.VisualSampleEntry{
			SampleEntry: mp4.SampleEntry{
				AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.BoxTypeAvc1()},
				DataReferenceIndex: 1,
			},
			Width: 640, Height: 360,
			Horizresolution: 0x00480000, Vertresolution: 0x00480000,
			FrameCount: 1, Depth: 0x0018, PreDefined3: -1,
		}
		entry, err = leaf(vse)
	} else {
		ase := &mp4.AudioSampleEntry{
			SampleEntry: mp4.SampleEntry{
				AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.BoxTypeMp4a()},
				DataReferenceIndex: 1,
			},
			ChannelCount: 2, SampleSize: 16, SampleRate: plan.Timescale << 16,
		}
		entry, err = leaf(ase)
	}
	if err != nil {
		return nil, err
	}
	stsdPayload := fullBoxPayload(0, 0, append(u32(1), entry...))
	stsd := boxBytes(mp4.BoxTypeStsd(), stsdPayload)

	sttsBox, err := leaf(&mp4.Stts{EntryCount: 1, Entries: []mp4.SttsEntry{{SampleCount: 0, SampleDelta: plan.SampleDuration}}})
	if err != nil {
		return nil, err
	}
	stscBox, err := leaf(&mp4.Stsc{EntryCount: 0})
	if err != nil {
		return nil, err
	}
	stszBox, err := leaf(&mp4.Stsz{SampleSize: 0, SampleCount: 0})
	if err != nil {
		return nil, err
	}
	stcoBox, err := leaf(&mp4.Stco{EntryCount: 0})
	if err != nil {
		return nil, err
	}
	return container(mp4.BoxTypeStbl(), stsd, sttsBox, stscBox, stszBox, stcoBox), nil
}

func buildMoof(t model.PlanTrack, s sample, index int, raw uint32, dataLen int) ([]byte, error) {
	tfhd := &mp4.Tfhd{TrackID: uint32(t.ID)}
	tfhd.SetFlags(0x020000) // default-base-is-moof
	tfhdBox, err := leaf(tfhd)
	if err != nil {
		return nil, err
	}
	tfdt := &mp4.Tfdt{BaseMediaDecodeTimeV0: raw}
	tfdtBox, err := leaf(tfdt)
	if err != nil {
		return nil, err
	}
	build := func(dataOffset int32) ([]byte, error) {
		trun := &mp4.Trun{
			SampleCount: 1,
			Entries: []mp4.TrunEntry{{
				SampleDuration: s.durationTS,
				SampleSize:     uint32(s.size),
				SampleFlags:    0x02000000,
			}},
			DataOffset: dataOffset,
		}
		trun.SetFlags(0x000001 | 0x000100 | 0x000200 | 0x000400)
		trunBox, err := leaf(trun)
		if err != nil {
			return nil, err
		}
		mfhd, err := leaf(&mp4.Mfhd{SequenceNumber: uint32(index + 1)})
		if err != nil {
			return nil, err
		}
		traf := container(mp4.BoxTypeTraf(), tfhdBox, tfdtBox, trunBox)
		return container(mp4.BoxTypeMoof(), mfhd, traf), nil
	}
	moof, err := build(0)
	if err != nil {
		return nil, err
	}
	// Rebuild with the real offset: moof length plus the 8-byte mdat header.
	return build(int32(len(moof) + 8))
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}
