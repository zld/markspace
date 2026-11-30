// Package mp4 parses fixture MP4 byte streams with github.com/abema/go-mp4
// and projects them onto the unified track model. Container boxes are walked
// with the library; the custom crp0 crop box is read as raw bytes because the
// library has no definition for it.
package mp4

import (
	"bytes"
	"encoding/binary"
	"io"

	go_mp4 "github.com/abema/go-mp4"

	"mediapipeline/internal/clock"
	"mediapipeline/internal/model"
)

// File holds the parse result: every track plus the first fatal container
// error (e.g. a truncated box). Tracks decoded before the failure survive.
type File struct {
	Tracks []*model.TrackDesc
	Errors []*model.MediaError
}

// Parse reads one fixture MP4 stream. A truncated or malformed box yields a
// CodeMP4TruncatedBox / CodeMP4BadBox error carrying the offending offset.
func Parse(buf []byte) (*File, *model.MediaError) {
	r := bytes.NewReader(buf)
	f := &File{}
	// Open trak boxes form a stack; children look up the innermost one by
	// their box path depth.
	var trakStack []*model.TrackDesc
	findTrack := func(path go_mp4.BoxPath) *model.TrackDesc {
		_ = path
		if len(trakStack) == 0 {
			return nil
		}
		// ReadBoxStructure handles one trak subtree before starting the
		// next, so the stack top is always the enclosing trak.
		return trakStack[len(trakStack)-1]
	}
	handler := func(h *go_mp4.ReadHandle) (interface{}, error) {
		bi := &h.BoxInfo
		switch bi.Type {
		case go_mp4.BoxTypeTrak():
			tr := &model.TrackDesc{ID: "mp4-trak", Kind: model.KindVideo, Format: "mp4"}
			trakStack = append(trakStack, tr)
			f.Tracks = append(f.Tracks, tr)
			_, err := h.Expand()
			trakStack = trakStack[:len(trakStack)-1]
			return nil, err
		case go_mp4.BoxTypeTkhd():
			return parseTkhd(h, findTrack(h.Path))
		case go_mp4.BoxTypeMdhd():
			return parseMdhd(h, findTrack(h.Path))
		case go_mp4.BoxTypeHdlr():
			return parseHdlr(h, findTrack(h.Path))
		case go_mp4.BoxTypeColr():
			return parseColr(h, findTrack(h.Path))
		case go_mp4.StrToBoxType("crp0"):
			return parseCrop(h, findTrack(h.Path))
		default:
			// Container boxes must be expanded; unknown leaves are skipped.
			if isContainer(bi.Type) {
				_, err := h.Expand()
				return nil, err
			}
			return nil, nil
		}
	}
	if _, err := go_mp4.ReadBoxStructure(r, handler); err != nil {
		return f, mapBoxError(err, r)
	}
	return f, nil
}

func parseTkhd(h *go_mp4.ReadHandle, tr *model.TrackDesc) (interface{}, error) {
	box, _, err := h.ReadPayload()
	if err != nil {
		return nil, err
	}
	tk := box.(*go_mp4.Tkhd)
	if tr == nil {
		return nil, nil
	}
	tr.ID = "mp4-" + itoa(int(tk.TrackID))
	tr.Width = tk.Width >> 16
	tr.Height = tk.Height >> 16
	if rot, ok := rotationFromMatrix(tk.Matrix); ok {
		tr.Rotation = model.Sourced[model.Rotation]{
			Value: rot, Source: "mp4:tkhd", Offset: int64(h.BoxInfo.Offset), Set: true,
		}
	}
	return nil, nil
}

func parseMdhd(h *go_mp4.ReadHandle, tr *model.TrackDesc) (interface{}, error) {
	box, _, err := h.ReadPayload()
	if err != nil {
		return nil, err
	}
	if tr == nil {
		return nil, nil
	}
	md := box.(*go_mp4.Mdhd)
	tr.Timescale = md.Timescale
	tr.ClockRate = md.Timescale
	if md.Version == 1 {
		tr.DurationTicks = md.DurationV1
	} else {
		tr.DurationTicks = uint64(md.DurationV0)
	}
	if md.Timescale > 0 {
		tr.DurationNS = int64(clock.FromTicks(tr.DurationTicks, md.Timescale))
	}
	return nil, nil
}

func parseHdlr(h *go_mp4.ReadHandle, tr *model.TrackDesc) (interface{}, error) {
	box, _, err := h.ReadPayload()
	if err != nil {
		return nil, err
	}
	if tr == nil {
		return nil, nil
	}
	switch string(box.(*go_mp4.Hdlr).HandlerType[:]) {
	case "soun":
		tr.Kind = model.KindAudio
	case "vide":
		tr.Kind = model.KindVideo
	default:
		tr.Kind = model.KindData
	}
	return nil, nil
}

func parseColr(h *go_mp4.ReadHandle, tr *model.TrackDesc) (interface{}, error) {
	box, _, err := h.ReadPayload()
	if err != nil {
		return nil, err
	}
	if tr == nil {
		return nil, nil
	}
	co := box.(*go_mp4.Colr)
	tr.Colors = append(tr.Colors, model.Sourced[model.ColorDesc]{
		Value: model.ColorDesc{
			Tag:       string(co.ColourType[:]),
			Primaries: co.ColourPrimaries,
			Transfer:  co.TransferCharacteristics,
			Matrix:    co.MatrixCoefficients,
			FullRange: co.FullRangeFlag,
		},
		Source: "mp4:colr", Offset: int64(h.BoxInfo.Offset), Set: true,
	})
	return nil, nil
}

// parseCrop reads the fixture-only crp0 box without asking go-mp4 to
// unmarshal a type it does not know.
func parseCrop(h *go_mp4.ReadHandle, tr *model.TrackDesc) (interface{}, error) {
	var buf bytes.Buffer
	if _, err := h.ReadData(&buf); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) < 16 {
		return nil, model.NewError(model.CodeMP4BadBox, safeID(tr), int64(h.BoxInfo.Offset),
			"crp0 payload %d bytes, need 16", len(b))
	}
	if tr == nil {
		return nil, nil
	}
	tr.Crop = model.Sourced[model.Crop]{
		Value: model.Crop{
			X: binary.BigEndian.Uint32(b[0:4]), Y: binary.BigEndian.Uint32(b[4:8]),
			Width: binary.BigEndian.Uint32(b[8:12]), Height: binary.BigEndian.Uint32(b[12:16]),
		},
		Source: "mp4:crp0", Offset: int64(h.BoxInfo.Offset), Set: true,
	}
	return nil, nil
}

// mapBoxError converts library errors into the stable error model, keeping
// the stream position where parsing stopped as the offset.
func mapBoxError(err error, r io.Seeker) *model.MediaError {
	off, _ := r.Seek(0, io.SeekCurrent)
	if err == io.ErrUnexpectedEOF || err == io.EOF {
		return model.NewError(model.CodeMP4TruncatedBox, "", off, "box ended before declared size: %v", err)
	}
	return model.NewError(model.CodeMP4BadBox, "", off, "malformed box: %v", err)
}
