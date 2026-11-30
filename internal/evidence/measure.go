// Package evidence measures media facts by decoding a fragment off screen
// with FFmpeg. Video frames are hashed and reduced to luma statistics; audio
// is measured for integrated loudness and true peak. Timing alignment is
// derived from decoded presentation timestamps and compared with the
// frame period the container declares.
package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
)

// Result is the measured evidence for one fragment.
type Result struct {
	Frames          int
	FrameHashes     []string
	PixelMean       float64
	PixelStddev     float64
	LoudnessLUFS    float64
	TruePeakDBFS    float64
	VideoDurationNS int64
	AudioDurationNS int64
	FirstVideoPTSNS int64
	FramePeriodNS   int64
	AlignmentErrNS  int64
	Decoded         bool
	Reason          string
}

// Options control measurement.
type Options struct {
	// FrameRateNum/Den describe the nominal video rate for alignment.
	FrameRateNum int
	FrameRateDen int
	// MaxFrames bounds how many frames are read from the decoder, which
	// also bounds memory for the hash list.
	MaxFrames int
	// NoDecode disables FFmpeg so the pipeline still runs without it.
	NoDecode bool
}

// Measure decodes path and returns its evidence.
func Measure(path string, opts Options) (*Result, error) {
	if opts.NoDecode {
		return &Result{Reason: "decode disabled"}, nil
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return &Result{Reason: "ffmpeg not available"}, nil
	}
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = 400
	}
	res := &Result{}

	probe, err := ProbeStream(path)
	if err != nil {
		res.Reason = fmt.Sprintf("probe: %v", err)
		return res, nil
	}
	res.FirstVideoPTSNS = probe.FirstVideoPTSNS
	res.FramePeriodNS = probe.FramePeriodNS
	res.VideoDurationNS = probe.VideoDurationNS
	res.AudioDurationNS = probe.AudioDurationNS
	if res.FramePeriodNS > 0 && probe.LastVideoPTSNS > probe.FirstVideoPTSNS {
		// Alignment error: the decoded presentation span versus the span
		// implied by the nominal rate and the actual frame count.
		span := probe.LastVideoPTSNS - probe.FirstVideoPTSNS
		expected := int64(probe.Frames-1) * res.FramePeriodNS
		res.AlignmentErrNS = span - expected
		if res.AlignmentErrNS < 0 {
			res.AlignmentErrNS = -res.AlignmentErrNS
		}
	}

	frames, hashes, mean, sd, err := measureVideo(path, opts)
	if err != nil {
		res.Reason = fmt.Sprintf("video: %v", err)
		return res, nil
	}
	res.Frames = frames
	res.FrameHashes = hashes
	res.PixelMean = mean
	res.PixelStddev = sd

	lufs, peak, err := measureAudio(path)
	if err != nil {
		res.Reason = fmt.Sprintf("audio: %v", err)
	} else {
		res.LoudnessLUFS = lufs
		res.TruePeakDBFS = peak
	}
	res.Decoded = true
	return res, nil
}

// StreamInfo is the timestamp-level view ffprobe reports without decoding.
type StreamInfo struct {
	FirstVideoPTSNS int64
	LastVideoPTSNS  int64
	FramePeriodNS   int64
	Frames          int
	VideoDurationNS int64
	AudioDurationNS int64
}

// ProbeStream reads packet timestamps and stream durations.
func ProbeStream(path string) (*StreamInfo, error) {
	out := &StreamInfo{}
	pts, durs, err := probeVideoPackets(path)
	if err != nil {
		return nil, err
	}
	out.Frames = len(pts)
	if len(pts) > 0 {
		lo, hi := pts[0], pts[0]
		for _, p := range pts {
			if p < lo {
				lo = p
			}
			if p > hi {
				hi = p
			}
		}
		out.FirstVideoPTSNS = lo
		out.LastVideoPTSNS = hi
		// The container may list packets out of presentation order; the
		// modal duration is the frame period.
		if len(durs) > 0 {
			out.FramePeriodNS = modeDuration(durs)
		}
	}
	if vd, ad, err := probeDurations(path); err == nil {
		out.VideoDurationNS = vd
		out.AudioDurationNS = ad
	}
	return out, nil
}

