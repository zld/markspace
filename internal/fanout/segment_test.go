package fanout

import (
	"bytes"
	"math/rand"
	"testing"
)

func payload(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i*31 + 7)
	}
	return p
}

func TestTransferDedupAndReorder(t *testing.T) {
	layer := Layer{Name: "low", Bitrate: 400_000}
	src := payload(1000)
	out, dups, gaps, packets, err := Transfer(layer, 0, 123456, src, rand.New(rand.NewSource(1)), 0)
	if err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	if !bytes.Equal(out, src) {
		t.Fatalf("reassembled payload differs (%d vs %d bytes)", len(out), len(src))
	}
	if len(gaps) != 0 {
		t.Fatalf("unexpected gaps: %+v", gaps)
	}
	if dups == 0 {
		t.Fatalf("expected duplicate packets to be injected and deduplicated")
	}
	if packets != (len(src)+MaxPayload-1)/MaxPayload {
		t.Fatalf("packets = %d", packets)
	}
}

func TestTransferLossRecordsGaps(t *testing.T) {
	layer := Layer{Name: "high", Bitrate: 1_500_000}
	src := payload(2000)
	out, _, gaps, _, err := Transfer(layer, 1, 90000, src, rand.New(rand.NewSource(2)), 0.5)
	if err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	if len(gaps) == 0 {
		t.Fatalf("expected gaps at 50%% loss")
	}
	if len(out) >= len(src) {
		t.Fatalf("gaps must not be fabricated: got %d of %d bytes", len(out), len(src))
	}
	// Deterministic: same seed, same gaps.
	_, _, gaps2, _, _ := Transfer(layer, 1, 90000, src, rand.New(rand.NewSource(2)), 0.5)
	if len(gaps) != len(gaps2) || gaps[0] != gaps2[0] {
		t.Fatalf("non-deterministic loss simulation")
	}
}

func TestLayerNameValidation(t *testing.T) {
	if err := (Layer{Name: "../evil"}).Valid(); err == nil {
		t.Fatalf("unsafe layer name accepted")
	}
	if err := (Layer{Name: "low-400k"}).Valid(); err != nil {
		t.Fatalf("valid layer name rejected: %v", err)
	}
}
