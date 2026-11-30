package fixture

import (
	"mediacore/internal/ebml"
)

// Generate returns the bytes for the named fixture case.
func Generate(name string) []byte {
	switch name {
	case CaseValid:
		return Build(DefaultSpec())
	case CaseUnknownLength:
		s := DefaultSpec()
		s.UnknownSegment = true
		return Build(s)
	case CaseSilence:
		// Digital-zero blocks: the validator must emit a silence interval with
		// start/end times and a handling conclusion rather than hide it in an
		// overall average.
		s := DefaultSpec()
		s.MaterialUID = "mat-silence"
		s.MetaSeed = "meta-silence"
		s.Silence = true
		return Build(s)
	case CaseClipping:
		// Full-scale blocks: clipping intervals must be flagged and the
		// true-peak limiter applied before validation.
		s := DefaultSpec()
		s.MaterialUID = "mat-clipping"
		s.MetaSeed = "meta-clipping"
		s.Clipping = true
		return Build(s)
	case CaseTruncatedVINT:
		return truncatedVINT()
	case CaseOutOfBounds:
		return outOfBounds()
	case CaseDuplicate:
		return duplicateBlock()
	case CaseReplace:
		// A replacement shares the MaterialUID but changes every logical scope.
		s := DefaultSpec()
		s.MetaSeed = "meta-v2"
		s.Rate = 48000
		s.Channels = 2
		s.BlocksPerTrack = 5
		return Build(s)
	case CaseMetadataChange:
		// Same framing/container; only the descriptive metadata changes.
		s := DefaultSpec()
		s.MetaSeed = "meta-v9"
		return Build(s)
	case CaseContainerChange:
		// Same material and metadata seed; reframed with unknown-length segment.
		s := DefaultSpec()
		s.UnknownSegment = true
		return Build(s)
	default:
		return nil
	}
}

// truncatedVINT emits a valid ID followed by a size VINT whose declared width
// runs past the end of the document.
func truncatedVINT() []byte {
	var b Builder
	b.Element(ebml.IDEBMLHeader, []byte{0x01})
	// Segment ID then a size octet 0x1A (claims 4 width) with no following bytes.
	b.writeRaw(ebml.EncodeElementID(ebml.IDSegment))
	b.writeRaw([]byte{0x1A})
	return b.Bytes()
}

// outOfBounds emits an Info element whose declared size overruns the document.
func outOfBounds() []byte {
	var b Builder
	b.writeRaw(ebml.EncodeElementID(ebml.IDSegment))
	// Declare a large body and then provide far fewer bytes.
	b.writeRaw(ebml.EncodeVINT(64))
	var inner Builder
	inner.Element(ebml.IDTimestampScale, uintBody(1_000_000))
	b.writeRaw(inner.Bytes()) // well under the declared 64-byte body
	return b.Bytes()
}

// duplicateBlock builds a valid document then appends a second identical block
// at the same track/timecode inside an extra cluster.
func duplicateBlock() []byte {
	s := DefaultSpec()
	s.BlocksPerTrack = 1
	base := Build(s)
	var extra Builder
	var cb Builder
	cb.Element(ebml.IDTimecode, uintBody(0)) // same base timecode as track 1's first
	pcm := tonePCM(int(s.Rate), int(s.Rate/10), 340, 4000)
	cb.Element(ebml.IDSimpleBlock, block(1, 0, pcm)) // rel 0 -> same absolute ticks
	extra.Element(ebml.IDCluster, cb.Bytes())
	// The duplicate must live inside the same Segment; rebuild with an added
	// cluster by splicing before the final segment boundary is complex, so we
	// emit a second known-size Segment containing the duplicate cluster.
	var seg Builder
	seg.Element(ebml.IDCluster, cb.Bytes())
	var wrap Builder
	wrap.Element(ebml.IDSegment, seg.Bytes())
	return append(base, wrap.Bytes()...)
}
