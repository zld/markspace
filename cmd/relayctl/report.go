package main

import (
	"fmt"

	"relayctl/internal/fault"
	"relayctl/internal/pipeline"
)

// printReport emits the acceptance fields in a stable key=value layout.
func printReport(name string, rep *pipeline.Report, err error, injected int64, box string) {
	fmt.Printf("scenario=%s\n", name)
	if rep == nil {
		fmt.Printf("  assets=-1 recomputed=-1 blocked_by= fault_offset=-1 "+
			"resume_ms=-1 sha256= error=%q\n", errString(err))
		return
	}
	blocked := rep.BlockedBy
	if blocked == "" && err != nil {
		blocked = "-"
	}
	fmt.Printf("  assets=%d recomputed=%d blocked_by=%s fault_offset=%d "+
		"resume_ms=%d undeliverable=%t sha256=%s\n",
		rep.DeliverableCount(), rep.Recomputed, dash(blocked),
		rep.FaultOffset, rep.ResumeMS, rep.Undeliverable, rep.RootSHA)
	if injected >= 0 {
		fmt.Printf("  injected_offset=%d injected_box=%s\n", injected, box)
	}
	if err != nil {
		fe := fault.As(err)
		fmt.Printf("  fault_code=%s error=%q\n", fe.Code, fe.Msg)
	}
	for _, a := range rep.Assets {
		flag := "intermediate"
		if a.Deliverable {
			flag = "deliverable"
		}
		state := "computed"
		if a.Reused {
			state = "reused"
		}
		if a.BlockedBy != "" {
			state = "blocked:" + a.BlockedBy
		}
		fmt.Printf("  node=%s kind=%s state=%s sha256=%s\n",
			a.NodeKey, flag, state, a.SHA256)
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
