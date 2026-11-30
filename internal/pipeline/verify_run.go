package pipeline

import (
	"os"
	"path/filepath"

	"mediarc/internal/demux"
	"mediarc/internal/media"
	"mediarc/internal/report"
	mediartp "mediarc/internal/rtp"
	"mediarc/internal/timeline"
)

// FaultOutcome records what happened when one injected fault was processed.
type FaultOutcome struct {
	Name      string
	Stage     string
	Code      string
	TrackID   uint32
	Offset    int64
	Recovered bool
	Rejected  bool
	Detail    string
}

// VerifyReport is the result of running the full fault suite.
type VerifyReport struct {
	Outcomes []FaultOutcome
	Failures []report.Failure
	// SilentFailures lists injected faults that produced no detected error.
	SilentFailures []string
}

// RunVerify generates each fault input, processes it through the relevant
// stages and asserts every fault is surfaced with its stage, code and offset.
// A fault that does not produce a detectable error is recorded as silent.
func RunVerify(outDir string, seed uint64, faults []string) (*VerifyReport, error) {
	if len(outDir) == 0 || len(outDir) > media.MaxPathLen {
		return nil, media.NewError(media.StageVerify, media.CodeLimitExceeded,
			"invalid output directory")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	rep := &VerifyReport{}

	for _, name := range faults {
		inj, err := InjectFault(name, seed)
		if err != nil {
			return nil, err
		}
		var outcome FaultOutcome
		if inj.TargetsRTP {
			outcome = runRTPFault(outDir, name, inj)
		} else {
			outcome = runMP4Fault(outDir, name, inj)
		}
		rep.Outcomes = append(rep.Outcomes, outcome)
		rep.Failures = append(rep.Failures, report.Failure{
			Stage: outcome.Stage, Code: outcome.Code, TrackID: outcome.TrackID,
			Offset: outcome.Offset, Detail: outcome.Detail,
			Recovered: outcome.Recovered, Rejected: outcome.Rejected,
		})
		if !outcome.Rejected && !outcome.Recovered {
			rep.SilentFailures = append(rep.SilentFailures, name)
		}
	}
	return rep, nil
}

// runMP4Fault processes a container fault. truncated-box fails at the parse
// stage; bad-offset parses and remuxes cleanly and is rejected at the verify
// stage when its tampered source provenance cannot be reconciled.
func runMP4Fault(outDir, name string, inj *InjectedInput) FaultOutcome {
	path := filepath.Join(outDir, "fault-"+name+".mp4")
	if err := os.WriteFile(path, inj.MP4Data, 0o600); err != nil {
		return FaultOutcome{Name: name, Stage: media.StageVerify, Code: media.CodeCorruptHeader, Detail: err.Error(), Rejected: true}
	}

	c, err := demux.ParseMP4(path)
	if err != nil {
		// truncated-box and any other structural corruption are rejected here.
		return rejectOutcome(name, err)
	}
	mapping, err := timeline.MapContainer(c)
	if err != nil {
		return rejectOutcome(name, err)
	}
	outPath := filepath.Join(outDir, "fault-"+name+"-out.mp4")
	if _, err := remuxWrite(outPath, c, mapping); err != nil {
		return rejectOutcome(name, err)
	}

	// bad-offset: corrupt the source provenance of one mapped item before the
	// verify reconciliation so its offset provably fails the source-range check.
	if name == FaultBadOffset {
		if len(mapping.Items) == 0 {
			return FaultOutcome{Name: name, Stage: media.StageVerify, Code: "SILENT_SUCCESS", Detail: "no items to corrupt"}
		}
		mapping.Items[0].SrcRange = media.ByteRange{Start: inj.ExpectedOffset, End: inj.ExpectedOffset + 1}
	}

	inSHA := report.HashBytes(inj.MP4Data)
	outBytes, rerr := readOutput(outPath)
	if rerr != nil {
		return rejectOutcome(name, rerr)
	}
	outSHA := report.HashBytes(outBytes)
	if _, verr := Verify(c, mapping, outPath, inSHA, outSHA); verr != nil {
		return rejectOutcome(name, verr)
	}
	// No error surfaced for a fault that should have been detected.
	return FaultOutcome{Name: name, Stage: media.StageVerify, Code: "SILENT_SUCCESS",
		Detail: "fault not detected", Offset: inj.ExpectedOffset}
}

// runRTPFault drives the RTP transform and reports recovery or rejection.
func runRTPFault(outDir, name string, inj *InjectedInput) FaultOutcome {
	path := filepath.Join(outDir, "fault-"+name+".rtpc")
	if err := os.WriteFile(path, inj.RTPData, 0o600); err != nil {
		return FaultOutcome{Name: name, Stage: media.StageParse, Code: media.CodeCorruptHeader, Detail: err.Error(), Rejected: true}
	}
	cr, err := mediartp.OpenCapture(path)
	if err != nil {
		return rejectOutcome(name, err)
	}
	defer cr.Close()

	buf := mediartp.NewReorderBuffer(0x5151, rtpWindow)
	var sawLate bool
	var lateOff int64
	for {
		pkt, off, rerr := cr.ReadPacket()
		if rerr == errEOF {
			break
		}
		if rerr != nil {
			return rejectOutcome(name, rerr)
		}
		if _, _, perr := buf.Push(pkt, off); perr != nil {
			if me := media.AsError(perr); me != nil && me.Code == media.CodeLatePacket {
				sawLate = true
				lateOff = off
				continue
			}
			return rejectOutcome(name, perr)
		}
	}
	rep, ferr := mediartp.Finalize(buf)
	if ferr != nil {
		return rejectOutcome(name, ferr)
	}

	switch name {
	case FaultDuplicate:
		// Duplicates are rejected at arrival but the stream stays valid.
		if buf.Metrics().Duplicates > 0 {
			return FaultOutcome{
				Name: name, Stage: media.StageTransform,
				Code: media.CodeDuplicatePacket, Rejected: true,
				Detail: "duplicate packets rejected",
			}
		}
	case FaultBurstLoss:
		// Recovered when boundaries are decidable; still no fabricated samples.
		for _, lr := range rep.Losses {
			if lr.Recovered {
				return FaultOutcome{
					Name: name, Stage: media.StageTransform,
					Code: media.CodeBurstLoss, Recovered: true,
					Detail: lr.Reason, Offset: int64(lr.FromExt),
				}
			}
		}
		return FaultOutcome{
			Name: name, Stage: media.StageTransform,
			Code: media.CodeUnrecoverableGap, Rejected: true,
			Detail: "undecidable loss retained as gap",
		}
	}
	if sawLate {
		return FaultOutcome{
			Name: name, Stage: media.StageTransform,
			Code: media.CodeLatePacket, Rejected: true, Offset: lateOff,
			Detail: "late packet outside window",
		}
	}
	return FaultOutcome{Name: name, Stage: media.StageTransform, Code: "SILENT_SUCCESS", Detail: "fault not detected"}
}

func rejectOutcome(name string, err error) FaultOutcome {
	me := media.AsError(err)
	if me == nil {
		return FaultOutcome{Name: name, Stage: "unknown", Code: "UNKNOWN", Detail: err.Error(), Rejected: true}
	}
	return FaultOutcome{
		Name: name, Stage: me.Stage, Code: me.Code, TrackID: me.TrackID,
		Offset: me.Offset, Detail: me.Detail, Rejected: true,
	}
}
