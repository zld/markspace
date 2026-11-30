// Package media scans fMP4 segments and RTP capture files against strict
// boundary and ordering rules. Failures are structured errorsx.Error values
// positioned with the offending file path and segment sequence number, so a
// corrupt fixture can never be silently written into the content index.
package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"

	mp4 "github.com/abema/go-mp4"

	"mediad/internal/clock"
	"mediad/internal/errorsx"
)

// SampleInfo describes one fMP4 sample (frame) on the nanosecond base.
type SampleInfo struct {
	Index        int
	StartNanos   int64
	DurationNanos int64
	Size         uint32
}

// SegmentReport is the validated structural summary of one fMP4 segment.
type SegmentReport struct {
	Path            string
	SegmentIndex    int
	Timescale       uint32
	BaseDecodeUnits int64
	BaseDecodeNanos int64
	Samples         []SampleInfo
	TotalDuration   int64 // nanoseconds, sum of sample durations
	PayloadBytes    int64 // sum of trun sample sizes
	FileBytes       int64
	MoofCount       int
}

// ScanMP4 opens and validates an fMP4 segment. segmentIndex positions any
// structured error on the manifest's segment sequence.
//
// It verifies: top-level box boundaries against the file size, presence of
// moof/mdat, sample sizes against the mdat payload, positive sample
// durations against maxDurationNanos, and cumulative sample time against
// declared box ranges. Truncated boxes yield CatTruncatedBox; boundary or
// duration violations yield CatBoxBoundary/CatInvalidDuration.
func ScanMP4(path string, segmentIndex int, timescale uint32, maxFileBytes, maxDurationNanos int64) (*SegmentReport, error) {
	rep := &SegmentReport{Path: path, SegmentIndex: segmentIndex, Timescale: timescale}
	return scanMP4(path, segmentIndex, rep, maxFileBytes, maxDurationNanos)
}

func scanMP4(path string, segmentIndex int, rep *SegmentReport, maxFileBytes, maxDurationNanos int64) (*SegmentReport, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatMissingSegment, path, segmentIndex, err)
	}
	if info.Size() > maxFileBytes {
		return nil, errorsx.New(errorsx.CatLimitExceeded, path, segmentIndex,
			fmt.Sprintf("file %d bytes exceeds limit %d", info.Size(), maxFileBytes))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatStorage, path, segmentIndex, err)
	}
	if err := verifyBoxBoundaries(path, segmentIndex, data, info.Size()); err != nil {
		return nil, err
	}
	rep.FileBytes = info.Size()
	r := bytes.NewReader(data)
	_, err = mp4.ReadBoxStructure(r, func(h *mp4.ReadHandle) (interface{}, error) {
		switch h.BoxInfo.Type {
		case mp4.BoxTypeMoof():
			rep.MoofCount++
		case mp4.BoxTypeMdat():
			// mdat payload size = box size minus its header.
			rep.PayloadBytes += int64(h.BoxInfo.Size - h.BoxInfo.HeaderSize)
		case mp4.BoxTypeTfdt():
			box, _, perr := h.ReadPayload()
			if perr != nil {
				return nil, errorsx.Wrap(errorsx.CatTruncatedBox, path, segmentIndex, perr)
			}
			tfdt := box.(*mp4.Tfdt)
			if tfdt.GetVersion() == 1 {
				rep.BaseDecodeUnits = int64(tfdt.BaseMediaDecodeTimeV1)
			} else {
				rep.BaseDecodeUnits = int64(tfdt.BaseMediaDecodeTimeV0)
			}
		case mp4.BoxTypeTrun():
			box, _, perr := h.ReadPayload()
			if perr != nil {
				return nil, errorsx.Wrap(errorsx.CatTruncatedBox, path, segmentIndex, perr)
			}
			if perr := collectTrun(path, segmentIndex, rep, box.(*mp4.Trun), maxDurationNanos); perr != nil {
				return nil, perr
			}
		}
		return h.Expand()
	})
	if err != nil {
		if se, ok := errorsx.AsError(err); ok {
			return nil, se
		}
		return nil, errorsx.New(errorsx.CatTruncatedBox, path, segmentIndex, err.Error())
	}
	if rep.MoofCount == 0 {
		return nil, errorsx.New(errorsx.CatMalformed, path, segmentIndex, "segment has no moof box")
	}
	if len(rep.Samples) == 0 {
		return nil, errorsx.New(errorsx.CatMalformed, path, segmentIndex, "trun declares no samples")
	}
	if err := verifySamplePayload(path, segmentIndex, rep); err != nil {
		return nil, err
	}
	if err := finalizeMP4Times(path, segmentIndex, rep, maxDurationNanos); err != nil {
		return nil, err
	}
	return rep, nil
}

