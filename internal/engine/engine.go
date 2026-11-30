// Package engine is the media-processing kernel: it drives the RTP
// reorderer, the TS scanner, continuity and PCR analysis and PSI assembly
// over one rendition stream, checkpoints complete state in blocks, and on
// resume trusts verified blocks while recomputing the first damaged block
// and everything after it.
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"tsregress/internal/fault"
	"tsregress/internal/fixture"
	"tsregress/internal/index"
	"tsregress/internal/psi"
	"tsregress/internal/rtp"
	"tsregress/internal/ts"
)

// Options configure one run.
type Options struct {
	// Capture is the RTP-wrapped arrival stream.
	Capture *fixture.Capture
	// Dir is where the checkpoint index lives.
	Dir string
	// CheckpointEvery is the number of input packets per checkpoint block.
	CheckpointEvery int
	// Resume continues from a verified checkpoint when possible.
	Resume bool
	// PreviousState is the summary of the run this one resumes. When the
	// checkpoint covers the whole input, the resumed summary is rebuilt
	// from it instead of losing the counters to a zero-work pass.
	PreviousState *Summary
	// InjectCorruption damages one committed block after a clean pass so
	// the resume path has something to recover from.
	InjectCorruption bool
}

// Summary is the deterministic result of a run.
type Summary struct {
	Rendition      string        `json:"rendition"`
	PacketTotal    uint64        `json:"rtp_packets_total"`
	RTPReceived    uint64        `json:"rtp_received"`
	RTPCommitted   uint64        `json:"rtp_committed"`
	RTPDuplicates  uint64        `json:"rtp_duplicates"`
	RTPReordered   uint64        `json:"rtp_reordered"`
	RTPLost        uint64        `json:"rtp_lost"`
	RTPLate        uint64        `json:"rtp_late"`
	TSPackets      uint64        `json:"ts_packets"`
	SyncErrors     uint64        `json:"ts_sync_errors"`
	Truncated      uint64        `json:"ts_truncated"`
	CCDuplicates   uint64        `json:"cc_duplicates"`
	CCGaps         uint64        `json:"cc_gaps"`
	CCJumps        uint64        `json:"cc_jumps"`
	GapPackets     uint64        `json:"cc_gap_packets"`
	PCRCount       uint64        `json:"pcr_count"`
	PCRWraps       uint64        `json:"pcr_wraps"`
	PCRRegressions uint64        `json:"pcr_regressions"`
	PCROverflows   uint64        `json:"pcr_overflows"`
	PSIVersions    int           `json:"psi_versions"`
	PSICRCErrors   int           `json:"psi_crc_errors"`
	Anomalies      int           `json:"anomaly_intervals"`
	Events         []fault.Event `json:"events"`
	// PIDs maps "video" and "audio" to the elementary PIDs the active PMT
	// named, so anomalies can be attributed to a track.
	PIDs map[string]int `json:"pids,omitempty"`
	// Bytes read for this run. On a resume this covers only the input after
	// the restored checkpoint, which is the point of checkpoints.
	BytesRead int64 `json:"bytes_read"`
	// Checkpoint accounting.
	BlocksTotal      int  `json:"blocks_total"`
	BlocksTrusted    int  `json:"blocks_trusted"`
	BlocksRecomputed int  `json:"blocks_recomputed"`
	Resumed          bool `json:"resumed"`
	IndexCorrupt     bool `json:"index_corrupt"`
	// Digest is a stable hash of the deterministic fields and the sorted
	// anomaly list. A resumed run and a full rerun must agree.
	Digest string `json:"digest"`
}

