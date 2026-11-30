package batch

import (
	"rtrepair/internal/model"
	"rtrepair/internal/mp4"
)

// alignment maps timeline order indices to MP4 sync samples and moof offsets.
type alignment struct {
	keyframe map[int]struct{}
	moof     map[int]int64
}

// buildAlignment walks valid MP4 fragments in playback order and marks the
// timeline order indices corresponding to keyframe samples. Samples are
// consumed one-for-one against repaired entries; a fragment that failed
// validation simply contributes no samples, so it never creates index terms.
func buildAlignment(scan *mp4.Scan) (map[int]struct{}, map[int]int64) {
	keyframe := map[int]struct{}{}
	moof := map[int]int64{}
	if scan == nil {
		return keyframe, moof
	}
	order := 0
	for _, frag := range scan.Fragments {
		sync := map[int]struct{}{}
		for _, k := range frag.KeyframeSamples {
			sync[k] = struct{}{}
		}
		for s := 0; s < frag.Samples; s++ {
			moof[order] = frag.MoofOffset
			if _, ok := sync[s]; ok {
				keyframe[order] = struct{}{}
			}
			order++
		}
	}
	return keyframe, moof
}

// applyAlignment stamps keyframe and trace-offset information onto entries.
// When the trace has fewer samples than entries, remaining entries keep their
// default (no moof offset, non-keyframe) rather than inventing alignment.
func applyAlignment(entries []model.TimelineEntry, keyframe map[int]struct{}, moof map[int]int64) {
	for i := range entries {
		if off, ok := moof[i]; ok {
			entries[i].MP4MoofOffset = off
		} else {
			entries[i].MP4MoofOffset = -1
		}
		_, entries[i].Keyframe = keyframe[i]
	}
}
