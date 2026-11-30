package demux

import (
	"bytes"
	"os"

	"github.com/abema/go-mp4"

	"mediarc/internal/media"
)

// ParseMP4 parses an ISO-BMFF (.mp4) file. It is the same sample-table code
// path as MOV; the brand distinction only changes the declared container brand.
func ParseMP4(path string) (*Container, error) {
	return parseContainer(path, "mp4")
}

// ParseMOV parses a QuickTime (.mov) file. QuickTime shares the ISO-BMFF box
// layout and sample tables, so parsing differs only in the ftyp/brand check.
func ParseMOV(path string) (*Container, error) {
	return parseContainer(path, "mov")
}

func parseContainer(path, want string) (*Container, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, media.NewError(media.StageParse, media.CodeCorruptHeader,
			"cannot read input: "+err.Error())
	}
	if len(data) < 8 {
		return nil, media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, 0, int64(len(data)),
			"file smaller than one box header")
	}
	sc := &boxScanner{data: data}
	roots, err := sc.readBoxes(0, int64(len(data)))
	if err != nil {
		return nil, err
	}

	c := &Container{Path: path, Size: int64(len(data)), MovieScale: 1}

	ftyp := findFirst(roots, "ftyp")
	if ftyp != nil {
		var f mp4.Ftyp
		if err := unmarshalBox(sc, *ftyp, &f); err != nil {
			return nil, err
		}
		c.Brand = string(f.MajorBrand[:])
	} else {
		c.Brand = "qt  " // brandless QuickTime is still a valid MOV
	}
	if want == "mp4" && c.Brand == "qt  " && ftyp != nil {
		// An MP4 path may still read a QT-flavoured file; keep permissive but
		// record the actual brand rather than mislabelling it.
	}

	mdat := findFirst(roots, "mdat")
	if mdat != nil {
		c.MdatRange = media.ByteRange{Start: mdat.Offset, End: mdat.Offset + mdat.Size}
	}
	moov := findFirst(roots, "moov")
	if moov == nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, 0, int64(len(data)),
			"missing mandatory moov box")
	}

	mvhd := findFirst(moov.Children, "mvhd")
	if mvhd == nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, 0, moov.Offset,
			"moov missing mvhd")
	}
	var mv mp4.Mvhd
	if err := unmarshalBox(sc, *mvhd, &mv); err != nil {
		return nil, err
	}
	c.MovieScale = mv.Timescale
	c.Duration = pickMvhdDuration(&mv)

	traks := collectBoxes(moov.Children, "trak")
	if len(traks) > media.MaxTracks {
		return nil, media.NewErrorAt(media.StageParse, media.CodeLimitExceeded, 0, moov.Offset,
			"track count exceeds limit")
	}
	for _, tk := range traks {
		tr, perr := parseTrack(sc, tk, mdat)
		if perr != nil {
			return nil, perr
		}
		c.Tracks = append(c.Tracks, tr)
	}
	return c, nil
}

func parseTrack(sc *boxScanner, trak rawBox, mdat *rawBox) (*Track, error) {
	tkhd := findPath(trak.Children, "tkhd")
	if tkhd == nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, 0, trak.Offset,
			"trak missing tkhd")
	}
	var tk mp4.Tkhd
	if err := unmarshalBox(sc, *tkhd, &tk); err != nil {
		return nil, err
	}
	tid := tk.TrackID

	mdhd := findPath(trak.Children, "mdia", "mdhd")
	hdlr := findPath(trak.Children, "mdia", "hdlr")
	if mdhd == nil || hdlr == nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, trak.Offset,
			"trak missing mdhd/hdlr")
	}
	var md mp4.Mdhd
	if err := unmarshalBox(sc, *mdhd, &md); err != nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, mdhd.Offset,
			err.Error())
	}
	if md.Timescale == 0 {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, mdhd.Offset,
			"zero media timescale")
	}
	var hd mp4.Hdlr
	if err := unmarshalBox(sc, *hdlr, &hd); err != nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, hdlr.Offset,
			err.Error())
	}
	handler := string(hd.HandlerType[:])
	tr := &Track{
		TrackID:   tid,
		Kind:      classifyHandler(handler),
		Handler:   handler,
		Timescale: md.Timescale,
		Duration:  pickMdhdDuration(&md),
		SrcRange:  media.ByteRange{Start: trak.Offset, End: trak.Offset + trak.Size},
	}

	stbl := findPath(trak.Children, "mdia", "minf", "stbl")
	if stbl == nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeUnsupportedTrack, tid, trak.Offset,
			"no sample table (stbl); non-sample-table tracks are unsupported")
	}
	if err := parseCodec(sc, stbl, tr); err != nil {
		return nil, err
	}
	if err := parseEdits(sc, trak, tr); err != nil {
		return nil, err
	}
	if err := parseSamples(sc, stbl, tr, tid, mdat); err != nil {
		return nil, err
	}
	return tr, nil
}

// unmarshalBox feeds a raw box's payload through go-mp4's registry.
func unmarshalBox(sc *boxScanner, b rawBox, dst mp4.IBox) error {
	full := bytes.NewReader(sc.data[b.Offset : b.Offset+b.Size])
	bi, err := mp4.ReadBoxInfo(full)
	if err != nil {
		return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, 0, b.Offset, err.Error())
	}
	// ReadBoxInfo leaves the reader at the payload start; Unmarshal expects the
	// payload only (size excludes the box header).
	if _, err := mp4.Unmarshal(full, bi.Size-bi.HeaderSize, dst, bi.Context); err != nil {
		return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, 0, b.Offset, err.Error())
	}
	return nil
}

func classifyHandler(h string) media.Kind {
	switch h {
	case "vide":
		return media.KindVideo
	case "soun":
		return media.KindAudio
	case "hint":
		return media.KindHint
	default:
		return media.KindOther
	}
}

func pickMvhdDuration(m *mp4.Mvhd) int64 {
	if m.Version == 1 {
		return int64(m.DurationV1)
	}
	return int64(m.DurationV0)
}

func pickMdhdDuration(m *mp4.Mdhd) int64 {
	if m.Version == 1 {
		return int64(m.DurationV1)
	}
	return int64(m.DurationV0)
}

func collectBoxes(boxes []rawBox, typ string) []rawBox {
	var out []rawBox
	for _, b := range boxes {
		if b.Type == typ {
			out = append(out, b)
		}
	}
	return out
}
