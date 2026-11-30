// Package verify independently re-reads the source container and the produced
// artifacts, then checks bitrate error, payload retention and timeline
// alignment. It never trusts the worker's metadata for those numbers.
package verify

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pion/rtp"
	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/container"
	"github.com/zld/rtx/internal/manifest"
	"github.com/zld/rtx/internal/worker"
)

// Tolerances are the acceptance thresholds.
type Tolerances struct {
	MaxBitrateErrorPct     float64
	MaxTimeErrorNS         int64
	MinPayloadRetentionPct float64
}

// DefaultTolerances match the task's acceptance criteria.
func DefaultTolerances() Tolerances {
	return Tolerances{MaxBitrateErrorPct: 5.0, MaxTimeErrorNS: 1_000_000, MinPayloadRetentionPct: 100.0}
}

// Report is the JSON emitted by `rtx verify`.
type Report struct {
	TargetBPS           int64   `json:"target_bps"`
	ActualBPS           int64   `json:"actual_bps"`
	BitrateErrorPct     float64 `json:"bitrate_error_pct"`
	PayloadRetentionPct float64 `json:"payload_retention_pct"`
	ManifestMaxErrorNS  int64   `json:"manifest_max_error_ns"`
	ReusedAssets        int     `json:"reused_assets"`

	ContentDigest   string   `json:"content_digest"`
	ContainerDigest string   `json:"container_digest"`
	Packets         int      `json:"packets"`
	PacketsChecked  int      `json:"packets_checked"`
	Pass            bool     `json:"pass"`
	Failures        []string `json:"failures,omitempty"`
}

// Check verifies dir against source using tol. reused counts assets reused by
// the preceding run; it is reported for operator visibility only.
func Check(sourcePath, dir string, targetBPS int64, reused int, tol Tolerances) (*Report, error) {
	asset, err := container.ReadFile(sourcePath, container.DefaultLimits())
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(sourcePath)
	if err != nil {
		return nil, err
	}
	dg, err := container.Compute(asset, raw)
	if err != nil {
		return nil, err
	}
	// The source timeline must be independently reproducible before the
	// artifacts are trusted. Rebuilding it here surfaces backward, wrap and
	// truncation faults with their track/sample location even when no output
	// was ever produced for this asset.
	timelines := map[uint32]*clock.Timeline{}
	for _, tr := range asset.Tracks {
		tl, err := rebuildTimeline(tr)
		if err != nil {
			return nil, err
		}
		timelines[tr.TrackID] = tl
	}
	man, err := manifest.Read(dir)
	if err != nil {
		return nil, &clock.Error{Kind: clock.ErrVerify, Sample: -1, Offset: 0, Detail: "manifest unreadable", Err: err}
	}
	if man.Content != dg.Content {
		return nil, &clock.Error{Kind: clock.ErrVerify, Sample: -1, Offset: 0,
			Detail: "manifest content digest does not match source"}
	}

	r := &Report{TargetBPS: targetBPS, ReusedAssets: reused,
		ContentDigest: dg.Content, ContainerDigest: dg.Container}

	var srcPayload int64
	var outPayload int64
	for _, tr := range asset.Tracks {
		for _, s := range tr.Samples {
			srcPayload += int64(len(s.Data))
		}
	}

	for _, tr := range asset.Tracks {
		tm, ok := findTrackMan(man, tr.TrackID)
		if !ok {
			r.Failures = append(r.Failures, fmt.Sprintf("track %d missing from manifest", tr.TrackID))
			continue
		}
		tracePath := filepath.Join(dir, worker.TraceFileName(tr.TrackID))
		pkts, err := readPackets(tracePath)
		if err != nil {
			r.Failures = append(r.Failures, fmt.Sprintf("track %d trace unreadable: %v", tr.TrackID, err))
			continue
		}
		r.Packets += len(pkts)
		perSample, wireBytes, err := validatePackets(tr, tm, pkts)
		if err != nil {
			r.Failures = append(r.Failures, err.Error())
			continue
		}
		r.PacketsChecked += len(pkts)
		outPayload += perSample
		if d := durationOf(tr); d > 0 {
			trBPS := wireBytes * 8 * int64(clock.NanosPerSecond) / d
			if trBPS > r.ActualBPS {
				r.ActualBPS = trBPS
			}
		}

		// Timeline check: recompute sample PTS from the container alone and
		// compare against each manifest checkpoint. Also confirm the RTP
		// timestamp recorded for each sample reproduces from its PTS, which
		// catches a manifest that agrees with itself but not with the wire.
		tl := timelines[tr.TrackID]
		maxErr := checkpointError(tl, tm)
		if maxErr > r.ManifestMaxErrorNS {
			r.ManifestMaxErrorNS = maxErr
		}
		if err := rtpTSAlignment(tl, tm, pkts); err != nil {
			r.Failures = append(r.Failures, err.Error())
		}
	}

	if srcPayload == 0 {
		r.Failures = append(r.Failures, "source has no payload")
	} else {
		r.PayloadRetentionPct = float64(outPayload) / float64(srcPayload) * 100
	}
	if targetBPS > 0 {
		r.BitrateErrorPct = float64(r.ActualBPS-targetBPS) / float64(targetBPS) * 100
	}
	if absf(r.BitrateErrorPct) > tol.MaxBitrateErrorPct {
		r.Failures = append(r.Failures, fmt.Sprintf("bitrate error %.2f%% exceeds %.1f%%",
			r.BitrateErrorPct, tol.MaxBitrateErrorPct))
	}
	if r.PayloadRetentionPct+1e-9 < tol.MinPayloadRetentionPct {
		r.Failures = append(r.Failures, fmt.Sprintf("payload retention %.2f%% below %.1f%%",
			r.PayloadRetentionPct, tol.MinPayloadRetentionPct))
	}
	if r.ManifestMaxErrorNS > tol.MaxTimeErrorNS {
		r.Failures = append(r.Failures, fmt.Sprintf("manifest time error %d ns exceeds %d ns",
			r.ManifestMaxErrorNS, tol.MaxTimeErrorNS))
	}
	if err := verifyArtifacts(dir, man); err != nil {
		r.Failures = append(r.Failures, err.Error())
	}
	r.Pass = len(r.Failures) == 0
	return r, nil
}