// Run executes one rendition and returns its summary.
func Run(opts Options) (*Summary, error) {
	if opts.CheckpointEvery <= 0 {
		opts.CheckpointEvery = 64
	}
	capBytes, err := json.Marshal(opts.Capture)
	if err != nil {
		return nil, err
	}
	inputHash := index.HashInput(capBytes)
	store, err := index.NewStore(opts.Dir, opts.CheckpointEvery, inputHash)
	if err != nil {
		return nil, err
	}

	sum := &Summary{Rendition: opts.Capture.Rendition, PacketTotal: uint64(len(opts.Capture.Packets))}
	det := &detector{capture: opts.Capture, sum: sum}

	start := 0
	if opts.Resume {
		vr := store.Verify()
		switch {
		case vr.ManifestMissing:
			// First run into this directory: nothing to resume, and
			// nothing is wrong.
		case vr.ManifestCorrupt:
			// Nothing can be trusted. A full rerun is the only safe answer;
			// the summary records why.
			sum.IndexCorrupt = true
			_ = store.RemoveBlocksFrom(0)
		case len(vr.Recompute) == 0:
			sum.BlocksTotal = len(vr.Manifest.Entries)
			sum.BlocksTrusted = vr.Trusted
			sum.Resumed = true
			if err := det.restoreFrom(store, vr, vr.Trusted-1); err != nil {
				return nil, err
			}
			start = int(det.resumeOrdinal)
		default:
			sum.BlocksTotal = len(vr.Manifest.Entries)
			sum.BlocksTrusted = vr.Trusted
			sum.BlocksRecomputed = len(vr.Recompute)
			sum.Resumed = vr.Trusted > 0
			// Recompute from the last trusted block's boundary.
			if vr.Trusted > 0 {
				if err := det.restoreFrom(store, vr, vr.Trusted-1); err != nil {
					return nil, err
				}
				start = int(det.resumeOrdinal)
			}
			if err := store.RemoveBlocksFrom(vr.Recompute[0]); err != nil {
				return nil, err
			}
		}
	}

	if start > len(opts.Capture.Packets) {
		start = len(opts.Capture.Packets)
	}
	for _, p := range opts.Capture.Packets[start:] {
		if p.Offset < 0 {
			continue
		}
		if end := p.Offset + int64(len(p.Payload)) + 12; end > sum.BytesRead {
			sum.BytesRead = end
		}
	}
	if err := det.run(opts.Capture.Packets[start:], store, uint64(start)); err != nil {
		return nil, err
	}

	// The checkpoint chain is finalised only after every block exists.
	if err := det.commitAll(store); err != nil {
		return nil, err
	}
	if vr := store.Verify(); vr.Manifest != nil {
		sum.BlocksTotal = len(vr.Manifest.Entries)
		if !sum.Resumed {
			sum.BlocksTrusted = vr.Trusted
		}
	}

	if opts.InjectCorruption && !sum.IndexCorrupt && sum.BlocksTotal > 1 {
		// Damage a committed block; the next resumed pass must detect and
		// recompute it rather than trusting it.
		_ = store.CorruptBlockForTest(1)
	}

	sum.Anomalies = len(det.events)
	sum.Events = append([]fault.Event(nil), det.events...)
	sort.Stable(fault.List(sum.Events))
	sum.fill(det)
	if sum.Resumed && len(opts.Capture.Packets) == start && opts.PreviousState != nil {
		// The checkpoint covered the whole input; the counters are the
		// stored run's, not a zero-work pass's.
		mergeCounters(sum, opts.PreviousState)
		sum.fillPartial(det)
	}
	if sum.PIDs == nil {
		sum.PIDs = map[string]int{}
	}
	sum.Digest = Digest(sum)
	return sum, nil
}

// stampNew places events that carry an input ordinal but no media time on
// the shared timeline by interpolating between accepted PCR samples. Events
// from the RTP and continuity layers have no clock of their own, and without
// a position they could not be attached to a fragment interval. Stamping
// happens when an event is drained into a checkpoint, so a stored event is
// already final and a resumed run does not need to restamp it.
func (d *detector) stampNew(evs []fault.Event) {
	samples := d.pcr.Samples()
	if len(samples) < 2 {
		return
	}
	for i := range evs {
		e := &evs[i]
		if e.TimeKnown || e.Source == fault.SourcePCR {
			continue
		}
		lo, hi := -1, -1
		for k := range samples {
			if samples[k].Ordinal <= e.Ordinal {
				lo = k
			}
			if samples[k].Ordinal >= e.Ordinal {
				hi = k
				break
			}
		}
		// A wrap sample is the only place the unwrapped clock jumps by most
		// of its modulus; interpolating across it would place an event
		// millions of seconds away. Fall back to the nearest sample instead.
		if lo >= 0 && hi >= 0 && lo != hi && !acrossWrap(samples[lo], samples[hi]) {
			a, b := samples[lo], samples[hi]
			order := int64(b.Ordinal - a.Ordinal)
			if order <= 0 {
				continue
			}
			e.TimeNS = a.TimeNS + (b.TimeNS-a.TimeNS)*int64(e.Ordinal-a.Ordinal)/order
			e.TimeKnown = true
			continue
		}
		switch {
		case lo >= 0:
			e.TimeNS = samples[lo].TimeNS
			e.TimeKnown = true
		case hi >= 0:
			e.TimeNS = samples[hi].TimeNS
			e.TimeKnown = true
		}
	}
}

