package mp4

import (
	"strconv"

	go_mp4 "github.com/abema/go-mp4"

	"mediapipeline/internal/model"
)

// Container boxes whose children must be walked. Anything else is either a
// handled leaf or an unknown leaf that can be skipped.
var containers = map[go_mp4.BoxType]bool{
	go_mp4.StrToBoxType("moov"): true,
	go_mp4.StrToBoxType("trak"): true,
	go_mp4.StrToBoxType("mdia"): true,
	go_mp4.StrToBoxType("minf"): true,
	go_mp4.StrToBoxType("stbl"): true,
	go_mp4.StrToBoxType("udta"): true,
}

func isContainer(t go_mp4.BoxType) bool { return containers[t] }

func safeID(tr *model.TrackDesc) string {
	if tr == nil {
		return ""
	}
	return tr.ID
}

func itoa(n int) string { return strconv.Itoa(n) }

// rotationFromMatrix maps an ISO transform matrix onto clockwise degrees.
// Only the four cardinal rotations are recognized; anything else returns
// ok=false so the original matrix is not misreported.
func rotationFromMatrix(m [9]int32) (model.Rotation, bool) {
	const one = 0x00010000
	switch {
	case m[0] == one && m[4] == one:
		return 0, true
	case m[1] == one && m[3] == -one:
		return 90, true
	case m[0] == -one && m[4] == -one:
		return 180, true
	case m[1] == -one && m[3] == one:
		return 270, true
	default:
		return 0, false
	}
}