// validatePackets checks framing, sequence continuity, timestamp monotonicity
// and per-sample payload accounting. It returns the payload bytes matched to
// source samples and the total wire bytes.
func validatePackets(tr container.Track, tm manifest.TrackManifest, pkts []rtp.Packet) (int64, int64, error) {
	if len(pkts) == 0 {
		return 0, 0, fmt.Errorf("track %d: empty trace", tr.TrackID)
	}
	var wire int64
	perSample := make([]int64, len(tr.Samples))
	// Walk packets and attribute payload to the sample whose manifest index
	// matches the packet timestamp.
	byRTPTS := map[uint32]int{}
	for _, cp := range tm.Checkpoints {
		byRTPTS[cp.RTPTS] = cp.Index
	}
	var lastSeq uint16
	for i, p := range pkts {
		wire += int64(4 + len(p.Payload) + 12)
		if i > 0 && p.SequenceNumber != lastSeq+1 {
			return 0, 0, fmt.Errorf("track %d: sequence gap at packet %d: %d -> %d",
				tr.TrackID, i, lastSeq, p.SequenceNumber)
		}
		lastSeq = p.SequenceNumber
		if i > 0 && p.Timestamp < pkts[i-1].Timestamp {
			return 0, 0, fmt.Errorf("track %d: RTP timestamp moved backward at packet %d", tr.TrackID, i)
		}
		idx, ok := byRTPTS[p.Timestamp]
		if !ok {
			return 0, 0, fmt.Errorf("track %d: packet %d timestamp %d matches no manifest checkpoint",
				tr.TrackID, i, p.Timestamp)
		}
		perSample[idx] += int64(len(p.Payload))
	}
	var total int64
	for i, s := range tr.Samples {
		if int64(len(s.Data)) != perSample[i] {
			return 0, 0, fmt.Errorf("track %d sample %d: trace carries %d bytes, source has %d",
				tr.TrackID, i, perSample[i], len(s.Data))
		}
		total += perSample[i]
	}
	return total, wire, nil
}

