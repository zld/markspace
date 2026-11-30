package media

// SilenceConfig controls sample-level silence detection.
type SilenceConfig struct {
	// Threshold is the maximum absolute sample value considered silent.
	Threshold byte
	// MinWindowSamples is the minimum run length reported as a silence interval.
	MinWindowSamples int
}

// SilenceInterval is one maximal run of silent samples on the segment
// timeline, with per-sample statistics for auditing.
type SilenceInterval struct {
	Source       string
	StartNS      int64
	EndNS        int64
	StartSample  int
	EndSample    int // exclusive
	SampleCount  int
	ZeroBytes    int64
	TotalBytes   int64
}

// DetectSilence walks samples in sample-time order (not fixed frame spacing),
// marks each sample silent when every payload byte is within Threshold, and
// merges maximal runs that meet the minimum window.
func DetectSilence(seg *Segment, cfg SilenceConfig) []SilenceInterval {
	var intervals []SilenceInterval
	runStart := -1

	flush := func(endExclusive int) {
		if runStart < 0 {
			return
		}
		length := endExclusive - runStart
		if length >= cfg.MinWindowSamples {
			var zero, total int64
			for k := runStart; k < endExclusive; k++ {
				total += int64(seg.Samples[k].Size)
				for _, b := range seg.Samples[k].Payload {
					if b <= cfg.Threshold {
						zero++
					}
				}
			}
			intervals = append(intervals, SilenceInterval{
				Source:      seg.Source,
				StartNS:     seg.Samples[runStart].StartNS,
				EndNS:       seg.Samples[endExclusive-1].StartNS + seg.Samples[endExclusive-1].DeltaNS,
				StartSample: runStart,
				EndSample:   endExclusive,
				SampleCount: length,
				ZeroBytes:   zero,
				TotalBytes:  total,
			})
		}
		runStart = -1
	}

	for i := range seg.Samples {
		silent := true
		for _, b := range seg.Samples[i].Payload {
			if b > cfg.Threshold {
				silent = false
				break
			}
		}
		seg.Samples[i].Silent = silent
		if silent {
			if runStart < 0 {
				runStart = i
			}
		} else {
			flush(i)
		}
	}
	flush(len(seg.Samples))
	return intervals
}
