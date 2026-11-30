// Package pipeline wires the parse, transform, remux and verify stages into a
// single deterministic run. Stages execute in order; any failure preserves its
// source offset and input summary, and no success manifest is emitted.
package pipeline

import (
	"io"
	"os"
	"path/filepath"
	"sort"

	"mediarc/internal/demux"
	"mediarc/internal/fixture"
	"mediarc/internal/media"
	"mediarc/internal/remux"
	"mediarc/internal/report"
	mediartp "mediarc/internal/rtp"
	"mediarc/internal/timeline"
)

// DemoConfig controls a self-contained demo run.
type DemoConfig struct {
	OutDir string
	Seed   uint64
}

// DemoResult bundles the produced paths, manifest and RTP recovery reports.
type DemoResult struct {
	InputMP4   string
	OutputMP4  string
	RTPFile    string
	Manifest   *report.Manifest
	RTPReports []*mediartp.RecoveryReport
}

const rtpWindow = 64

// RunDemo generates fixtures, processes them through every stage and verifies
// the output, returning the finalized manifest.
func RunDemo(cfg DemoConfig) (*DemoResult, error) {
	if len(cfg.OutDir) == 0 || len(cfg.OutDir) > media.MaxPathLen {
		return nil, media.NewError(media.StageVerify, media.CodeLimitExceeded,
			"invalid output directory")
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return nil, media.NewError(media.StageVerify, media.CodeCorruptHeader,
			"cannot create output dir: "+err.Error())
	}

	// --- Stage 0: deterministic fixture generation. ---
	mp4Spec := fixture.MP4Spec{
		Brand: "isom", MovieTime: 1000,
		Tracks: []fixture.TrackSpec{
			{Handler: "vide", Codec4CC: "msyn", Timescale: 1000, Samples: 24, SampleLen: 32, KeyEvery: 6, HasCTTS: true},
			{Handler: "soun", Codec4CC: "syna", Timescale: 2000, Samples: 16, SampleLen: 20},
		},
	}
	mp4Res, err := fixture.BuildMP4(mp4Spec, cfg.Seed)
	if err != nil {
		return nil, err
	}
	rtpRes, err := fixture.BuildRTPCapture(fixture.RTPSpec{
		SSRC: 0x5151, PayloadType: 96, ClockRate: 90000, PacketCount: 40,
		TStep: 160, PayloadLen: 16, Disorder: 5, Duplicates: 3,
		BurstLoss: 4, BurstAt: 20,
	}, cfg.Seed)
	if err != nil {
		return nil, err
	}

	inPath := filepath.Join(cfg.OutDir, "input.mp4")
	outPath := filepath.Join(cfg.OutDir, "output.mp4")
	rtpPath := filepath.Join(cfg.OutDir, "capture.rtpc")
	if err := os.WriteFile(inPath, mp4Res.Data, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(rtpPath, rtpRes.Data, 0o600); err != nil {
		return nil, err
	}

	// --- Stage 1 (parse): demux the container. ---
	container, err := demux.ParseMP4(inPath)
	if err != nil {
		return nil, err
	}

	// --- Stage 2 (transform): map tracks/samples to the timeline. ---
	mapping, err := timeline.MapContainer(container)
	if err != nil {
		return nil, err
	}

	// --- Stage 3 (remux): lossless write, failing if config cannot be kept. ---
	if _, err := remux.Write(outPath, container, mapping); err != nil {
		return nil, err
	}

	// --- RTP transform: reorder, dedup, recover with bandwidth adaptation. ---
	rtpReports, rtpSummary, err := processRTP(rtpPath)
	if err != nil {
		return nil, err
	}

	// --- Stage 4 (verify): reconcile input and output item by item. ---
	inputSHA := report.HashBytes(mp4Res.Data)
	outBytes, err := os.ReadFile(outPath)
	if err != nil {
		return nil, err
	}
	manifest, err := Verify(container, mapping, outPath, inputSHA, report.HashBytes(outBytes))
	if err != nil {
		return nil, err
	}
	manifest.RTP = rtpSummary

	return &DemoResult{
		InputMP4:   inPath,
		OutputMP4:  outPath,
		RTPFile:    rtpPath,
		Manifest:   manifest,
		RTPReports: rtpReports,
	}, nil
}

// processRTP drives the reorder buffers, simulating one bandwidth-driven window
// shrink and expansion, then finalizes recovery. Adaptation changes only when
// packets are released; committed order is never altered.
func processRTP(path string) ([]*mediartp.RecoveryReport, []report.RTPSummary, error) {
	cr, err := mediartp.OpenCapture(path)
	if err != nil {
		return nil, nil, err
	}
	defer cr.Close()

	buffers := map[uint32]*mediartp.ReorderBuffer{}
	var ssrcOrder []uint32
	packets := 0
	for {
		pkt, off, rerr := cr.ReadPacket()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, nil, rerr
		}
		b, ok := buffers[pkt.SSRC]
		if !ok {
			b = mediartp.NewReorderBuffer(pkt.SSRC, rtpWindow)
			buffers[pkt.SSRC] = b
			ssrcOrder = append(ssrcOrder, pkt.SSRC)
		}
		// Bandwidth adaptation: shrink mid-stream then expand again.
		if packets == 12 {
			if err := b.SetWindow(32); err != nil {
				return nil, nil, err
			}
		}
		if packets == 24 {
			if err := b.SetWindow(96); err != nil {
				return nil, nil, err
			}
		}
		if _, _, perr := b.Push(pkt, off); perr != nil {
			// Late packets are accounted inside the buffer; keep processing.
			if media.AsError(perr) == nil || media.AsError(perr).Code != media.CodeLatePacket {
				return nil, nil, perr
			}
		}
		packets++
	}

	sort.Slice(ssrcOrder, func(i, j int) bool { return ssrcOrder[i] < ssrcOrder[j] })
	var reports []*mediartp.RecoveryReport
	var summaries []report.RTPSummary
	for _, ssrc := range ssrcOrder {
		b := buffers[ssrc]
		rep, err := mediartp.Finalize(b)
		if err != nil {
			return nil, nil, err
		}
		reports = append(reports, rep)
		mt := b.Metrics()
		summaries = append(summaries, report.RTPSummary{
			SSRC: ssrc, Received: mt.Received, Duplicates: mt.Duplicates,
			Reordered: mt.Reordered, Late: mt.Late, Lost: mt.Lost,
			Recovered: rep.Recovered, Gaps: rep.Gaps,
			WindowShrinks: mt.WindowShrinks, WindowExpands: mt.WindowExpands,
			MaxWindow: mt.MaxWaitWindow,
		})
	}
	return reports, summaries, nil
}
