package fixture

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"tsregress/internal/mp4probe"
)

// ffmpegArgs returns a deterministic encoder command. Single-threaded
// libx264 plus bitexact flags make the output byte-identical across runs.
func ffmpegArgs(args ...string) *exec.Cmd {
	full := append([]string{"-nostdin", "-v", "error", "-y"}, args...)
	return exec.Command("ffmpeg", full...)
}

func run(name string, args ...string) ([]byte, error) {
	cmd := ffmpegArgs(args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// generateFFmpeg builds the ladder with FFmpeg and then applies injections.
func generateFFmpeg(opts Options, mediaDir string) (*Manifest, error) {
	segs := renderSegments
	segDur := opts.DurationMS / segs
	if segDur <= 0 {
		return nil, fmt.Errorf("duration %d ms too short for %d segments", opts.DurationMS, segs)
	}
	durSec := strconv.FormatFloat(float64(opts.DurationMS)/1000, 'f', 3, 64)

	m := &Manifest{
		Version: 1, Source: "lavfi/testsrc2+sine",
		DurationMS:   int64(opts.DurationMS),
		FrameRateNum: frameRate, FrameRateDen: 1,
		AudioRate: audioRate,
	}
	specs := renditionSpecs()
	for i := range specs {
		r := &specs[i]
		r.SegmentSec = segDur
		r.FrameRate = int(frameRate)
		r.AudioRate = audioRate
		r.TSFile = filepath.Join("media", r.Name, "stream.ts")
		dir := filepath.Join(mediaDir, r.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		master := filepath.Join(dir, "master.mp4")
		gop := int(frameRate * float64(segDur) / 1000)
		_, err := run("encode", "-f", "lavfi", "-i",
			fmt.Sprintf("testsrc2=size=%dx%d:rate=%d:duration=%s", r.Width, r.Height, int(frameRate), durSec),
			"-f", "lavfi", "-i",
			fmt.Sprintf("sine=frequency=440:sample_rate=%d:duration=%s", audioRate, durSec),
			"-map", "0:v", "-map", "1:a",
			"-c:v", "libx264", "-preset", "ultrafast",
			"-x264-params", "threads=1:scenecut=0",
			"-b:v", strconv.FormatInt(r.VideoBPS, 10),
			"-pix_fmt", "yuv420p", "-flags", "+bitexact", "-fflags", "+bitexact",
			"-c:a", "aac", "-b:a", strconv.FormatInt(r.AudioBPS, 10),
			"-ar", strconv.Itoa(audioRate), "-ac", "2",
			"-g", strconv.Itoa(gop), "-keyint_min", strconv.Itoa(gop), "-sc_threshold", "0",
			"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", gop),
			"-movflags", "+faststart", "-f", "mp4", master,
		)
		if err != nil {
			return nil, err
		}
		pattern := filepath.Join(dir, "seg-%03d.mp4")
		_, err = run("segment", "-i", master, "-c", "copy", "-f", "segment",
			"-segment_time", strconv.FormatFloat(float64(segDur)/1000, 'f', 3, 64),
			"-segment_format", "mp4", "-reset_timestamps", "1", pattern)
		if err != nil {
			return nil, err
		}
		var segmentFiles []string
		for i := 0; ; i++ {
			p := filepath.Join(dir, fmt.Sprintf("seg-%03d.mp4", i))
			if _, err := os.Stat(p); err != nil {
				break
			}
			segmentFiles = append(segmentFiles, p)
		}
		if len(segmentFiles) == 0 {
			return nil, fmt.Errorf("%s: no segments produced", r.Name)
		}
		for idx, mp4 := range segmentFiles {
			tsPath := strings.TrimSuffix(mp4, ".mp4") + ".ts"
			if _, err := run("remux", "-i", mp4, "-c", "copy", "-f", "mpegts", tsPath); err != nil {
				return nil, err
			}
			seg, err := describeSegment(mediaDir, idx, mp4, tsPath,
				int64(idx)*int64(segDur)*SegmentTimescale/1000, int64(idx)*int64(segDur))
			if err != nil {
				return nil, err
			}
			r.Segments = append(r.Segments, seg)
		}
		// The continuous stream is a single remux of the master, so its
		// PCR and continuity counters are unbroken across segment
		// boundaries, exactly as a live encoder would emit. Injections are
		// applied here, before the stream is wrapped into RTP.
		streamPath := filepath.Join(dir, "stream.ts")
		if _, err := run("stream", "-i", master, "-c", "copy", "-f", "mpegts", streamPath); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(streamPath)
		if err != nil {
			return nil, err
		}
		pkts := splitTS(raw)
		damaged := InjectTS(pkts, opts.Inject, r.Name)
		var tail []byte
		if opts.Inject.Truncated {
			tail = damaged[len(damaged)-1][:97]
			damaged = damaged[:len(damaged)-1]
		}
		streamBytes := joinTS(damaged, tail)
		if err := os.WriteFile(streamPath, streamBytes, 0o644); err != nil {
			return nil, err
		}
		cap := BuildCapture(streamBytes, r.Name, opts.Inject, int64(opts.Seed)+int64(len(r.Name)))
		if err := SaveCapture(CapturePath(filepath.Dir(mediaDir), r.Name), cap); err != nil {
			return nil, err
		}
		sortSegments(r.Segments)
		m.Renditions = append(m.Renditions, *r)
	}
	return m, nil
}

// describeSegment reads real facts out of a segment and records the claims
// the manifest makes. No call to FFmpeg is needed here.
func describeSegment(mediaDir string, idx int, mp4Path, tsPath string, startTicks, startMS int64) (Segment, error) {
	seg := Segment{
		Index:      idx,
		MP4File:    relPath(mediaDir, mp4Path),
		TSFile:     relPath(mediaDir, tsPath),
		StartTicks: startTicks,
		TimeScale:  uint32(SegmentTimescale),
	}
	ms, frames, err := probeSegment(mp4Path)
	if err != nil {
		return seg, err
	}
	seg.DurationMS = ms
	seg.VideoFrames = frames
	seg.ClaimedDurTicks = ms * SegmentTimescale / 1000
	seg.StartMS = startMS
	seg.EndMS = seg.StartMS + ms
	h, err := HashFile(mp4Path)
	if err != nil {
		return seg, err
	}
	seg.Hash = h
	st, err := os.Stat(tsPath)
	if err != nil {
		return seg, err
	}
	seg.TSSize = st.Size()
	th, err := HashFile(tsPath)
	if err != nil {
		return seg, err
	}
	seg.TSHash = th
	return seg, nil
}

func relPath(root, p string) string {
	rel, err := filepath.Rel(filepath.Dir(root), p)
	if err != nil {
		return p
	}
	return rel
}

// probeSegment returns the video track duration in milliseconds and its
// frame count from the container, without decoding.
func probeSegment(p string) (int64, int, error) {
	f, err := mp4probe.Probe(p)
	if err != nil {
		return 0, 0, fmt.Errorf("probe %s: %w", p, err)
	}
	vt, ok := f.VideoTrack()
	if !ok {
		return 0, 0, fmt.Errorf("probe %s: no video track", p)
	}
	ns, err := vt.SegmentDurationNS()
	if err != nil {
		return 0, 0, err
	}
	return ns / 1_000_000, int(vt.SampleCount), nil
}
