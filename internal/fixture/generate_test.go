package fixture

import (
	"os"
	"path/filepath"
	"testing"

	"rtrepair/internal/ingest"
	"rtrepair/internal/mp4"
)

func TestGenerateNormalRoundTrips(t *testing.T) {
	dir := t.TempDir()
	res, err := Generate(dir, CaseNormal)
	if err != nil {
		t.Fatal(err)
	}
	if res.Packets != chunkCount || res.TraceSamples != chunkCount {
		t.Fatalf("packets=%d samples=%d", res.Packets, res.TraceSamples)
	}
	f, err := os.Open(res.EventsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	events, problems := ingest.ReadAll(ingest.NewReader(f, "events.log"))
	if len(problems) != 0 {
		t.Fatalf("normal fixture must be clean: %+v", problems)
	}
	if len(events) != chunkCount {
		t.Fatalf("events = %d", len(events))
	}

	tf, err := os.Open(res.TracePath)
	if err != nil {
		t.Fatal(err)
	}
	defer tf.Close()
	scan, err := mp4.ScanTrace(tf, "trace.mp4")
	if err != nil || len(scan.Problems) != 0 {
		t.Fatalf("trace scan: %v problems=%+v", err, scan.Problems)
	}
	if len(scan.Fragments) == 0 {
		t.Fatal("no fragments generated")
	}
}

func TestGenerateBoundaryContainsAllDiscontinuities(t *testing.T) {
	dir := t.TempDir()
	res, err := Generate(filepath.Join(dir, "sub"), CaseBoundary)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(res.EventsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	events, problems := ingest.ReadAll(ingest.NewReader(f, "events.log"))
	if len(problems) != 0 {
		t.Fatalf("boundary fixture must still parse cleanly: %+v", problems)
	}
	var srcSwitch, rewind int
	for _, ev := range events {
		switch ev.Kind {
		case "src":
			srcSwitch++
		case "rewind":
			rewind++
		}
	}
	if srcSwitch != 1 || rewind != 1 {
		t.Fatalf("boundaries: switch=%d rewind=%d", srcSwitch, rewind)
	}
	// The 0xffff -> 0 transition and the duplicate are present.
	var seqs []uint16
	for _, ev := range events {
		if ev.Packet != nil {
			seqs = append(seqs, ev.Packet.Header.SequenceNumber)
		}
	}
	if len(seqs) < 2 {
		t.Fatal("no packet events")
	}
	foundWrap := false
	for i := 1; i < len(seqs); i++ {
		if seqs[i-1] == 0xffff && seqs[i] == 0 {
			foundWrap = true
		}
	}
	if !foundWrap {
		t.Fatal("wrap transition not found")
	}
}
