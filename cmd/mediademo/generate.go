package main

import (
	"fmt"
	"os"
	"path/filepath"

	"mediakernel/internal/fault"
	"mediakernel/internal/synth"
)

func demoTracks() []synth.TrackSpec {
	video := synth.TrackSpec{
		ID: 1, Handler: [4]byte{'v', 'i', 'd', 'e'}, Timescale: 1000,
		Keyframes: []uint32{1, 5},
	}
	for i := 0; i < 8; i++ {
		video.Samples = append(video.Samples, synth.SampleSpec{
			Delta: 1000,
			Body:  []byte(fmt.Sprintf("video-frame-%03d", i)),
		})
	}
	audio := synth.TrackSpec{
		ID: 2, Handler: [4]byte{'s', 'o', 'u', 'n'}, Timescale: 4000,
	}
	for i := 0; i < 8; i++ {
		audio.Samples = append(audio.Samples, synth.SampleSpec{
			Delta: 4000,
			Body:  []byte(fmt.Sprintf("audio-%d", i)),
		})
	}
	return []synth.TrackSpec{video, audio}
}

// swapAdjacent permutes envelope order by swapping each adjacent pair.
func swapAdjacent(n int) []int {
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	for i := 0; i+1 < n; i += 2 {
		order[i], order[i+1] = order[i+1], order[i]
	}
	return order
}

func cmdGenerate(args []string) error {
	dir := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--dir" && i+1 < len(args) {
			dir = args[i+1]
			i++
			continue
		}
		return fault.New(fault.CodeBadArgument, "unexpected argument %q", args[i])
	}
	if dir == "" {
		return fault.New(fault.CodeBadArgument, "--dir is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	good, err := synth.BuildMP4(demoTracks())
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, goodName), good, 0o644); err != nil {
		return err
	}
	// Truncated fixture: cut the final mdat bytes so the box extends past EOF.
	truncated := append([]byte(nil), good[:len(good)-6]...)
	if err := os.WriteFile(filepath.Join(dir, truncatedNm), truncated, 0o644); err != nil {
		return err
	}
	// RTP trace: permuted order plus duplicates to exercise reorder/dedup.
	tf, err := os.Create(filepath.Join(dir, traceName))
	if err != nil {
		return err
	}
	defer tf.Close()
	err = synth.BuildTrace(good, synth.TraceSpec{
		SSRC: 0x5151, ClockRate: 90000, PayloadMTU: 80, ArrivalGap: 1_000_000,
	}, swapAdjacent, []int{1, 3, 5}, tf)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, resumeDirNm), 0o755); err != nil {
		return err
	}
	fmt.Printf("generated fixtures under %s\n", dir)
	return nil
}
