package archive

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"sort"
)

// clusterCtx carries per-cluster facts collected while walking one Cluster.
type clusterCtx struct {
	idx       int
	info      ClusterInfo
	ticks     int64
	hasTicks  bool
	damaged   bool
	hasCRC    bool
	crcOff    int64
	crcEnd    int64
	crcExp    uint32
	blockFrom int
}

func (s *scanner) startCluster(off, dataStart int64, unknown bool) *clusterCtx {
	return &clusterCtx{
		idx:       len(s.res.Clusters),
		blockFrom: len(s.res.Blocks),
		info: ClusterInfo{
			Index: len(s.res.Clusters), Offset: off, DataStart: dataStart,
			UnknownSize: unknown, BlockFrom: len(s.res.Blocks),
		},
	}
}

// finishCluster seals a cluster: it assigns block ranges, the time span, and
// verifies the CRC-32 when the cluster carries one. A damaged cluster is
// never restorable as a unit.
func (s *scanner) finishCluster(c *clusterCtx, end int64, truncated bool) {
	if c == nil {
		return
	}
	info := c.info
	info.Truncated = truncated || c.damaged
	info.End = end
	info.BlockFrom = c.blockFrom
	info.BlockTo = len(s.res.Blocks)
	info.HasCRC = c.hasCRC
	info.CRCExpected = c.crcExp
	start, stop := int64(0), int64(0)
	first := true
	for i := c.blockFrom; i < len(s.res.Blocks); i++ {
		b := &s.res.Blocks[i]
		b.Cluster = c.idx
		if first || b.TimeNs < start {
			start = b.TimeNs
			first = false
		}
		if b.EndNs > stop {
			stop = b.EndNs
		}
	}
	if first {
		start = s.clusterStartNs(c.ticks)
		stop = start
	}
	if stop < start {
		stop = start
	}
	info.StartNs, info.EndNs = start, stop
	if info.Truncated {
		a := newAnomaly(CodeTruncatedBlock, StageScan, s.part, c.info.Offset, "cluster-boundary")
		a.Interval = Interval{Start: info.StartNs, End: info.EndNs}
		a.Expected = fmt.Sprintf("cluster payload through offset %d", end)
		a.Actual = fmt.Sprintf("input ends at %d", len(s.data))
		a.Message = fmt.Sprintf("cluster %d truncated; its blocks cannot be validated", c.idx)
		a.Recoverable = false
		s.res.Anomalies = append(s.res.Anomalies, a)
	}
	if c.hasCRC {
		from, to := c.crcEnd, end
		if !info.Truncated && from >= 0 && to <= int64(len(s.data)) && to > from {
			info.CRCActual = crc32.ChecksumIEEE(s.data[from:to])
			info.CRCOK = info.CRCActual == c.crcExp
		}
		if !info.Truncated && !info.CRCOK {
			a := newAnomaly(CodeChecksumMismatch, StageValidate, s.part, c.crcOff, "cluster-crc")
			a.Interval = Interval{Start: info.StartNs, End: info.EndNs}
			a.Expected = fmt.Sprintf("crc32=%08x", c.crcExp)
			a.Actual = fmt.Sprintf("crc32=%08x", info.CRCActual)
			a.Message = fmt.Sprintf("cluster %d checksum mismatch", c.idx)
			a.Recoverable = true
			s.res.Anomalies = append(s.res.Anomalies, a)
		}
	} else {
		info.CRCOK = true
	}
	s.res.Clusters = append(s.res.Clusters, info)
}

// clusterValid reports whether a cluster's payload may be copied. A cluster is
// copiable only when fully read, CRC-clean, and non-empty.
func clusterValid(cl ClusterInfo) bool {
	return !cl.Truncated && cl.CRCOK && cl.BlockTo > cl.BlockFrom
}

