package archive

import "fmt"

// Scenario names one generated input family.
type Scenario string

const (
	ScenarioNormal Scenario = "normal"
	ScenarioFaults Scenario = "faults"
	ScenarioTight  Scenario = "tight"
)

// AllScenarios is the demo order. It is also the resume order, which keeps
// output deterministic.
var AllScenarios = []Scenario{ScenarioNormal, ScenarioFaults, ScenarioTight}

// ScenarioFiles returns the deterministic input pair for a scenario. Every
// scenario is derived from the seed alone, so a resume regenerates exactly the
// bytes the original run saw. The tight scenario shares the normal inputs but
// runs a reduced budget, which isolates budget deferral from corruption.
func ScenarioFiles(seed int64, sc Scenario) Files {
	switch sc {
	case ScenarioFaults:
		return faultFiles(seed)
	default:
		return normalFiles(seed)
	}
}

func normalFiles(seed int64) Files {
	media := BuildMedia(seed, MediaOptions{
		Tracks: 2, Clusters: 8, FramesPer: 4, CRCs: true, UnknownLast: true,
	})
	rtp := BuildRTP(seed, 32, false)
	return Files{Media: media.Data, RTP: rtp.Data}
}

// faultFiles injects three independent failures:
//   - a flipped frame byte inside a CRC-protected cluster (CHECKSUM_MISMATCH),
//   - a truncated tail (EBML_TRUNCATED_BLOCK),
//   - duplicate, reordered and lost RTP packets (RTP_MISSING_BURST), and
//   - more validated bytes than the default budget admits (BUDGET_DEFERRED).
func faultFiles(seed int64) Files {
	// Forty clusters keep the validated payload above the default 4096-byte
	// budget, so one corrupted-and-truncated input also exercises budget
	// deferral: a single scenario therefore spans the parse, validate,
	// budget, restore and manifest stages.
	media := BuildMedia(seed, MediaOptions{
		Tracks: 2, Clusters: 40, FramesPer: 4, CRCs: true,
	})
	// Corrupt a frame in the second cluster; its CRC now disagrees.
	corrupt := Corrupt(media.Data, []int{media.FrameAt[8]})
	// Cut inside the final cluster so the declared size overruns the input.
	cut := len(corrupt) - 24
	mediaData := Truncate(corrupt, cut)
	rtp := BuildRTP(seed, 32, true)
	return Files{Media: mediaData, RTP: rtp.Data}
}

// ScenarioLabel is the human-facing name for terminal output.
func ScenarioLabel(sc Scenario) string { return fmt.Sprintf("scenario %s", sc) }

// TightBudget derives the reduced budget used by the tight scenario. It is a
// pure function of the user budget, so resume reproduces it.
func TightBudget(budget int64) int64 {
	b := budget / 8
	if b < 32 {
		b = 32
	}
	if b > budget {
		b = budget
	}
	return b
}
