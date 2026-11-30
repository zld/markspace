package main

import (
	"crypto/sha256"
	"io"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strings"

	"regress/internal"
	"regress/internal/batch"
	cfg "regress/internal/config"
	fmp4 "regress/internal/mp4"
	"regress/internal/manifest"
	ing "regress/internal/rtp"
	"regress/internal/timeline"
)

// role names the track carried by one SSRC and its RTP clock rate.
type role struct {
	Name string
	SSRC uint32
	Rate core.Rational
}

// streamAnalysis is the result of reading and ordering one record stream.
type streamAnalysis struct {
	Records      int
	RTP          int
	RTCP         int
	Duplicate    uint64
	Late         uint64
	Gaps         uint64
	GapPackets   uint64
	Timeline     *timeline.Timeline
	Findings     []core.Finding
	ReadErr      error
	FirstCorrupt int64
}

// analyzeStream reads records in input order, reorders each SSRC inside the
// given window, calibrates RTCP sender reports and merges the tracks. It stops
// at the first malformed record and keeps everything processed so far.
func analyzeStream(path string, roles []role, window int) (*streamAnalysis, error) {
	r, err := ing.Open(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	known := make(map[uint32]role)
	for _, rl := range roles {
		known[rl.SSRC] = rl
	}
	rd, err := ing.NewReorderer(window)
	if err != nil {
		return nil, err
	}
	an := &streamAnalysis{FirstCorrupt: -1}
	packets := make(map[uint32][]ing.Packet)
	var ssrcOrder []uint32
	senders := make(map[uint32]ing.SenderInfo)

	appendSSRC := func(ssrc uint32) {
		if _, ok := packets[ssrc]; !ok {
			packets[ssrc] = nil
			ssrcOrder = append(ssrcOrder, ssrc)
		}
	}

	for {
		rec, err := r.Next()
		if err != nil {
			if err != io.EOF {
				an.ReadErr = err
				an.FirstCorrupt = core.OffsetOf(err)
			}
			break
		}
		an.Records++
		switch rec.Type {
		case ing.RecordRTP:
			an.RTP++
			p, perr := ing.PacketFromRecord(uint32(rec.Index), rec.Payload, rec.Offset)
			if perr != nil {
				an.Findings = append(an.Findings, core.Finding{
					Code: core.CodeOf(perr), Phase: core.PhaseRecord, Offset: core.OffsetOf(perr),
					Severity: core.SeverityError, Detail: perr.Error(),
				})
				continue
			}
			appendSSRC(p.SSRC)
			emitted, _ := rd.Push(p)
			packets[p.SSRC] = append(packets[p.SSRC], emitted...)
		case ing.RecordRTCP:
			an.RTCP++
			rep, rerr := ing.ParseRTCP(rec.Payload, rec.Offset)
			if rerr != nil {
				an.Findings = append(an.Findings, core.Finding{
					Code: core.CodeOf(rerr), Phase: core.PhaseRTCP, Offset: rec.Offset,
					Severity: core.SeverityError, Detail: rerr.Error(),
				})
				continue
			}
			for _, sr := range rep.Senders {
				senders[sr.SSRC] = sr
				if _, ok := known[sr.SSRC]; !ok {
					an.Findings = append(an.Findings, core.NewFinding(
						core.CodeRTCPUnassociated, core.PhaseRTCP, core.SeverityError,
						"sender report for SSRC %d matches no track", sr.SSRC).WithOffset(sr.Offset))
				}
			}
		}
	}
	for _, ssrc := range ssrcOrder {
		packets[ssrc] = append(packets[ssrc], rd.Flush()...)
	}
	for _, st := range rd.Stats() {
		an.Duplicate += st.Duplicate
		an.Late += st.Late
		an.Gaps += st.Gaps
		an.GapPackets += st.GapPackets
	}

	var inputs []timeline.TrackInput
	for _, ssrc := range ssrcOrder {
		rl, ok := known[ssrc]
		if !ok {
			rl = role{Name: fmt.Sprintf("ssrc-%08x", ssrc), SSRC: ssrc}
		}
		if !rl.Rate.Valid() {
			an.Findings = append(an.Findings, core.NewFinding(
				core.CodeTimebaseInvalid, core.PhaseTimeline, core.SeverityError,
				"track %q has no known RTP clock rate", rl.Name))
			continue
		}
		sr, hasSR := senders[ssrc]
		if !hasSR {
			an.Findings = append(an.Findings, core.NewFinding(
				core.CodeRTCPUnassociated, core.PhaseRTCP, core.SeverityError,
				"track %q SSRC %d has no sender report", rl.Name, ssrc))
			continue
		}
		m, cerr := ing.Calibrate(sr, rl.Rate)
		if cerr != nil {
			an.Findings = append(an.Findings, core.Finding{
				Code: core.CodeOf(cerr), Phase: core.PhaseRTCP, Offset: sr.Offset,
				Severity: core.SeverityError, Detail: cerr.Error(),
			})
			continue
		}
		inputs = append(inputs, timeline.TrackInput{
			Name: rl.Name, SSRC: ssrc, Rate: rl.Rate, Mapping: m,
			Packets: packets[ssrc], Gaps: rd.Gaps(ssrc),
		})
	}
	sort.SliceStable(inputs, func(i, j int) bool { return inputs[i].Name < inputs[j].Name })
	if len(inputs) > 0 {
		tl, merr := timeline.Merge(inputs)
		if merr != nil {
			an.Findings = append(an.Findings, core.Finding{
				Code: core.CodeOf(merr), Phase: core.PhaseTimeline, Severity: core.SeverityError,
				Detail: merr.Error(),
			})
		} else {
			an.Timeline = tl
		}
	}
	core.SortFindings(an.Findings)
	return an, nil
}

// fragmentSpan is one fragment's byte range and hash.
type fragmentSpan struct {
	Index  int
	Start  int64
	End    int64
	SHA256 string
	Data   []byte
}

// fragmentSpans slices media into moof+mdat spans and hashes each.
func fragmentSpans(media []byte, seg *fmp4.Segment) []fragmentSpan {
	var out []fragmentSpan
	for i, fr := range seg.Fragments {
		end := int64(len(media))
		if i+1 < len(seg.Fragments) {
			end = seg.Fragments[i+1].MoofOffset
		}
		if fr.MoofOffset < 0 || end > int64(len(media)) || end < fr.MoofOffset {
			continue
		}
		data := media[fr.MoofOffset:end]
		out = append(out, fragmentSpan{
			Index: i, Start: fr.MoofOffset, End: end,
			SHA256: hashHex(data), Data: data,
		})
	}
	return out
}

// roundTripRate extracts every fragment, re-parses it standalone, and reports
// the fraction whose sample timing and keyframe flags match the whole-file
// parse.
func roundTripRate(seg *fmp4.Segment, spans []fragmentSpan) (float64, []string) {
	if len(spans) == 0 {
		return 1, nil
	}
	var problems []string
	ok := 0
	for _, sp := range spans {
		sub, err := fmp4.Parse(sp.Data)
		if err != nil {
			problems = append(problems, fmt.Sprintf("fragment %d reparse: %v", sp.Index, err))
			continue
		}
		match := true
		fr := seg.Fragments[sp.Index]
		for _, id := range fr.TrackIDs {
			var want []fmp4.Sample
			for _, sm := range seg.Samples[id] {
				if sm.Fragment == sp.Index {
					want = append(want, sm)
				}
			}
			got := sub.Samples[id]
			if len(want) != len(got) {
				match = false
				break
			}
			for k := range got {
				a, b := want[k], got[k]
				if a.DecodeTime != b.DecodeTime || a.Duration != b.Duration || a.Size != b.Size ||
					a.Keyframe != b.Keyframe || a.PTS != b.PTS {
					match = false
					break
				}
			}
			if !match {
				break
			}
		}
		if match {
			ok++
		}
	}
	return float64(ok) / float64(len(spans)), problems
}

// buildConfig derives a conversion profile from the manifest's first video and
// first audio track.
func buildConfig(m *manifest.Manifest, quality int, budget cfg.Budget) (cfg.Profile, error) {
	var v manifest.Track
	var a manifest.Track
	var haveV, haveA bool
	for _, t := range m.Tracks {
		switch t.Kind {
		case manifest.KindVideo:
			if !haveV {
				v, haveV = t, true
			}
		case manifest.KindAudio:
			if !haveA {
				a, haveA = t, true
			}
		}
	}
	if !haveV && !haveA {
		return cfg.Profile{}, core.NewError(core.CodeManifestInvalid, core.PhaseConfig,
			"manifest has no video or audio track to configure")
	}
	var target int64
	if len(m.Representations) > 0 {
		sorted := m.SortedRepresentations()
		target = sorted[0].BandwidthBPS
	}
	video := cfg.VideoParams{Width: int(v.Width), Height: int(v.Height), QualityScore: quality, TargetBPS: target}
	if v.Color != nil {
		video.Color = v.Color.Scheme
		video.Primaries = v.Color.Primaries
		video.Transfer = v.Color.Transfer
		video.Matrix = v.Color.Matrix
		video.FullRange = v.Color.FullRange
	}
	audio := cfg.AudioParams{SampleRate: int(a.SampleRate), Channels: a.Channels, Layout: a.Layout}
	return cfg.Derive(video, audio, budget)
}

// summarizeMedia renders a stable per-track description for the report.
func summarizeMedia(seg *fmp4.Segment) string {
	var b strings.Builder
	for _, t := range seg.Tracks {
		fmt.Fprintf(&b, "track id=%d kind=%s timescale=%d samples=%d", t.ID, t.Kind, t.Timescale, len(seg.Samples[t.ID]))
		if t.Color != nil {
			fmt.Fprintf(&b, " color=%s/%d/%d/%d", t.Color.Type, t.Color.Primaries, t.Color.Transfer, t.Color.Matrix)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// batchFragments converts fragment spans into batch work items.
func batchFragments(spans []fragmentSpan) []batch.Fragment {
	out := make([]batch.Fragment, len(spans))
	for i, sp := range spans {
		out[i] = batch.Fragment{Index: sp.Index, Name: fmt.Sprintf("fragment-%d", sp.Index), Data: sp.Data}
	}
	return out
}

// hashHex returns the hex SHA-256 of data.
func hashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readLocal reads a local file, wrapping errors with the input code.
func readLocal(path, what string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, core.Wrap(core.CodeIO, core.PhaseCLI, err, "read %s %q", what, path)
	}
	return data, nil
}

// configBudget returns the demo processing budget.
func configBudget() cfg.Budget { return cfg.DefaultBudget() }