// acrossWrap reports whether b follows a clock wrap within an ordinal
// interval short enough that linear interpolation would be meaningless.
func acrossWrap(a, b ts.PCRSample) bool {
	return b.Kind == "wrap" && b.TimeNS-a.TimeNS > 10*int64(1e9)
}

// mergeCounters copies the deterministic counters from a fully checkpointed
// run into the resumed one.
func mergeCounters(dst, src *Summary) {
	dst.RTPReceived, dst.RTPCommitted = src.RTPReceived, src.RTPCommitted
	dst.RTPDuplicates, dst.RTPReordered = src.RTPDuplicates, src.RTPReordered
	dst.RTPLost, dst.RTPLate = src.RTPLost, src.RTPLate
	dst.TSPackets, dst.SyncErrors, dst.Truncated = src.TSPackets, src.SyncErrors, src.Truncated
	dst.CCDuplicates, dst.CCGaps = src.CCDuplicates, src.CCGaps
	dst.CCJumps, dst.GapPackets = src.CCJumps, src.GapPackets
	dst.PCRCount, dst.PCRWraps = src.PCRCount, src.PCRWraps
	dst.PCRRegressions, dst.PCROverflows = src.PCRRegressions, src.PCROverflows
	dst.PSIVersions, dst.PSICRCErrors = src.PSIVersions, src.PSICRCErrors
	dst.BytesRead = 0
}

// fillPartial fills the counters that a zero-work resumed pass can still
// derive from its restored analyzers.
func (s *Summary) fillPartial(d *detector) {
	s.PIDs = map[string]int{}
	if p := d.psi.ActiveProgram(); p != 0 {
		if pid := d.psi.ActiveVideoPID(p); pid > 0 {
			s.PIDs["video"] = pid
		}
		if pid := d.psi.ActiveAudioPID(p); pid > 0 {
			s.PIDs["audio"] = pid
		}
	}
	if _, ok := s.PIDs["video"]; !ok {
		s.PIDs["video"] = d.pcr.PID()
	}
}

// detector holds the live subsystem state for one rendition.
type detector struct {
	capture *fixture.Capture
	reord   *rtp.Reorderer
	scan    *ts.Scanner
	cc      *ts.Continuity
	pcr     *ts.PCRAnalyzer
	psi     *psi.Assembler
	sum     *Summary
	events  []fault.Event
	// eventMark is the number of events already stored in a checkpoint.
	// Everything after it is the next block's delta, which keeps each block
	// bounded by the work done since the previous one.
	eventMark int
	// parsed counts transport packets delivered to the analyzers.
	parsed uint64
	// resumeOrdinal is the first input packet a restored run must consume.
	resumeOrdinal uint64
	// emittedPos tracks the highest input ordinal already turned into a
	// checkpoint so a block is never written twice.
	emittedPos uint64
}

func (d *detector) init() {
	if d.reord != nil {
		return
	}
	d.reord = rtp.New(rtp.Options{})
	d.scan = ts.NewScanner(ts.ScanOptions{})
	d.cc = ts.NewContinuity(ts.ScanOptions{})
	d.pcr = ts.NewPCRAnalyzer(0x100, ts.ScanOptions{})
	d.psi = psi.NewAssembler(psi.Options{})
}

// run consumes packets from startOrdinal, checkpointing at packet
// boundaries.
func (d *detector) run(packets []fixture.RTPPacket, store *index.Store, startOrdinal uint64) error {
	d.init()
	for _, p := range packets {
		raw, err := fixture.MarshalRTP(p)
		if err != nil {
			continue
		}
		rp, ev := rtp.Parse(p.Ordinal, p.Offset, raw)
		if ev != nil {
			d.events = append(d.events, *ev)
		} else {
			rp.BitrateBPS = p.BitrateBPS
			for _, out := range d.reord.Push(rp) {
				d.consumeTS(out.Payload)
			}
		}
		next := p.Ordinal + 1
		if next%uint64(store.BlockSize()) == 0 {
			if err := d.checkpoint(store, next); err != nil {
				return err
			}
		}
	}
	for _, out := range d.reord.Flush() {
		d.consumeTS(out.Payload)
	}
	for _, p := range d.scan.Close() {
		d.observe(p)
	}
	d.drainEvents()
	// A final checkpoint marks end of input so a resumed run can stop.
	total := uint64(len(d.capture.Packets))
	if err := d.checkpoint(store, total); err != nil {
		return err
	}
	return nil
}