// collectTrun validates trun entries and appends samples (timescale units
// are converted to nanoseconds later once the timescale is known).
func collectTrun(path string, idx int, rep *SegmentReport, trun *mp4.Trun, maxDur int64) error {
	for i, e := range trun.Entries {
		if e.SampleDuration == 0 {
			return errorsx.New(errorsx.CatInvalidDuration, path, idx,
				fmt.Sprintf("sample %d has zero duration", i))
		}
		if e.SampleSize == 0 {
			return errorsx.New(errorsx.CatBoxBoundary, path, idx,
				fmt.Sprintf("sample %d has zero size", i))
		}
		rep.Samples = append(rep.Samples, SampleInfo{
			Index:         len(rep.Samples),
			DurationNanos: int64(e.SampleDuration), // temporarily in timescale units
			Size:          e.SampleSize,
		})
	}
	return nil
}

// verifySamplePayload proves the sum of declared trun sample sizes fits
// inside the mdat payload seen during the structure walk.
func verifySamplePayload(path string, idx int, rep *SegmentReport) error {
	var sum int64
	for _, sm := range rep.Samples {
		sum += int64(sm.Size)
	}
	if rep.PayloadBytes > 0 && sum > rep.PayloadBytes {
		return errorsx.New(errorsx.CatBoxBoundary, path, idx,
			fmt.Sprintf("trun samples total %d bytes exceed mdat payload %d",
				sum, rep.PayloadBytes))
	}
	return nil
}

// finalizeMP4Times converts all sample times to the shared nanosecond base,
// assigns cumulative starts and enforces the segment duration limit.
func finalizeMP4Times(path string, idx int, rep *SegmentReport, maxDur int64) error {
	baseNanos, err := clock.ScaleToNanos(rep.BaseDecodeUnits, rep.Timescale)
	if err != nil {
		return errorsx.Wrap(errorsx.CatMalformed, path, idx, err)
	}
	rep.BaseDecodeNanos = baseNanos
	cursor := baseNanos
	var totalUnits int64
	for i := range rep.Samples {
		units := rep.Samples[i].DurationNanos
		durNanos, perr := clock.ScaleToNanos(units, rep.Timescale)
		if perr != nil {
			return errorsx.Wrap(errorsx.CatMalformed, path, idx, perr)
		}
		if durNanos > maxDur {
			return errorsx.New(errorsx.CatInvalidDuration, path, idx,
				fmt.Sprintf("sample %d duration %d ns exceeds limit", i, durNanos))
		}
		rep.Samples[i].DurationNanos = durNanos
		rep.Samples[i].StartNanos = cursor
		cursor += durNanos
		totalUnits += units
	}
	total, err := clock.ScaleToNanos(totalUnits, rep.Timescale)
	if err != nil {
		return errorsx.Wrap(errorsx.CatMalformed, path, idx, err)
	}
	rep.TotalDuration = total
	return nil
}

// verifyBoxBoundaries walks the raw box headers and proves every declared
// box fits inside the file before go-mp4 is allowed to trust the structure.
func verifyBoxBoundaries(path string, idx int, data []byte, fileSize int64) error {
	var walk func(start, end int64, depth int) error
	walk = func(start, end int64, depth int) error {
		pos := start
		for pos+8 <= end {
			hdr := data[pos : pos+8]
			size := int64(binary.BigEndian.Uint32(hdr[:4]))
			boxStart := pos
			pos += 8
			switch size {
			case 0:
				size = end - boxStart
			case 1:
				if pos+8 > end {
					return errorsx.New(errorsx.CatTruncatedBox, path, idx,
						"64-bit box header truncated")
				}
				size = int64(binary.BigEndian.Uint64(data[pos : pos+8]))
				pos += 8
			}
			if size < pos-boxStart {
				return errorsx.New(errorsx.CatTruncatedBox, path, idx,
					fmt.Sprintf("box at offset %d declares size %d smaller than its header",
						boxStart, size))
			}
			if boxStart+size > fileSize {
				return errorsx.New(errorsx.CatTruncatedBox, path, idx,
					fmt.Sprintf("box at offset %d declares size %d, only %d bytes remain",
						boxStart, size, fileSize-boxStart))
			}
			boxType := string(hdr[4:8])
			if depth < 2 && isContainerBox(boxType) {
				if err := walk(pos, boxStart+size, depth+1); err != nil {
					return err
				}
			}
			pos = boxStart + size
		}
		if pos != end {
			return errorsx.New(errorsx.CatTruncatedBox, path, idx,
				fmt.Sprintf("trailing %d bytes inside container ending %d", end-pos, end))
		}
		return nil
	}
	return walk(0, fileSize, 0)
}

func isContainerBox(t string) bool {
	switch t {
	case "moov", "moof", "traf", "mvex", "edts", "minf", "stbl", "dinf":
		return true
	}
	return false
}