func ffprobe(args ...string) ([]byte, error) {
	cmd := exec.Command("ffprobe", append([]string{"-hide_banner", "-v", "error"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// probeVideoPackets returns video packet PTS and durations in nanoseconds,
// in container order.
func probeVideoPackets(path string) ([]int64, []int64, error) {
	out, err := ffprobe("-select_streams", "v:0", "-show_entries",
		"packet=pts_time,duration_time", "-of", "csv=p=0", path)
	if err != nil {
		return nil, nil, err
	}
	var pts, durs []int64
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) < 1 || fields[0] == "" || fields[0] == "N/A" {
			continue
		}
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		pts = append(pts, int64(v*1e9+math.Copysign(0.5, v)))
		if len(fields) > 1 && fields[1] != "N/A" {
			d, err := strconv.ParseFloat(fields[1], 64)
			if err == nil {
				durs = append(durs, int64(d*1e9+0.5))
			}
		}
	}
	return pts, durs, nil
}

func modeDuration(d []int64) int64 {
	counts := map[int64]int{}
	var best int64
	bestN := 0
	for _, v := range d {
		counts[v]++
		if counts[v] > bestN || (counts[v] == bestN && v < best) {
			best, bestN = v, counts[v]
		}
	}
	return best
}

func probeDurations(path string) (int64, int64, error) {
	out, err := ffprobe("-show_entries", "stream=codec_type,duration", "-of", "csv=p=0", path)
	if err != nil {
		return 0, 0, err
	}
	var vd, ad int64
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, ",")
		if len(f) < 2 {
			continue
		}
		d, err := strconv.ParseFloat(f[len(f)-1], 64)
		if err != nil {
			continue
		}
		ns := int64(d*1e9 + 0.5)
		switch f[0] {
		case "video":
			vd = ns
		case "audio":
			ad = ns
		}
	}
	return vd, ad, nil
}

// measureVideo decodes luma frames and returns count, per-frame hashes and
// the mean and standard deviation of luma values across all frames.
func measureVideo(path string, opts Options) (int, []string, float64, float64, error) {
	// Probe frame size first so the raw stream can be split unambiguously.
	out, err := ffprobe("-select_streams", "v:0", "-show_entries",
		"stream=width,height", "-of", "csv=p=0", path)
	if err != nil {
		return 0, nil, 0, 0, err
	}
	f := strings.Split(strings.TrimSpace(string(out)), ",")
	if len(f) < 2 {
		return 0, nil, 0, 0, fmt.Errorf("no video stream")
	}
	w, _ := strconv.Atoi(f[0])
	h, _ := strconv.Atoi(f[1])
	if w <= 0 || h <= 0 {
		return 0, nil, 0, 0, fmt.Errorf("bad frame size %dx%d", w, h)
	}
	frameSize := w * h * 3 / 2 // yuv420p

	cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-i", path,
		"-map", "0:v:0", "-an", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return 0, nil, 0, 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, nil, 0, 0, err
	}
	var hashes []string
	var sum, sumSq float64
	var count int
	luma := w * h
	buf := make([]byte, frameSize)
	for count < opts.MaxFrames {
		if _, err := readFull(pipe, buf); err != nil {
			break
		}
		count++
		y := buf[:luma]
		sumI, sumSqI := lumaStats(y)
		sum += float64(sumI)
		sumSq += float64(sumSqI)
		h := sha256.Sum256(y)
		hashes = append(hashes, hex.EncodeToString(h[:8]))
	}
	_ = cmd.Wait()
	total := float64(count * luma)
	if total == 0 {
		return 0, nil, 0, 0, fmt.Errorf("no frames decoded: %s", strings.TrimSpace(stderr.String()))
	}
	mean := sum / total
	variance := sumSq/total - mean*mean
	if variance < 0 {
		variance = 0
	}
	return count, hashes, mean, math.Sqrt(variance), nil
}

func readFull(r interface{ Read([]byte) (int, error) }, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// lumaStats returns the sum and sum of squares of luma bytes.
func lumaStats(y []byte) (uint64, uint64) {
	var s, sq uint64
	for _, v := range y {
		u := uint64(v)
		s += u
		sq += u * u
	}
	return s, sq
}

// measureAudio returns integrated loudness (LUFS) and true peak (dBFS).
func measureAudio(path string) (float64, float64, error) {
	cmd := exec.Command("ffmpeg", "-nostdin", "-hide_banner", "-i", path,
		"-map", "0:a:0?", "-af", "ebur128=peak=true:framelog=quiet", "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()
	text := stderr.String()
	if !strings.Contains(text, "Summary") {
		return 0, 0, fmt.Errorf("no loudness summary")
	}
	lufs := parseAfter(text, "I:", "LUFS")
	peak := parseAfter(text, "Peak:", "dBFS")
	if math.IsNaN(lufs) {
		return 0, 0, fmt.Errorf("loudness not reported")
	}
	return lufs, peak, nil
}

// parseAfter extracts the first numeric token following label and before
// unit in the EBU R128 summary. The summary appears at most once per run.
func parseAfter(text, label, unit string) float64 {
	idx := strings.Index(text, "Summary")
	if idx >= 0 {
		text = text[idx:]
	}
	i := strings.Index(text, label)
	if i < 0 {
		return math.NaN()
	}
	rest := text[i+len(label):]
	rest = strings.TrimSpace(rest)
	// Take the first whitespace-delimited token and strip a trailing unit.
	tok := strings.Fields(rest)
	if len(tok) == 0 {
		return math.NaN()
	}
	tok[0] = strings.TrimSuffix(tok[0], unit)
	v, err := strconv.ParseFloat(tok[0], 64)
	if err != nil {
		return math.NaN()
	}
	return v
}