// consumeTS feeds committed transport bytes through the scanner and into
// every analyzer.
func (d *detector) consumeTS(payload []byte) {
	for _, p := range d.scan.Feed(payload) {
		d.observe(p)
		d.parsed++
	}
}

func (d *detector) observe(p ts.Packet) {
	d.cc.Observe(p)
	if p.PCRKnown {
		if d.pcr.AdoptPID(p.PID) || d.pcr.PID() == p.PID {
			d.pcr.Observe(p)
		}
	}
	if p.SyncOK && p.HasPayload && p.Scrambled() == 0 {
		d.psi.FeedSection(p.PID, p.Payload, p.PUSI, p.HasAdapt && p.Discontinuity, p.Ordinal, p.Offset)
	}
}

// checkpoint serializes the full pipeline state at the boundary that begins
// at input ordinal next.
func (d *detector) checkpoint(store *index.Store, next uint64) error {
	if next <= d.emittedPos {
		return nil
	}
	if d.scan.Buffered() != 0 || d.psi.Pending() != 0 {
		// The snapshot would have to carry a partial packet or section.
		// Skip this boundary; the next one will be clean because sections
		// and packets complete within a few packets.
		d.emittedPos = next
		return nil
	}
	d.drainEvents()
	snap, err := d.snapshot(next)
	if err != nil {
		return err
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	// Number the block by the last input packet it covers, so the
	// boundary at a multiple of the block size and a final end-of-input
	// boundary cannot collide on the same file.
	n := int((next - 1) / uint64(store.BlockSize()))
	if _, err := store.WriteRawBlock(n, next, next, len(snap.Events), b); err != nil {
		return err
	}
	d.eventMark = len(d.events)
	d.emittedPos = next
	return nil
}

// drainEvents moves anomaly events out of the analyzers and the reorderer's
// event log into the engine's combined list. Each source clears on drain, so
// every event appears exactly once in every snapshot.
func (d *detector) drainEvents() {
	d.events = d.reord.EmitNew(d.events)
	d.events = d.scan.EmitNew(d.events)
	d.events = d.cc.EmitNew(d.events)
	d.events = d.pcr.EmitNew(d.events)
	d.events = d.psi.EmitNew(d.events)
	if n := len(d.events) - d.eventMark; n > 0 {
		d.stampNew(d.events[d.eventMark:])
	}
}

// commitAll writes the manifest with a freshly chained entry list covering
// every block present on disk.
func (d *detector) commitAll(store *index.Store) error {
	entries, err := EntriesFromDisk(store)
	if err != nil {
		return err
	}
	return store.Commit(entries)
}

// Digest hashes the deterministic summary fields and the sorted event list.
func Digest(s *Summary) string {
	type body struct {
		Rendition   string        `json:"rendition"`
		PacketTotal uint64        `json:"packet_total"`
		RTP         [6]uint64     `json:"rtp"`
		TS          [3]uint64     `json:"ts"`
		CC          [4]uint64     `json:"cc"`
		PCR         [4]uint64     `json:"pcr"`
		PSIVersions int           `json:"psi_versions"`
		PSICRC      int           `json:"psi_crc"`
		Anomalies   int           `json:"anomalies"`
		Events      []fault.Event `json:"events"`
	}
	b := body{
		Rendition: s.Rendition, PacketTotal: s.PacketTotal,
		RTP:         [6]uint64{s.RTPReceived, s.RTPCommitted, s.RTPDuplicates, s.RTPReordered, s.RTPLost, s.RTPLate},
		TS:          [3]uint64{s.TSPackets, s.SyncErrors, s.Truncated},
		CC:          [4]uint64{s.CCDuplicates, s.CCGaps, s.CCJumps, s.GapPackets},
		PCR:         [4]uint64{s.PCRCount, s.PCRWraps, s.PCRRegressions, s.PCROverflows},
		PSIVersions: s.PSIVersions, PSICRC: s.PSICRCErrors, Anomalies: s.Anomalies,
		Events: s.Events,
	}
	payload, _ := json.Marshal(b)
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// Counts fills the summary counters from the analyzers. It is called by the
// demo and tests after Run.
func (s *Summary) fill(d *detector) {
	rs := d.reord.Stats()
	s.RTPReceived, s.RTPCommitted = rs.Received, rs.Committed
	s.RTPDuplicates, s.RTPReordered = rs.Duplicates, rs.Reordered
	s.RTPLost, s.RTPLate = rs.Lost, rs.Late
	tr := d.scan.Result()
	s.TSPackets, s.SyncErrors, s.Truncated = tr.Packets, tr.SyncErrors, tr.Truncated
	cs := d.cc.Stats()
	s.CCDuplicates, s.CCGaps, s.CCJumps, s.GapPackets = cs.Duplicates, cs.Gaps, cs.Jumps, cs.GapPackets
	ps := d.pcr.Stats()
	s.PCRCount, s.PCRWraps = ps.Count, ps.Wraps
	s.PCRRegressions, s.PCROverflows = ps.Regressions, ps.Overflows
	s.PSIVersions = d.psi.VersionCount()
	s.PIDs = map[string]int{}
	if p := d.psi.ActiveProgram(); p != 0 {
		if pid := d.psi.ActiveVideoPID(p); pid > 0 {
			s.PIDs["video"] = pid
		}
		if pid := d.psi.ActiveAudioPID(p); pid > 0 {
			s.PIDs["audio"] = pid
		}
	}
	if _, ok := s.PIDs["video"]; !ok {
		s.PIDs["video"] = d.pcr.PID()
	}
	s.PSICRCErrors = countCode(d.events, fault.CodePSICRC)
}

func countCode(evs []fault.Event, code fault.Code) int {
	n := 0
	for _, e := range evs {
		if e.Code == code {
			n++
		}
	}
	return n
}

// EntriesFromDisk rebuilds manifest entries from every block file present,
// preserving bytes so a partial recomputation produces a coherent chain.
func EntriesFromDisk(store *index.Store) ([]index.Entry, error) {
	blocks, err := store.Blocks()
	if err != nil {
		return nil, err
	}
	var out []index.Entry
	for _, n := range blocks {
		data, err := store.LoadRawBlock(n)
		if err != nil {
			return nil, err
		}
		var snap snapshot
		if err := json.Unmarshal(data, &snap); err != nil {
			return nil, fmt.Errorf("engine: block %d: %w", n, err)
		}
		e, err := store.WriteRawBlock(n, snap.Ordinal, snap.Ordinal, len(snap.Events), data)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// restoreFrom loads the snapshot in block index i and installs it.
func (d *detector) restoreFrom(store *index.Store, vr index.VerifyResult, i int) error {
	if i < 0 || vr.Manifest == nil || i >= len(vr.Manifest.Entries) {
		d.init()
		return nil
	}
	// Replay the event delta of every trusted block so the restored run
	// continues the anomaly list rather than restarting it.
	var carried []fault.Event
	for k := 0; k <= i; k++ {
		data, err := store.LoadRawBlock(vr.Manifest.Entries[k].Block)
		if err != nil {
			return err
		}
		var prev snapshot
		if err := json.Unmarshal(data, &prev); err != nil {
			return err
		}
		evs, err := decodeEvents(prev.Events)
		if err != nil {
			return err
		}
		carried = append(carried, evs...)
	}
	data, err := store.LoadRawBlock(vr.Manifest.Entries[i].Block)
	if err != nil {
		return err
	}
	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	if err := snap.decode(); err != nil {
		return err
	}
	d.init()
	if err := d.reord.Restore(snap.RTP); err != nil {
		return err
	}
	if err := d.scan.Restore(snap.Scanner); err != nil {
		return err
	}
	if err := d.cc.Restore(snap.CC); err != nil {
		return err
	}
	if err := d.pcr.Restore(snap.PCR); err != nil {
		return err
	}
	if err := d.psi.Restore(snap.PSI); err != nil {
		return err
	}
	d.events = carried
	d.eventMark = len(carried)
	d.parsed = snap.Parsed
	d.resumeOrdinal = snap.Ordinal
	d.emittedPos = snap.Ordinal
	return nil
}
