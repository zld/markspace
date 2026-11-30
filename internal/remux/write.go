// Package remux writes mapped media back into an ISO-BMFF container without
// re-encoding. Every output sample is the verbatim payload of an input sample
// and the codec configuration captured at parse time is reproduced byte for
// byte; the writer fails explicitly if that configuration cannot be kept.
package remux

import (
	"bytes"
	"encoding/binary"
	"os"

	"mediarc/internal/demux"
	"mediarc/internal/media"
	"mediarc/internal/timeline"
)

// Result describes a written file and its verification-relevant totals.
type Result struct {
	Path        string
	Size        int64
	Tracks      int
	SampleCount int
}

// Write remuxes a mapping plus its source container into a new MP4 at path.
// Container and mapping must describe the same tracks, else it fails before
// writing anything.
func Write(path string, c *demux.Container, m *timeline.Mapping) (*Result, error) {
	if len(path) == 0 || len(path) > media.MaxPathLen {
		return nil, media.NewError(media.StageRemux, media.CodeLimitExceeded,
			"output path missing or too long")
	}
	if c == nil || m == nil {
		return nil, media.NewError(media.StageRemux, media.CodeCorruptHeader,
			"nil container or mapping")
	}
	if err := validateConfig(c, m); err != nil {
		return nil, err
	}

	data, err := buildContainer(c, m)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, media.NewError(media.StageRemux, media.CodeCorruptHeader,
			"cannot write output: "+err.Error())
	}
	return &Result{
		Path:        path,
		Size:        int64(len(data)),
		Tracks:      len(c.Tracks),
		SampleCount: len(m.Items),
	}, nil
}

// validateConfig enforces the no-re-encoding contract: each output track must
// map to a source track whose codec configuration can be carried unchanged.
func validateConfig(c *demux.Container, m *timeline.Mapping) error {
	srcByID := map[uint32]*demux.Track{}
	for _, tr := range c.Tracks {
		srcByID[tr.TrackID] = tr
	}
	for _, tm := range m.Tracks {
		src, ok := srcByID[tm.SourceTrack]
		if !ok {
			return media.NewErrorAt(media.StageRemux, media.CodeConfigMismatch,
				tm.SourceTrack, -1, "mapping references unknown source track")
		}
		if len(src.CodecConfig) == 0 || src.CodecType != tm.CodecType {
			return media.NewErrorAt(media.StageRemux, media.CodeConfigMismatch,
				tm.SourceTrack, -1, "codec configuration cannot be preserved")
		}
	}
	return nil
}

// buildContainer emits ftyp+moov+mdat with one chunk per track. stco offsets
// are computed from the final layout and patched after the fact.
func buildContainer(c *demux.Container, m *timeline.Mapping) ([]byte, error) {
	// Group mapped items per target track, preserving order.
	itemsByTrack := map[uint32][]timeline.MappedItem{}
	for _, it := range m.Items {
		itemsByTrack[it.TargetTrack] = append(itemsByTrack[it.TargetTrack], it)
	}

	var mdat bytes.Buffer
	var chunks []chunkInfo
	for _, tr := range c.Tracks {
		items := itemsByTrack[tr.TrackID]
		start := mdat.Len()
		for _, it := range items {
			mdat.Write(it.Payload)
		}
		chunks = append(chunks, chunkInfo{
			trackID: tr.TrackID, relOff: start, length: mdat.Len() - start,
		})
	}

	var out bytes.Buffer
	writeBox(&out, "ftyp", func(w *bytes.Buffer) {
		w.WriteString("isom")
		putU32(w, 0)
		w.WriteString("isom")
		w.WriteString("iso2")
	})
	var moov bytes.Buffer
	writeMvhd(&moov, c.MovieScale, c.Duration)
	for ci, tr := range c.Tracks {
		if err := writeTrak(&moov, tr, itemsByTrack[tr.TrackID], chunks[ci]); err != nil {
			return nil, err
		}
	}
	writeRawBox(&out, "moov", moov.Bytes())
	mdatStart := out.Len()
	writeBox(&out, "mdat", func(w *bytes.Buffer) { w.Write(mdat.Bytes()) })

	data := out.Bytes()
	mdatPayload := mdatStart + 8
	// One stco per track is emitted in track order; collect them in the same
	// order before patching each chunk's absolute offset.
	stcoSites := findAllBoxes(data, []byte("stco"), mdatStart)
	if len(stcoSites) != len(chunks) {
		return nil, media.NewError(media.StageRemux, media.CodeCorruptHeader,
			"stco count does not match track count")
	}
	for i, ch := range chunks {
		abs := uint32(mdatPayload + ch.relOff)
		binary.BigEndian.PutUint32(data[stcoSites[i]+12:], abs)
	}
	return data, nil
}

func writeBox(out *bytes.Buffer, typ string, fn func(*bytes.Buffer)) {
	var body bytes.Buffer
	fn(&body)
	writeRawBox(out, typ, body.Bytes())
}

// writeRawBox wraps an already-built payload in a box header.
func writeRawBox(out *bytes.Buffer, typ string, payload []byte) {
	hdr := make([]byte, 8)
	binary.BigEndian.PutUint32(hdr, uint32(8+len(payload)))
	copy(hdr[4:], typ)
	out.Write(hdr)
	out.Write(payload)
}

func writeFullBox(out *bytes.Buffer, typ string, ver byte, flags uint32, payload []byte) {
	body := make([]byte, 4, 4+len(payload))
	body[0] = ver
	body[1] = byte(flags >> 16)
	body[2] = byte(flags >> 8)
	body[3] = byte(flags)
	body = append(body, payload...)
	writeRawBox(out, typ, body)
}

func putU32(w *bytes.Buffer, v uint32) {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	w.Write(b)
}

func putU16(w *bytes.Buffer, v uint16) {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, v)
	w.Write(b)
}

func findAllBoxes(data []byte, sig []byte, limit int) []int {
	var sites []int
	for i := 0; i+4 <= len(data) && i < limit; i++ {
		if bytes.Equal(data[i:i+4], sig) {
			sites = append(sites, i)
		}
	}
	return sites
}
