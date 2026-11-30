package fixture

import (
	"os"
	"path/filepath"
)

// RTP clock and modular start values chosen so wrap and half-range ambiguity
// are reachable within nine seconds of generated traffic.
const (
	RTPVideoPT    = uint8(96)
	RTPAudioPT    = uint8(97)
	VideoStartTS  = uint32(0xFFFFF000)
	AudioStartTS  = uint32(0xFFFFE000)
	VideoStartSeq = uint16(0xFFF0)
	AudioStartSeq = uint16(0xFF00)
	AudioRTPClock = 48000
	VideoRTPClock = 90000
)

// rtpTimestamp applies gradual clock drift: each native tick is stretched by
// (1 + ppm/1e6) using integer rounding, staying fully deterministic.
func rtpTimestamp(base uint32, nativeTicks int64, nativeClock, rtpClock uint64, ppm int) uint32 {
	scaled := nativeTicks * int64(rtpClock) / int64(nativeClock)
	if ppm != 0 {
		scaled += scaled * int64(ppm) / 1_000_000
	}
	return base + uint32(scaled)
}

func writeRenditionMedia(rdir string, spec RenditionSpec, src *Source, layout *Layout, damage bool) error {
	for seg := 0; seg < Segments; seg++ {
		vemsgs := segmentEmsg(seg)
		vfrag, err := WriteFragment(VideoTrackID, uint32(seg+1), segStartVideo(seg), videoSamples(src, seg), vemsgs)
		if err != nil {
			return err
		}
		if damage && seg == 1 {
			vfrag = truncateFirstEmsg(vfrag)
		}
		if err := os.WriteFile(filepath.Join(rdir, segmentFile("video", seg)), vfrag, 0o644); err != nil {
			return err
		}
		layout.FragmentPayloads = append(layout.FragmentPayloads, vfrag)

		afrag, err := WriteFragment(AudioTrackID, uint32(seg+1), segStartAudio(seg), audioSamples(src, seg), nil)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(rdir, segmentFile("audio", seg)), afrag, 0o644); err != nil {
			return err
		}
		layout.FragmentPayloads = append(layout.FragmentPayloads, afrag)
	}
	return nil
}

// TruncateFirstEmsgExported exposes the deterministic emsg truncation used by
// the damaged demo case so other packages can test resynchronization.
func TruncateFirstEmsgExported(b []byte) []byte { return truncateFirstEmsg(b) }

func segmentFile(kind string, seg int) string {
	return kind + "-" + string(rune('0'+seg)) + ".m4s"
}

// truncateFirstEmsg cuts the first emsg box short while leaving the rest of
// the segment byte stream intact, so ingest records the bad box at its source
// offset and resynchronizes on the following moof.
// truncateFirstEmsg cuts the first emsg box's payload short while keeping a
// self-consistent (but truncated) box header and leaving every later box
// byte-for-byte intact. Ingest must detect that the emsg payload is
// incomplete, record the bad box at its source offset and still resynchronize
// on the following moof.
func truncateFirstEmsg(b []byte) []byte {
	emsgPos, declared := locateTopLevel(b, "emsg")
	if emsgPos < 0 {
		return b
	}
	const keepPayload = 6
	newEmsgSize := 8 + keepPayload // 8-byte box header plus six payload bytes
	tailStart := emsgPos + int(declared)

	out := make([]byte, 0, emsgPos+newEmsgSize+(len(b)-tailStart))
	// Everything before the emsg box (styp, ...) unchanged.
	out = append(out, b[:emsgPos]...)
	// Truncated emsg with rewritten, internally consistent size.
	trunc := make([]byte, newEmsgSize)
	copy(trunc, b[emsgPos:emsgPos+newEmsgSize])
	trunc[0] = byte(newEmsgSize >> 24)
	trunc[1] = byte(newEmsgSize >> 16)
	trunc[2] = byte(newEmsgSize >> 8)
	trunc[3] = byte(newEmsgSize)
	out = append(out, trunc...)
	// Every later box (moof, mdat, ...) unchanged and still walkable.
	out = append(out, b[tailStart:]...)
	return out
}

// videoNativeTime returns the native video-tick timestamp of frame idx.
func videoNativeTime(idx int) int64 {
	if idx == 0 {
		return 0
	}
	base := int64(segStartVideo(idx / FramesPerSegment))
	for k := segFrameStart(idx); k < idx; k++ {
		base += int64(FrameDuration(k))
	}
	return base
}

func writeRenditionRTP(rdir string, spec RenditionSpec, src *Source, damage bool) error {
	vpk := NewPacketizer(uint8(spec.SSRC&0xFF), RTPVideoPT, VideoStartSeq, VideoStartTS)
	var vpkts []RTPPacket
	for idx, f := range src.Frames {
		ts := rtpTimestamp(VideoStartTS, videoNativeTime(idx), VideoTimeScale, VideoRTPClock, spec.DriftPPM)
		pkts, err := vpk.Push(f.Payload, ts)
		if err != nil {
			return err
		}
		vpkts = append(vpkts, pkts...)
	}

	apk := NewPacketizer(uint8((spec.SSRC>>8)&0xFF), RTPAudioPT, AudioStartSeq, AudioStartTS)
	var apkts []RTPPacket
	for _, blk := range src.Audio {
		native := int64(blk.Index * AudioBlock)
		ts := rtpTimestamp(AudioStartTS, native, AudioTimeScale, AudioRTPClock, spec.DriftPPM)
		pkts, err := apk.Push(blk.Payload, ts)
		if err != nil {
			return err
		}
		apkts = append(apkts, pkts...)
	}

	if damage {
		vpkts = applyVideoDamage(vpkts)
		WrapAmbiguity(vpkts, AmbiguityTarget(vpkts))
		apkts = applyAudioDamage(apkts)
	}
	if err := os.WriteFile(filepath.Join(rdir, "video.rtp"), ConcatRaw(vpkts), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(rdir, "audio.rtp"), ConcatRaw(apkts), 0o644)
}

func segFrameStart(idx int) int { return (idx / FramesPerSegment) * FramesPerSegment }
