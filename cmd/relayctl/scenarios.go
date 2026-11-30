package main

import (
	"fmt"

	"relayctl/internal/fault"
	"relayctl/internal/pipeline"
)

// normalScenario runs the full pipeline on a valid input and verifies the
// three deliverable assets.
func (d *demo) normalScenario() string {
	rep, err := pipeline.Run(dirFor(d.root, "normal"),
		d.input("clip/opening.mp4", d.valid), d.streams,
		defaultScanLimits, d.constraints(), nil)
	printReport("normal", rep, err, -1, "")
	if err != nil {
		return "normal: unexpected error"
	}
	if rep.DeliverableCount() != 3 {
		return fmt.Sprintf("normal: assets=%d want 3", rep.DeliverableCount())
	}
	if rep.RootSHA == "" {
		return "normal: missing sha256"
	}
	d.normalSHA = rep.RootSHA
	return ""
}

// unchangedRerunScenario repeats the identical input: recompute must be zero
// and the root checksum must match the first run exactly.
func (d *demo) unchangedRerunScenario() string {
	rep, err := pipeline.Run(dirFor(d.root, "normal"),
		d.input("clip/opening.mp4", d.valid), d.streams,
		defaultScanLimits, d.constraints(), nil)
	printReport("unchanged-rerun", rep, err, -1, "")
	if err != nil {
		return "unchanged-rerun: unexpected error"
	}
	if rep.Recomputed != 0 {
		return fmt.Sprintf("unchanged-rerun: recomputed=%d want 0", rep.Recomputed)
	}
	if rep.RootSHA != d.normalSHA {
		return "unchanged-rerun: sha256 differs from first run"
	}
	return ""
}

// truncatedScenario feeds a payload-cut MP4 and verifies the reported fault
// offset lands within one byte of the injected cut.
func (d *demo) truncatedScenario() string {
	rep, err := pipeline.Run(dirFor(d.root, "truncated"),
		d.input("clip/cut.mp4", d.truncated), d.streams,
		defaultScanLimits, d.constraints(), nil)
	printReport("truncated", rep, err, d.truncOff, "cut")
	if !fault.Is(err, fault.CodeTruncatedBox) {
		return "truncated: expected TRUNCATED_BOX"
	}
	if delta := rep.FaultOffset - d.truncOff; delta < -1 || delta > 1 {
		return fmt.Sprintf("truncated: fault_offset %d not within 1 byte of %d",
			rep.FaultOffset, d.truncOff)
	}
	if !rep.Undeliverable {
		return "truncated: partial result not marked undeliverable"
	}
	return ""
}

// badLengthScenario feeds a corrupted nested length field.
func (d *demo) badLengthScenario() string {
	rep, err := pipeline.Run(dirFor(d.root, "badlen"),
		d.input("clip/bad.mp4", d.badLength), d.streams,
		defaultScanLimits, d.constraints(), nil)
	printReport("bad-length", rep, err, d.badOff, "stco")
	if !fault.Is(err, fault.CodeBadLength) {
		return "bad-length: expected BAD_LENGTH_FIELD"
	}
	if rep.FaultOffset != d.badOff {
		return fmt.Sprintf("bad-length: fault_offset %d want %d", rep.FaultOffset, d.badOff)
	}
	if !rep.Undeliverable {
		return "bad-length: partial result not marked undeliverable"
	}
	return ""
}

// resumeScenario interrupts a run at encode-a, then resumes. At least two
// earlier nodes must be reused, resume must be fast and the final checksum
// must equal the clean run.
func (d *demo) resumeScenario() string {
	root := dirFor(d.root, "resume")
	first, err1 := pipeline.Run(root,
		d.input("clip/opening.mp4", d.valid), d.streams,
		defaultScanLimits, d.constraints(),
		map[string]bool{"encode-a": true})
	printReport("resume-interrupted", first, err1, -1, "")
	if !fault.Is(err1, fault.CodeTaskFailed) {
		return "resume: first run should fail at injected interruption"
	}
	if first.BlockedBy == "" {
		return "resume: blocked_by missing after interruption"
	}

	resumed, err := pipeline.Run(root,
		d.input("clip/opening.mp4", d.valid), d.streams,
		defaultScanLimits, d.constraints(), nil)
	printReport("resume-recovered", resumed, err, -1, "")
	if err != nil {
		return "resume: recovery failed: " + err.Error()
	}
	if resumed.ReusedCount() < 2 {
		return fmt.Sprintf("resume: reused=%d want >= 2", resumed.ReusedCount())
	}
	if resumed.ResumeMS < 0 || resumed.ResumeMS >= 5000 {
		return fmt.Sprintf("resume: resume_ms=%d outside [0,5000)", resumed.ResumeMS)
	}
	if resumed.DeliverableCount() != 3 {
		return fmt.Sprintf("resume: assets=%d want 3", resumed.DeliverableCount())
	}
	if resumed.RootSHA != d.normalSHA {
		return "resume: sha256 differs from clean run"
	}
	return ""
}
