package model

import (
	"io"

	mp4 "github.com/abema/go-mp4"
)

func parseTrack(r io.ReadSeeker, trak, mdat *rawBox, fileSize int64) (*Track, error) {
	tkhdBox := findPath(trak, "tkhd")
	if tkhdBox == nil {
		return nil, NewFault(CodeBadBox, StageDemux, trak.Offset, "trak missing tkhd")
	}
	var tkhd mp4.Tkhd
	if err := readLeaf(r, tkhdBox, &tkhd); err != nil {
		return nil, err
	}
	mdhdBox := findPath(trak, "mdia", "mdhd")
	if mdhdBox == nil {
		return nil, NewFault(CodeBadBox, StageDemux, trak.Offset, "trak missing mdhd")
	}
	var mdhd mp4.Mdhd
	if err := readLeaf(r, mdhdBox, &mdhd); err != nil {
		return nil, err
	}
	if mdhd.Timescale == 0 {
		return nil, NewFault(CodeTimescaleOverflow, StageDemux, mdhdBox.Offset,
			"track %d declares zero timescale", tkhd.TrackID).WithTrack(tkhd.TrackID)
	}
	var hdlr mp4.Hdlr
	if err := readLeaf(r, findPath(trak, "mdia", "hdlr"), &hdlr); err != nil {
		return nil, err
	}
	mediaType := string(trimFour(hdlr.HandlerType[:]))
	if mediaType != MediaVideo && mediaType != MediaAudio {
		return nil, NewFault(CodeUnsupportedCodec, StageDemux, trak.Offset,
			"unsupported handler type %q", mediaType).WithTrack(tkhd.TrackID)
	}
	stbl := findPath(trak, "mdia", "minf", "stbl")
	if stbl == nil {
		return nil, NewFault(CodeBadBox, StageDemux, trak.Offset, "trak missing stbl").WithTrack(tkhd.TrackID)
	}
	codec, err := parseCodec(r, stbl, mediaType)
	if err != nil {
		return nil, err
	}
	t := &Track{
		TrackID:           tkhd.TrackID,
		MediaType:         mediaType,
		Timescale:         mdhd.Timescale,
		Codec:             codec,
		HandlerName:       hdlr.Name,
		SampleTableOffset: stbl.Offset,
	}
	if err := expandSamples(r, t, stbl, mdat, fileSize); err != nil {
		return nil, err
	}
	if len(t.Samples) > MaxSamples {
		return nil, NewFault(CodeFileTooLarge, StageDemux, stbl.Offset,
			"sample count %d exceeds limit %d", len(t.Samples), MaxSamples).WithTrack(t.TrackID)
	}
	return t, nil
}

func trimFour(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// parseCodec reads stsd, validates the codec and captures the full sample
// entry box verbatim plus its configuration sub-box.
func parseCodec(r io.ReadSeeker, stbl *rawBox, mediaType string) (CodecConfig, error) {
	stsd := findChild(stbl, "stsd")
	if stsd == nil {
		return CodecConfig{}, NewFault(CodeBadBox, StageDemux, stbl.Offset, "stbl missing stsd")
	}
	entries := stsd.Children
	if len(entries) == 0 {
		return CodecConfig{}, NewFault(CodeBadBox, StageDemux, stsd.Offset, "empty stsd")
	}
	entry := entries[0]
	codec := entry.Type.String()
	if mediaType == MediaVideo && codec != CodecAVC1 && codec != CodecMP4V {
		return CodecConfig{}, NewFault(CodeUnsupportedCodec, StageDemux, entry.Offset,
			"unknown video codec %q", codec)
	}
	if mediaType == MediaAudio && codec != CodecMP4A {
		return CodecConfig{}, NewFault(CodeUnsupportedCodec, StageDemux, entry.Offset,
			"unknown audio codec %q", codec)
	}
	raw, err := readRawBox(r, entry)
	if err != nil {
		return CodecConfig{}, err
	}
	cfg := CodecConfig{Codec: codec, RawEntry: raw}
	switch mediaType {
	case MediaVideo:
		var vse mp4.VisualSampleEntry
		vse.SetType(entry.Type)
		if err := readLeaf(r, entry, &vse); err != nil {
			return CodecConfig{}, err
		}
		cfg.Width = uint32(vse.Width)
		cfg.Height = uint32(vse.Height)
		if avcC := findChild(entry, "avcC"); avcC != nil {
			cfg.ConfigType = "avcC"
			if cfg.ConfigBytes, err = readPayload(r, avcC); err != nil {
				return CodecConfig{}, err
			}
		}
	case MediaAudio:
		var ase mp4.AudioSampleEntry
		ase.SetType(entry.Type)
		if err := readLeaf(r, entry, &ase); err != nil {
			return CodecConfig{}, err
		}
		cfg.AudioChannels = ase.ChannelCount
		cfg.AudioSampleRate = ase.SampleRate >> 16
		if esds := findChild(entry, "esds"); esds != nil {
			cfg.ConfigType = "esds"
			if cfg.ConfigBytes, err = readPayload(r, esds); err != nil {
				return CodecConfig{}, err
			}
		}
	}
	return cfg, nil
}

func readRawBox(r io.ReadSeeker, b *rawBox) ([]byte, error) {
	if _, err := r.Seek(b.Offset, io.SeekStart); err != nil {
		return nil, NewFault(CodeIO, StageDemux, b.Offset, "seek raw box: %v", err)
	}
	buf := make([]byte, b.Size)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, NewFault(CodeTruncatedBox, StageDemux, b.Offset, "read raw box: %v", err)
	}
	return buf, nil
}

func readPayload(r io.ReadSeeker, b *rawBox) ([]byte, error) {
	if _, err := r.Seek(b.payloadOffset(), io.SeekStart); err != nil {
		return nil, NewFault(CodeIO, StageDemux, b.Offset, "seek payload: %v", err)
	}
	buf := make([]byte, b.Size-b.HeaderSize)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, NewFault(CodeTruncatedBox, StageDemux, b.Offset, "read payload: %v", err)
	}
	return buf, nil
}
