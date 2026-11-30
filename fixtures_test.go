package archive

import (
	"bytes"
	"testing"
)

func TestFixturesDeterministic(t *testing.T) {
	for _, sc := range AllScenarios {
		a := ScenarioFiles(7, sc)
		b := ScenarioFiles(7, sc)
		if !bytes.Equal(a.Media, b.Media) || !bytes.Equal(a.RTP, b.RTP) {
			t.Fatalf("scenario %s not deterministic", sc)
		}
		c := ScenarioFiles(8, sc)
		if bytes.Equal(a.Media, c.Media) {
			t.Fatalf("scenario %s ignores the seed", sc)
		}
	}
}

func TestRPFaultsAccountsExactly(t *testing.T) {
	f := BuildRTP(7, 32, true)
	pkts := ParseRTPFile(f.Data, "rtp", 90000).Ordered
	_, anoms, stats := ReorderStream(pkts, ReorderOptions{WaitWindow: 8})
	if stats.Duplicates != 1 || stats.Reordered != 1 || stats.Missing != 3 || stats.Bursts != 1 {
		t.Fatalf("fault accounting wrong: %+v", stats)
	}
	if len(anoms) != 1 {
		t.Fatalf("one burst expected, got %d", len(anoms))
	}
	if len(f.Events) < 3 {
		t.Fatalf("fixture did not record its injected events: %v", f.Events)
	}
}

func TestFaultMediaHasChecksumAndTruncation(t *testing.T) {
	f := ScenarioFiles(7, ScenarioFaults)
	res := ParseMedia(f.Media, "media")
	ValidateMedia(res)
	var checksum, trunc bool
	for _, a := range res.Anomalies {
		switch a.Code {
		case CodeChecksumMismatch:
			checksum = true
		case CodeTruncatedBlock, CodeTruncatedHeader:
			trunc = true
		}
	}
	if !checksum || !trunc {
		t.Fatalf("checksum=%v trunc=%v anomalies=%v", checksum, trunc, res.Anomalies)
	}
}
