package fixture

// slot chooses a deterministic segment index for a fault class. High-rep faults
// never land before index 2 so an interrupt-after high:2 run ends cleanly.
func slot(kind FaultKind, n int, seed int64) (string, int) {
	j := int(seed % 2)
	switch kind {
	case FaultGap:
		return "low", (2 + j) % n
	case FaultTruncated:
		return "low", (4 + j) % n
	case FaultTfdtBackstep:
		return "high", 3 + j
	case FaultChecksum:
		return "high", (4 + (j+1)%2) % n
	default:
		return "low", 0
	}
}

func injectFaults(b *Bundle, seed int64, n int, inject []FaultKind) {
	for _, kind := range inject {
		repName, idx := slot(kind, n, seed)
		si := b.segmentIndex(repName, idx)
		seg := &b.Segments[si]
		f := Fault{
			Kind: kind, Representation: repName,
			File: seg.Name, ExpectedSeq: seg.Sequence, ActualSeq: seg.Sequence,
			TfdtRaw: seg.TfdtRaw,
		}
		switch kind {
		case FaultGap:
			applyGap(b, repName, idx, &f)
		case FaultTfdtBackstep:
			applyBackstep(b, repName, idx, &f)
		case FaultTruncated:
			applyTruncated(b, seg, &f)
		case FaultChecksum:
			applyChecksum(seg, &f)
		}
		b.Faults = append(b.Faults, f)
	}
}

func (b *Bundle) segmentIndex(rep string, idx int) int {
	for i := range b.Segments {
		if b.Segments[i].Rep.Name == rep && b.Segments[i].Index == idx {
			return i
		}
	}
	panic("fixture: segment slot not found")
}

// applyGap bumps the sequence number at idx by one and shifts every later
// segment of the same representation to preserve a monotonic series with one
// missing number.
func applyGap(b *Bundle, rep string, idx int, f *Fault) {
	for i := range b.Segments {
		s := &b.Segments[i]
		if s.Rep.Name != rep || s.Index < idx {
			continue
		}
		if s.Index == idx {
			f.Offset = locateMoof(s.Data)
			f.BoxType = "moof"
			f.ActualSeq = s.Sequence + 1
			f.Interval = Interval{From: f.Offset, To: f.Offset + 1}
		}
		rebuildSequence(s, s.Sequence+1)
	}
}

// applyBackstep rewrites the target segment's tfdt to one full step below its
// predecessor, guaranteeing a strict, observable regression.
func applyBackstep(b *Bundle, rep string, idx int, f *Fault) {
	prev := b.Segments[b.segmentIndex(rep, idx-1)]
	cur := &b.Segments[b.segmentIndex(rep, idx)]
	step := cur.TfdtRaw - prev.TfdtRaw
	f.PrevTfdtRaw = prev.TfdtRaw
	f.TfdtRaw = prev.TfdtRaw - step
	f.Offset = locateMoof(cur.Data)
	f.BoxType = "moof"
	f.Interval = Interval{From: f.Offset, To: f.Offset + 1}
	cur.Data = buildSegment(cur.Rep, cur.Sequence, f.TfdtRaw, uint32(step), payloadOf(cur.Data))
	cur.TfdtRaw = f.TfdtRaw
}

// applyTruncated cuts the last 8 bytes of the file so mdat's declared size
// runs past EOF; the reported offset is the mdat header.
func applyTruncated(b *Bundle, seg *SegmentFile, f *Fault) {
	mdatOff := locateMdat(seg.Data)
	f.Offset = mdatOff
	f.BoxType = "mdat"
	f.Interval = Interval{From: mdatOff, To: int64(len(seg.Data))}
	seg.Data = seg.Data[:len(seg.Data)-8]
}

// applyChecksum flips one payload byte while leaving the checksum sidecar at
// the original payload's hash, producing a verifiable mismatch. The recorded
// offset is the mdat payload start, which is the interval start reported by
// the verifier so fixture and scan offsets compare equal.
func applyChecksum(seg *SegmentFile, f *Fault) {
	mdatOff := locateMdat(seg.Data)
	payloadStart := mdatOff + 8
	pos := int(payloadStart) + int(seg.SeedByte())
	seg.Data[pos] ^= 0xFF
	f.Offset = payloadStart
	f.BoxType = "mdat"
	f.Interval = Interval{From: payloadStart, To: int64(len(seg.Data))}
}

func rebuildSequence(s *SegmentFile, newSeq uint32) {
	dur := payloadDuration(s)
	s.Data = buildSegment(s.Rep, newSeq, s.TfdtRaw, dur, payloadOf(s.Data))
	s.Sequence = newSeq
}
