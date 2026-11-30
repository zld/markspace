package plan

import "testing"

func TestStateTransitions(t *testing.T) {
	ok := [][2]State{
		{StatePending, StateRunning},
		{StateRunning, StateRendered},
		{StateRendered, StateCommitted},
		{StateRunning, StateFailed},
		{StateFailed, StatePending},
		{StateCanceled, StatePending},
		{StateRunning, StatePending}, // recovery reset
	}
	for _, c := range ok {
		if !CanTransition(c[0], c[1]) {
			t.Fatalf("expected legal %s->%s", c[0], c[1])
		}
	}
	bad := [][2]State{
		{StatePending, StateCommitted},
		{StateCommitted, StatePending},
		{StateRendered, StateRunning},
		{StatePending, StateRendered},
	}
	for _, c := range bad {
		if CanTransition(c[0], c[1]) {
			t.Fatalf("expected illegal %s->%s", c[0], c[1])
		}
	}
	if !StateCommitted.IsTerminal() || StateRunning.IsTerminal() {
		t.Fatal("terminal classification wrong")
	}
}

func TestParamsIsValue(t *testing.T) {
	// Params must remain a plain serializable struct.
	p := Params{TargetKbps: 800, Workers: 4, Overlap: "crop", Codec: "h264"}
	if p.TargetKbps != 800 {
		t.Fatal("param assignment broken")
	}
}
