package main

import (
	"context"
	"fmt"
	"os"

	"media-check/internal/offscreen"
)

func main() {
	rep, err := offscreen.Measure(context.Background(), offscreen.Options{
		Path: "/tmp/mtest/det1.mp4", Scale: 90000, FrameStep: 9000,
	})
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	fmt.Println("frames", len(rep.Frames), "pixels", rep.Pixels)
	fmt.Println("peak", rep.PeakDBFS, rep.PeakPresent, "align", rep.MaxAlignErr)
	for i := 0; i < 3 && i < len(rep.Frames); i++ {
		fmt.Printf("%s\n", rep.Framehashes[i])
	}
}
