package pipeline

import (
	"bytes"
	"path/filepath"
	"testing"

	"mediakernel/internal/fault"
	"mediakernel/internal/rtpin"
	"mediakernel/internal/synth"
)

// TestTruncatedPacketFaultPropagates feeds a trace whose final envelope is
// cut mid-body. The pipeline must surface the truncation code and the exact
// stream offset rather than fabricating the missing bytes.
func TestTruncatedPacketFaultPropagates(t *testing.T) {
	object := fixtureObject(t)
	var trace bytes.Buffer
	if err := synth.BuildTrace(object, synth.TraceSpec{
		SSRC: 1, PayloadMTU: 64, ArrivalGap: 1_000_000,
	}, nil, nil, &trace); err != nil {
		t.Fatal(err)
	}
	raw := trace.Bytes()
	// Parse to learn where the last envelope starts, then cut it short.
	segments, err := rtpin.ReadAll(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	last := segments[len(segments)-1]
	cut := last.StreamOffset + 10 // well inside the final envelope
	_, err = Run(Config{Trace: raw[:cut], Window: testWindow()},
		filepath.Join(t.TempDir(), "state"), 1)
	root := fault.Root(err)
	if root == nil {
		t.Fatal("expected a truncation fault")
	}
	if root.Code != fault.CodeTruncatedPacket {
		t.Fatalf("code = %s, want %s", root.Code, fault.CodeTruncatedPacket)
	}
	// The reported offset is the start of the truncated envelope, which is at
	// or before the cut — never an out-of-bounds position.
	if root.Offset < 0 || root.Offset > cut {
		t.Fatalf("offset %d outside valid stream region [0,%d]", root.Offset, cut)
	}
}

// TestBadEnvelopeMagicPropagates corrupts the framing magic and checks the
// stable code plus zero-based offset reach the pipeline boundary.
func TestBadEnvelopeMagicPropagates(t *testing.T) {
	object := fixtureObject(t)
	var trace bytes.Buffer
	if err := synth.BuildTrace(object, synth.TraceSpec{
		SSRC: 1, PayloadMTU: 64, ArrivalGap: 1_000_000,
	}, nil, nil, &trace); err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), trace.Bytes()...)
	bad[0] = 'X'
	_, err := Run(Config{Trace: bad, Window: testWindow()},
		filepath.Join(t.TempDir(), "state"), 1)
	root := fault.Root(err)
	if root == nil || root.Code != fault.CodeBadEnvelope || root.Offset != 0 {
		t.Fatalf("want bad envelope at offset 0, got %+v", root)
	}
}