func readPackets(path string) ([]rtp.Packet, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var out []rtp.Packet
	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		n := binary.BigEndian.Uint32(lenBuf[:])
		if n == 0 || n > 1<<20 {
			return nil, fmt.Errorf("invalid packet length %d", n)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		var p rtp.Packet
		if err := p.Unmarshal(buf); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func rebuildTimeline(tr container.Track) (*clock.Timeline, error) {
	durs := make([]uint64, len(tr.Samples))
	sizes := make([]int64, len(tr.Samples))
	raw := make([]uint64, len(tr.Samples))
	offs := make([]int64, len(tr.Samples))
	for i, s := range tr.Samples {
		durs[i] = uint64(s.DurationTicks)
		sizes[i] = int64(len(s.Data))
		raw[i] = uint64(s.RawDTSTicks)
		offs[i] = s.CompositionTicks
	}
	return clock.BuildTimeline(clock.TrackInput{TrackID: tr.TrackID, Timescale: tr.Timescale,
		WrapBits: 32, Durations: durs, Sizes: sizes, RawDTS: raw, CompositionOffsets: offs})
}

func checkpointError(tl *clock.Timeline, tm manifest.TrackManifest) int64 {
	var maxErr int64
	for _, cp := range tm.Checkpoints {
		if cp.Index < 0 || cp.Index >= len(tl.Samples) {
			return 1<<62 - 1
		}
		s := tl.Samples[cp.Index]
		d := s.PTS - cp.PTS
		if d < 0 {
			d = -d
		}
		if d > maxErr {
			maxErr = d
		}
	}
	return maxErr
}

// rtpTSAlignment checks every manifest checkpoint's RTP timestamp against the
// PTS-derived value at the manifest's declared clock rate, and confirms the
// packet stream actually carries that timestamp.
func rtpTSAlignment(tl *clock.Timeline, tm manifest.TrackManifest, pkts []rtp.Packet) error {
	if tm.ClockRate == 0 {
		return fmt.Errorf("track %d: manifest has no clock rate", tm.TrackID)
	}
	wireTS := map[uint32]bool{}
	for _, p := range pkts {
		wireTS[p.Timestamp] = true
	}
	first := true
	var base int64
	for _, cp := range tm.Checkpoints {
		if cp.Index < 0 || cp.Index >= len(tl.Samples) {
			return fmt.Errorf("track %d: checkpoint index %d out of range", tm.TrackID, cp.Index)
		}
		pts := tl.Samples[cp.Index].PTS
		if first {
			base = pts
			first = false
		}
		rel := pts - base
		if rel < 0 {
			continue // covered by the checkpoint comparison
		}
		want := uint32((uint64(rel)*uint64(tm.ClockRate) + uint64(clock.NanosPerSecond)/2) /
			uint64(clock.NanosPerSecond))
		if want != cp.RTPTS {
			return fmt.Errorf("track %d sample %d: manifest RTP ts %d but PTS implies %d",
				tm.TrackID, cp.Index, cp.RTPTS, want)
		}
		if !wireTS[cp.RTPTS] {
			return fmt.Errorf("track %d sample %d: no packet carries manifest RTP ts %d",
				tm.TrackID, cp.Index, cp.RTPTS)
		}
	}
	return nil
}

func findTrackMan(m *manifest.Manifest, id uint32) (manifest.TrackManifest, bool) {
	for _, t := range m.Tracks {
		if t.TrackID == id {
			return t, true
		}
	}
	return manifest.TrackManifest{}, false
}

func verifyArtifacts(dir string, m *manifest.Manifest) error {
	seen := map[string]bool{}
	for _, a := range m.Artifacts {
		if a.Name == manifest.Name {
			continue // the manifest is hashed by the CLI after write
		}
		sum, n, err := digestFile(filepath.Join(dir, a.Name))
		if err != nil {
			return fmt.Errorf("artifact %s unreadable: %w", a.Name, err)
		}
		if n != a.Bytes || sum != a.SHA256 {
			return fmt.Errorf("artifact %s digest mismatch", a.Name)
		}
		seen[a.Name] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if name == manifest.Name || seen[name] {
			continue
		}
		if e.IsDir() || (len(name) > 0 && name[0] == '.') {
			// Directories (notably the index) and dotfiles are not trace
			// artifacts and are ignored by the deliverable check.
			continue
		}
		return fmt.Errorf("unexpected artifact %s in output directory", name)
	}
	return nil
}

func digestFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return hashReader(f)
}

func durationOf(tr container.Track) int64 {
	tl, err := rebuildTimeline(tr)
	if err != nil {
		return 0
	}
	return tl.PresentationSpanNS()
}

func absf(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// JSON renders the report deterministically.
func (r *Report) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// hashReader returns the SHA-256 and byte count of r.
func hashReader(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
