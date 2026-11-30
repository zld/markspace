// Package samplemedia synthesizes the deterministic MP4 and RTP fixtures used
// by relayctl. No external sample files are referenced: every byte is derived
// from a numeric seed so identical seeds always produce identical artifacts.
package samplemedia

import (
	"bytes"
	"encoding/binary"
)

// BoxLayout records where a box starts in the synthesized MP4. Corruptors use
// these offsets to inject faults at known byte positions.
type BoxLayout struct {
	Type   string
	Offset int64
	Size   uint32
}

// MP4Spec configures a minimal but structurally valid MP4: a ftyp box, one
// moov container with two tracks and one mdat carrying deterministic payload.
type MP4Spec struct {
	Seed         uint64
	Tracks       int    // number of trak boxes inside moov (1 or 2)
	Brand        string // 4-byte major brand, defaults to "isom"
	PayloadBytes int    // mdat payload size
}

// MP4Artifact is the rendered file plus its box layout table.
type MP4Artifact struct {
	Bytes   []byte
	Layout  []BoxLayout
	Mdat    BoxLayout
	TrackID []uint32 // track IDs declared in the moov, in order
}

const boxHeaderSize = 8

// leafBox renders a box with an explicit four-character type and payload.
func leafBox(typ string, payload []byte) []byte {
	buf := bytes.NewBuffer(nil)
	hdr := make([]byte, boxHeaderSize)
	binary.BigEndian.PutUint32(hdr, uint32(boxHeaderSize+len(payload)))
	copy(hdr[4:], []byte(typ))
	buf.Write(hdr)
	buf.Write(payload)
	return buf.Bytes()
}

// containerBox wraps already-rendered child boxes.
func containerBox(typ string, children ...[]byte) []byte {
	payload := bytes.Join(children, nil)
	return leafBox(typ, payload)
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func u64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// filler returns deterministic payload bytes derived from seed and index.
func filler(seed uint64, n int) []byte {
	out := make([]byte, n)
	var x uint64 = seed*6364136223846793005 + 1442695040888963407
	for i := range out {
		x = x*2862933555777941757 + 3037000493
		out[i] = byte(x >> 33)
	}
	return out
}

// BuildMP4 renders the fixture and records every box offset.
func BuildMP4(spec MP4Spec) *MP4Artifact {
	if spec.Brand == "" {
		spec.Brand = "isom"
	}
	if spec.Tracks <= 0 {
		spec.Tracks = 2
	}
	if spec.PayloadBytes <= 0 {
		spec.PayloadBytes = 256
	}
	brand := make([]byte, 8)
	copy(brand[:4], spec.Brand)
	binary.BigEndian.PutUint32(brand[4:], 0) // minor version
	compat := make([]byte, 8)
	copy(compat[:4], "iso2")
	copy(compat[4:], "mp41")
	ftyp := leafBox("ftyp", append(brand, compat...))

	traks := make([][]byte, 0, spec.Tracks)
	trackIDs := make([]uint32, 0, spec.Tracks)
	for i := 1; i <= spec.Tracks; i++ {
		tid := uint32(i)
		trackIDs = append(trackIDs, tid)
		// mvhd/tkhd/mdhd use version 0 fixed-size headers; the content is
		// irrelevant to scanning but the declared ids feed the track map.
		tkhd := leafBox("tkhd", append(u32(0), u32(tid)...))
		mdhd := leafBox("mdhd", append(u32(0), u32(90000)...))
		hdlr := leafBox("hdlr", []byte("vide"))
		minf := containerBox("minf",
			leafBox("vmhd", u32(0)),
			containerBox("dinf", leafBox("dref", u32(0))),
			containerBox("stbl",
				leafBox("stsd", u32(0)),
				leafBox("stts", u32(0)),
				leafBox("stsc", u32(0)),
				leafBox("stsz", u32(0)),
				leafBox("stco", u32(0)),
			),
		)
		mdia := containerBox("mdia", mdhd, hdlr, minf)
		traks = append(traks, containerBox("trak", tkhd, mdia))
	}
	mvhd := leafBox("mvhd", append(u32(0), u32(90000)...))
	moov := containerBox("moov", append([][]byte{mvhd}, traks...)...)

	mdatPayload := filler(spec.Seed, spec.PayloadBytes)
	mdat := leafBox("mdat", mdatPayload)

	out := bytes.Join([][]byte{ftyp, moov, mdat}, nil)
	art := &MP4Artifact{Bytes: out, TrackID: trackIDs}
	art.Layout, art.Mdat = layoutBoxes(out)
	return art
}

// layoutBoxes re-parses the rendered bytes to record absolute box offsets,
// descending into the known container boxes used by the fixtures.
func layoutBoxes(data []byte) ([]BoxLayout, BoxLayout) {
	containers := map[string]bool{
		"moov": true, "trak": true, "mdia": true, "minf": true,
		"dinf": true, "stbl": true,
	}
	var all []BoxLayout
	var mdat BoxLayout
	var walk func(start, end int64, depth int)
	walk = func(start, end int64, depth int) {
		off := start
		for off+boxHeaderSize <= end {
			size := binary.BigEndian.Uint32(data[off : off+4])
			typ := string(data[off+4 : off+8])
			bl := BoxLayout{Type: typ, Offset: off, Size: size}
			all = append(all, bl)
			if typ == "mdat" {
				mdat = bl
			}
			next := off + int64(size)
			if containers[typ] {
				walk(off+boxHeaderSize, next, depth+1)
			}
			off = next
		}
	}
	walk(0, int64(len(data)), 0)
	return all, mdat
}
