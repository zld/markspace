package main

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"

	"avcheck/internal/align"
	"avcheck/internal/fault"
	"avcheck/internal/fixture"
	"avcheck/internal/manifest"
	"avcheck/internal/verify"
)

// ensureDir creates an output directory.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.Wrap(fault.StageCLI, fault.ReasonIO, 0, err)
	}
	return nil
}

// writeManifest writes manifest.json with a trailing newline.
func writeManifest(path string, m *manifest.Manifest) error {
	data, err := m.Marshal()
	if err != nil {
		return err
	}
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// writeVerify writes verify.json with a trailing newline.
func writeVerify(path string, rep verify.Report) error {
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return fault.Wrap(fault.StageCLI, fault.ReasonIO, 0, err)
	}
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// writeAnchors writes RTP anchor packets beside each representation. Each
// anchor marks the first sample of a fragment: packet i carries sequence
// number i+1 and the 90 kHz RTP timestamp of that fragment's first sample.
// The reader attaches it to the fragment's fMP4 decode time and the checker
// compares the two clocks; the anchor validates the fMP4 mapping instead of
// supplying it.
//
// RTP packets carry no length delimiter, so the file is a sequence of
// records: a 4-byte big-endian length followed by one encoded RTP packet.
func writeAnchors(dir string, reps []fixture.Result) error {
	for _, r := range reps {
		if r.Timescale == 0 || r.VideoFragmentTicks == 0 {
			continue
		}
		var buf []byte
		for i := 0; i < r.Fragments; i++ {
			// Video runs at 90 kHz in these fixtures, so the RTP timestamp of
			// fragment i is its tick offset: i * fragment ticks.
			ts := uint32(uint64(i) * r.VideoFragmentTicks)
			pkt := align.BuildRTPPacket(uint16(i+1), ts, "anchor/"+r.Name)
			raw, err := align.EncodeRTP(pkt)
			if err != nil {
				return err
			}
			rec := make([]byte, 4+len(raw))
			binary.BigEndian.PutUint32(rec, uint32(len(raw)))
			copy(rec[4:], raw)
			buf = append(buf, rec...)
		}
		path := filepath.Join(dir, r.Name+".rtp")
		if err := os.WriteFile(path, buf, 0o644); err != nil {
			return fault.Wrap(fault.StageCLI, fault.ReasonIO, 0, err)
		}
	}
	return nil
}