// block parses one SimpleBlock or Block payload.
func (s *scanner) block(h header, data []byte, cl *clusterCtx, blockGroup bool) {
	report := func(code ErrorCode, msg string) {
		a := s.anomaly(code, h.dataStart, msg)
		a.Recoverable = true
		if cl != nil {
			ns := s.clusterStartNs(cl.ticks)
			a.Interval = Interval{Start: ns, End: ns}
		}
		s.res.Anomalies = append(s.res.Anomalies, *a)
		s.damage(cl)
	}
	n := vintLen(firstByte(data))
	if n == 0 || len(data) < n+3 {
		report(CodeTruncatedBlock, fmt.Sprintf("block payload is %d bytes, need at least %d", len(data), n+3))
		return
	}
	var track uint64
	for i := 0; i < n; i++ {
		b := data[i]
		if i == 0 {
			b &= byte(0xFF >> uint(n))
		}
		track = track<<8 | uint64(b)
	}
	rel := int16(binary.BigEndian.Uint16(data[n : n+2]))
	flags := data[n+2]
	if cl == nil {
		report(CodeBadBlock, "block outside a cluster")
		return
	}
	if !cl.hasTicks {
		report(CodeBadClock, "block precedes the cluster timecode")
		return
	}
	ns, err := TimeNs(uint64(cl.ticks), rel, s.scale)
	if err != nil {
		code := CodeBadClock
		if err == ErrClockOverflow {
			code = CodeClockOverflow
		}
		report(code, err.Error())
		return
	}
	key := !blockGroup && flags&0x80 != 0
	frame := data[n+3:]
	b := Block{
		Track: track, TimeNs: ns, EndNs: ns, Keyframe: key,
		Offset: h.dataStart, Size: len(data), Cluster: len(s.res.Clusters),
	}
	if lacing := flags & 0x06; lacing != 0 {
		report(CodeLacingUnsupported, fmt.Sprintf("lacing mode 0x%02x on track %d", lacing, track))
	} else {
		b.Frame = append([]byte(nil), frame...)
		b.FrameSHA = sha256.Sum256(frame)
	}
	if dur, ok := s.durs[track]; !ok {
		report(CodeBadBlock, fmt.Sprintf("block references unknown track %d", track))
	} else if dur > 0 && ns <= 1<<62-dur {
		b.EndNs = ns + dur
	}
	s.res.Blocks = append(s.res.Blocks, b)
	if b.EndNs > s.res.MaxTimeNs {
		s.res.MaxTimeNs = b.EndNs
	}
}

func firstByte(b []byte) byte {
	if len(b) == 0 {
		return 0
	}
	return b[0]
}

func (s *scanner) clusterStartNs(ticks int64) int64 {
	ns, err := TicksToNanos(ticks, s.scale)
	if err != nil {
		return 0
	}
	return ns
}

// ValidateMedia checks every parsed block against its cluster's integrity and
// emits a per-block verdict. It is the validate stage's media step.
func ValidateMedia(res *ParseResult) {
	if res == nil {
		return
	}
	for i := range res.Blocks {
		b := &res.Blocks[i]
		b.Valid = false
		b.Reason = ""
		if b.Cluster < 0 || b.Cluster >= len(res.Clusters) {
			b.Reason = "structural"
			continue
		}
		cl := res.Clusters[b.Cluster]
		switch {
		case cl.Truncated:
			b.Reason = "truncated"
			continue
		case !cl.CRCOK:
			b.Reason = "checksum"
			continue
		case b.Frame == nil:
			b.Reason = "structural"
			continue
		}
		want := sha256.Sum256(b.Frame)
		if want != b.FrameSHA {
			// A digest mismatch means the frame bytes changed after parsing.
			// Record expected and actual so the manifest can show both.
			a := newAnomaly(CodeChecksumMismatch, StageValidate, "media", b.Offset, "frame-digest")
			a.Track = b.Track
			a.Interval = Interval{Start: b.TimeNs, End: b.EndNs}
			a.Expected = "sha256=" + HashHex(want[:])
			a.Actual = "sha256=" + HashHex(b.FrameSHA[:])
			a.Message = "block frame digest mismatch"
			a.Recoverable = true
			res.Anomalies = append(res.Anomalies, a)
			b.Reason = "digest"
			continue
		}
		b.Valid = true
	}
	SortAnomalies(res.Anomalies)
}

// SortBlocks defines the canonical block order used by restore and manifest.
func SortBlocks(bs []Block) {
	sort.SliceStable(bs, func(i, j int) bool {
		a, b := bs[i], bs[j]
		if a.TimeNs != b.TimeNs {
			return a.TimeNs < b.TimeNs
		}
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		return a.Offset < b.Offset
	})
}
