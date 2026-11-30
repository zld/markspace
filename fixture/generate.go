package fixture

// Demo cases selectable from the command line.
const (
	CaseNormal  = "normal"
	CaseDamaged = "damaged"
	CaseFatal   = "fatal-drift"
)

// FatalDriftPPM is a skew large enough that the residual after correction
// exceeds the alignment threshold, forcing transform to reject alignment.
const FatalDriftPPM = 50_000

// Generate renders a complete deterministic demo tree under dir.
//
//	normal       : clean fragments and RTP, correctable small drift
//	damaged      : truncated emsg, wrap ambiguity, out-of-window packet loss
//	fatal-drift  : drift beyond the configured alignment threshold
func Generate(dir, demoCase string) (*Layout, error) {
	switch demoCase {
	case CaseNormal:
		return writeAll(dir, NormalRenditions(), false)
	case CaseDamaged:
		return writeAll(dir, NormalRenditions(), true)
	case CaseFatal:
		specs := NormalRenditions()
		specs[0].DriftPPM = FatalDriftPPM
		return writeAll(dir, specs, false)
	default:
		return nil, errUnknownCase(demoCase)
	}
}

type caseError struct{ name string }

func (e *caseError) Error() string { return "fixture: unknown demo case: " + e.name }

func errUnknownCase(name string) error { return &caseError{name: name} }
