package mp4

import (
	"io"

	gomp4 "github.com/abema/go-mp4"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// scanMoofInto appends the samples of one moof to the tracks it references.
// A moof is skipped only when its track id is unknown, which is a structural
// error rather than an ignorable one.
func scanMoofInto(r io.ReadSeeker, refs []boxRef, moof box, tb clock.Timebase, lim Limits, tracks map[uint32]*Track) error {
	moofRef := findRef(refs, moof.off)
	if moofRef == nil {
		return mserr.New(mserr.InvalidBox, "mp4.moof", "moof not found in box index").WithByte(moof.off)
	}
	trafRefs := childrenOfType(refs, *moofRef, "traf")
	if len(trafRefs) == 0 {
		return mserr.New(mserr.InvalidBox, "mp4.moof", "moof has no traf").WithByte(moof.off)
	}
	var list mserr.List
	for _, traf := range trafRefs {
		if err := applyTraf(r, refs, traf, tb, tracks); err != nil {
			list.Add(err)
		}
	}
	return list.Err()
}

// defaultSample carries tfhd defaults and the enclosing trex defaults.
type tfDefaults struct {
	duration uint32
	size     uint32
	flags    uint32
}

// applyTraf reads tfhd/tfdt/trun for one traf and appends samples.
func applyTraf(r io.ReadSeeker, refs []boxRef, traf boxRef, tb clock.Timebase, tracks map[uint32]*Track) error {
	tfhdRef, ok := first(refs, traf, "tfhd")
	if !ok {
		return mserr.New(mserr.InvalidBox, "mp4.traf", "traf has no tfhd").WithByte(traf.off)
	}
	var tfhd gomp4.Tfhd
	if err := unmarshalBox(r, tfhdRef, &tfhd); err != nil {
		return err
	}
	tr := tracks[tfhd.TrackID]
	if tr == nil {
		return mserr.New(mserr.InvalidSample, "mp4.traf",
			"tfhd references unknown track %d", tfhd.TrackID).WithByte(tfhdRef.off)
	}
	if tr.Timescale == 0 {
		return mserr.New(mserr.InvalidSample, "mp4.traf",
			"track %d has zero timescale", tfhd.TrackID).WithTrack(tr.Name)
	}
	def := tfDefaults{}
	if tfhd.CheckFlag(gomp4.TfhdDefaultSampleDurationPresent) {
		def.duration = tfhd.DefaultSampleDuration
	}
	if tfhd.CheckFlag(gomp4.TfhdDefaultSampleSizePresent) {
		def.size = tfhd.DefaultSampleSize
	}
	if tfhd.CheckFlag(gomp4.TfhdDefaultSampleFlagsPresent) {
		def.flags = tfhd.DefaultSampleFlags
	}
	var baseDecode int64
	if tfdtRef, ok := first(refs, traf, "tfdt"); ok {
		var tfdt gomp4.Tfdt
		if err := unmarshalBox(r, tfdtRef, &tfdt); err != nil {
			return err
		}
		v, err := tb.Convert(int64(tfdt.GetBaseMediaDecodeTime()), int64(tr.Timescale))
		if err != nil {
			return err
		}
		baseDecode = v
	} else if len(tr.Samples) > 0 {
		last := tr.Samples[len(tr.Samples)-1]
		baseDecode = last.Decode + last.Duration
	}
	decode := baseDecode
	// trun boxes appear in order; each may reset its data offset but the
	// decode time advances continuously.
	for _, runRef := range directChildren(refs, traf) {
		if runRef.typ != "trun" {
			continue
		}
		var trun gomp4.Trun
		if err := unmarshalBox(r, runRef, &trun); err != nil {
			return err
		}
		for i := 0; i < int(trun.SampleCount); i++ {
			dur := def.duration
			if trun.CheckFlag(0x100) {
				dur = trun.Entries[i].SampleDuration
			}
			size := def.size
			if trun.CheckFlag(0x200) {
				size = trun.Entries[i].SampleSize
			}
			flags := def.flags
			if trun.CheckFlag(0x400) {
				flags = trun.Entries[i].SampleFlags
			}
			if i == 0 && trun.CheckFlag(0x4) {
				flags = trun.FirstSampleFlags
			}
			// Sync sample: sample_depends_on == 2 (I-frame) in the
			// sample flags, or the top bit set on old files.
			key := flags&0x00010000 == 0
			durT, err := tb.Convert(int64(dur), int64(tr.Timescale))
			if err != nil {
				return err
			}
			decT, err := tb.Convert(decode, int64(tr.Timescale))
			if err != nil {
				return err
			}
			comp := decT
			if trun.CheckFlag(0x800) {
				off, err := tb.Convert(abs64(trun.GetSampleCompositionTimeOffset(i)), int64(tr.Timescale))
				if err != nil {
					return err
				}
				if trun.GetSampleCompositionTimeOffset(i) < 0 {
					off = -off
				}
				comp += off
			}
			if comp < 0 {
				return mserr.New(mserr.InvalidSample, "mp4.traf",
					"track %d sample has negative composition time", tr.ID).WithTrack(tr.Name).WithTick(comp)
			}
			tr.Samples = append(tr.Samples, Sample{
				Number: len(tr.Samples) + 1, Decode: decT, Composition: comp,
				Duration: durT, Size: size, Offset: -1, Keyframe: key,
			})
			decode += int64(dur)
		}
	}
	return nil
}
