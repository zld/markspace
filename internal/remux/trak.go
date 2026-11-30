package remux

import (
	"bytes"

	"mediarc/internal/demux"
	"mediarc/internal/media"
	"mediarc/internal/timeline"
)

type chunkInfo struct {
	trackID uint32
	relOff  int
	length  int
}

// writeTrak emits one track. The stsd sample entry is the verbatim
// CodecConfig captured during parsing, guaranteeing no re-encoding.
func writeTrak(out *bytes.Buffer, tr *demux.Track, items []timeline.MappedItem, ch chunkInfo) error {
	if tr.CodecType == "" || len(tr.CodecConfig) == 0 {
		return media.NewErrorAt(media.StageRemux, media.CodeConfigMismatch, tr.TrackID, -1,
			"missing codec configuration; cannot remux losslessly")
	}
	var trak bytes.Buffer

	// tkhd
	var tkhd bytes.Buffer
	putU32(&tkhd, 0) // creation
	putU32(&tkhd, 0) // modification
	putU32(&tkhd, tr.TrackID)
	putU32(&tkhd, 0) // reserved
	putU32(&tkhd, uint32(tr.Duration))
	tkhd.Write(make([]byte, 8))  // reserved1
	putU16(&tkhd, 0)             // layer
	putU16(&tkhd, 0)             // alternate group
	putU16(&tkhd, 0)             // volume
	putU16(&tkhd, 0)             // reserved2
	tkhd.Write(make([]byte, 36)) // matrix
	putU32(&tkhd, 0x00480000)    // width
	putU32(&tkhd, 0x00480000)    // height
	writeFullBox(&trak, "tkhd", 0, 0x000003, tkhd.Bytes())

	var mdia bytes.Buffer
	// mdhd
	var mdhd bytes.Buffer
	putU32(&mdhd, 0)
	putU32(&mdhd, 0)
	putU32(&mdhd, tr.Timescale)
	putU32(&mdhd, uint32(tr.Duration))
	mdhd.Write([]byte{0x55, 0xC4, 0, 0}) // language und + quality
	writeFullBox(&mdia, "mdhd", 0, 0, mdhd.Bytes())

	// hdlr
	var hdlr bytes.Buffer
	putU32(&hdlr, 0)
	hdlr.WriteString(fourCC(tr.Handler))
	hdlr.Write(make([]byte, 12))
	hdlr.WriteString(tr.Handler + " handler\x00")
	writeFullBox(&mdia, "hdlr", 0, 0, hdlr.Bytes())

	var minf bytes.Buffer
	mh := "vmhd"
	if tr.Handler == "soun" {
		mh = "smhd"
	}
	writeFullBox(&minf, mh, 0, 1, make([]byte, 4))
	var url bytes.Buffer
	writeFullBox(&url, "url ", 0, 1, nil)
	var dref bytes.Buffer
	putU32(&dref, 1)
	dref.Write(url.Bytes())
	var dinf bytes.Buffer
	writeFullBox(&dinf, "dref", 0, 0, dref.Bytes())
	writeRawBox(&minf, "dinf", dinf.Bytes())

	if err := writeStbl(&minf, tr, items); err != nil {
		return err
	}
	writeRawBox(&mdia, "minf", minf.Bytes())
	writeRawBox(&trak, "mdia", mdia.Bytes())
	writeRawBox(out, "trak", trak.Bytes())
	return nil
}

// writeStbl emits sample tables describing exactly the mapped items.
func writeStbl(out *bytes.Buffer, tr *demux.Track, items []timeline.MappedItem) error {
	var stbl bytes.Buffer

	// stsd: reproduce the original sample entry bytes verbatim.
	var stsd bytes.Buffer
	putU32(&stsd, 1)
	stsd.Write(tr.CodecConfig)
	writeFullBox(&stbl, "stsd", 0, 0, stsd.Bytes())

	// stts: group consecutive equal durations.
	var stts bytes.Buffer
	entries := sttsEntries(items)
	putU32(&stts, uint32(len(entries)))
	for _, e := range entries {
		putU32(&stts, e.count)
		putU32(&stts, e.delta)
	}
	writeFullBox(&stbl, "stts", 0, 0, stts.Bytes())

	// stsc: all samples in one chunk.
	var stsc bytes.Buffer
	putU32(&stsc, 1)
	putU32(&stsc, 1)
	putU32(&stsc, uint32(len(items)))
	putU32(&stsc, 1)
	writeFullBox(&stbl, "stsc", 0, 0, stsc.Bytes())

	// stco: single offset placeholder patched by buildContainer.
	var stco bytes.Buffer
	putU32(&stco, 1)
	putU32(&stco, 0)
	writeFullBox(&stbl, "stco", 0, 0, stco.Bytes())

	// stsz.
	var stsz bytes.Buffer
	putU32(&stsz, 0)
	putU32(&stsz, uint32(len(items)))
	for _, it := range items {
		if len(it.Payload) > media.MaxSampleBytes {
			return media.NewErrorAt(media.StageRemux, media.CodeLimitExceeded,
				tr.TrackID, it.SrcRange.Start, "sample exceeds maximum size")
		}
		putU32(&stsz, uint32(len(it.Payload)))
	}
	writeFullBox(&stbl, "stsz", 0, 0, stsz.Bytes())

	// stss: only when not every sample is a sync sample.
	var syncNums []uint32
	for i, it := range items {
		if it.Sync {
			syncNums = append(syncNums, uint32(i+1))
		}
	}
	if len(syncNums) != len(items) && len(syncNums) > 0 {
		var stss bytes.Buffer
		putU32(&stss, uint32(len(syncNums)))
		for _, n := range syncNums {
			putU32(&stss, n)
		}
		writeFullBox(&stbl, "stss", 0, 0, stss.Bytes())
	}

	writeRawBox(out, "stbl", stbl.Bytes())
	return nil
}

type sttsEntry struct{ count, delta uint32 }

// sttsEntries run-length encodes sample durations preserving order.
func sttsEntries(items []timeline.MappedItem) []sttsEntry {
	var out []sttsEntry
	for _, it := range items {
		d := uint32(it.Duration)
		if n := len(out); n > 0 && out[n-1].delta == d {
			out[n-1].count++
			continue
		}
		out = append(out, sttsEntry{count: 1, delta: d})
	}
	return out
}

// writeMvhd emits a version-0 movie header.
func writeMvhd(out *bytes.Buffer, timescale uint32, duration int64) {
	var p bytes.Buffer
	putU32(&p, 0)
	putU32(&p, 0)
	putU32(&p, timescale)
	putU32(&p, uint32(duration))
	putU32(&p, 0x00010000) // rate
	p.Write([]byte{0x01, 0x00})
	p.Write(make([]byte, 10))
	p.Write(make([]byte, 36))
	p.Write(make([]byte, 24))
	putU32(&p, 2) // next track ID
	writeFullBox(out, "mvhd", 0, 0, p.Bytes())
}

func fourCC(s string) string {
	for len(s) < 4 {
		s += " "
	}
	return s[:4]
}
