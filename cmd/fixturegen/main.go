// Command fixturegen generates the project's own media fixtures: a set
// of timestamped MP4 segments plus an RTP switch record, and optional
// corrupted variants used by the continuity verifier. No external media
// is referenced; every byte is produced locally with FFmpeg.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/pion/rtp"
)

func main() {
	outDir := flag.String("out", "./tmp/demo", "output directory")
	flag.Parse()
	if err := run(*outDir); err != nil {
		fmt.Fprintln(os.Stderr, "fixturegen:", err)
		os.Exit(1)
	}
}

func run(outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		return fmt.Errorf("ffmpeg not found on PATH: %w", err)
	}

	// Two consecutive "source" segments. Both blend a moving test pattern
	// with temporal noise so the content is complex enough for accurate
	// target-bitrate encoding. The backup uses a distinct base pattern so
	// fingerprints always differ across the switch.
	specs := []struct {
		name   string
		pattern string
	}{
		{"seg-001.mp4", "testsrc2=size=640x480:rate=30:duration=3"},
		{"seg-002.mp4", "testsrc=size=640x480:rate=30:duration=3"},
	}
	for _, s := range specs {
		path := filepath.Join(outDir, s.name)
		if err := makeMP4(ff, s.pattern, path); err != nil {
			return err
		}
		fmt.Println("generated", path)
	}

	if err := writeSwitchRecord(outDir); err != nil {
		return err
	}

	// Corrupted/boundary variants live under a cases/ subdirectory.
	cases := filepath.Join(outDir, "cases")
	if err := os.MkdirAll(cases, 0o755); err != nil {
		return err
	}
	if err := makeTruncated(ff, filepath.Join(cases, "truncated.mp4")); err != nil {
		return err
	}
	// A replaceable segment: initially a copy of seg-001, the verifier
	// overwrites it in the "replace" case to prove cache invalidation.
	if err := copyFile(filepath.Join(outDir, "seg-001.mp4"),
		filepath.Join(cases, "replace.mp4")); err != nil {
		return err
	}
	fmt.Println("generated", filepath.Join(cases, "truncated.mp4"))
	fmt.Println("generated", filepath.Join(cases, "replace.mp4"))
	return nil
}

// makeMP4 renders a complex, deterministic clip: the named test pattern
// blended with a temporal noise field. Two lavfi inputs are combined so
// the resulting frames have enough entropy for accurate bitrate control.
func makeMP4(ff, pattern, path string) error {
	cmd := exec.Command(ff, "-hide_banner", "-nostdin", "-y",
		"-f", "lavfi", "-i", pattern,
		"-f", "lavfi", "-i", "nullsrc=size=640x480:rate=30:duration=3",
		"-filter_complex",
		"[1:v]noise=alls=70:allf=t+u[n];[0:v][n]blend=all_mode=overlay:all_opacity=0.4[v]",
		"-map", "[v]",
		"-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-g", "30", "-b:v", "2000k",
		"-movflags", "+faststart", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg %s: %v\n%s", path, err, out)
	}
	return nil
}

func makeTruncated(ff, path string) error {
	// Generate a valid clip then cut it mid-file so the mdat extent runs
	// past the actual end of the file.
	full := path + ".full.mp4"
	if err := makeMP4(ff, "testsrc2=size=640x480:rate=30:duration=2", full); err != nil {
		return err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return err
	}
	cut := len(raw) * 3 / 4
	if err := os.WriteFile(path, raw[:cut], 0o644); err != nil {
		return err
	}
	return os.Remove(full)
}

// writeSwitchRecord emits length-prefixed RTP packets describing a
// backup source anchored one second into a 90 kHz timeline.
func writeSwitchRecord(outDir string) error {
	var buf []byte
	const clockRate = 90000
	for i := 0; i < 6; i++ {
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version: 2, PayloadType: 96,
				SequenceNumber: uint16(100 + i),
				Timestamp:      uint32(clockRate + uint32(i)*3000),
				SSRC:           0xC0FFEE,
			},
			Payload: []byte{0x01, 0x02, 0x03, 0x04},
		}
		raw, err := pkt.Marshal()
		if err != nil {
			return err
		}
		hdr := make([]byte, 2)
		binary.BigEndian.PutUint16(hdr, uint16(len(raw)))
		buf = append(buf, hdr...)
		buf = append(buf, raw...)
	}
	path := filepath.Join(outDir, "switch.rtp")
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		return err
	}
	fmt.Println("generated", path)
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, in, 0o644)
}
