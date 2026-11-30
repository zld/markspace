package verify

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"mediavault/internal/archive"
	"mediavault/internal/clock"
)

func sampleItem(idx int, code string) Item {
	return Item{
		SampleID:         "sample-x",
		BlockIndex:       idx,
		SourceSamples:    [2]int64{int64(idx) * 32, int64(idx+1) * 32},
		OutputSamples:    [2]int64{int64(idx) * 32, int64(idx+1) * 32},
		TimeErrorSamples: clock.Rational{Num: 0, Den: 1},
		ByteOffset:       int64(idx) * 128,
		ArchiveOffset:    int64(idx) * 128,
		FailureCode:      code,
		SHA256:           hex.EncodeToString(bytes.Repeat([]byte{byte(idx + 1)}, 32)),
		Status:           archive.StatusCommitted,
	}
}

func TestReportContainsAllAcceptanceFields(t *testing.T) {
	r := &Report{SampleID: "sample-x"}
	r.Add(sampleItem(0, ""))
	corrupt := sampleItem(1, archive.ErrBlockCorrupt)
	corrupt.Status = archive.StatusCorrupt
	r.Add(corrupt)
	if err := r.Finalize(); err != nil {
		t.Fatal(err)
	}
	if r.Checked != 2 || r.Failures != 1 {
		t.Fatalf("counts wrong: %+v", r)
	}
	var buf bytes.Buffer
	if err := r.Render(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, field := range []string{
		"sample_id", "source_samples", "output_samples", "time_error_samples",
		"byte_offset", "failure_code", "sha256", "summary_sha256",
	} {
		if !strings.Contains(out, field) {
			t.Fatalf("report missing field %q:\n%s", field, out)
		}
	}
	if !strings.Contains(out, archive.ErrBlockCorrupt) {
		t.Fatal("failure code must appear in rendered report")
	}
}

func TestSummaryStableAcrossReruns(t *testing.T) {
	build := func() *Report {
		r := &Report{SampleID: "sample-x"}
		for i := 0; i < 4; i++ {
			r.Add(sampleItem(i, ""))
		}
		if err := r.Finalize(); err != nil {
			t.Fatal(err)
		}
		return r
	}
	a, b := build(), build()
	if a.Summary != b.Summary {
		t.Fatal("identical items must produce an identical summary digest")
	}
	// Changing one item must change the summary.
	c := build()
	c.Items[2].SHA256 = "deadbeef"
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	if c.Summary == a.Summary {
		t.Fatal("a changed item must change the summary")
	}
}

func TestVerifyBlockAndVolumeTruthfulness(t *testing.T) {
	payload := []byte("block payload")
	sum := sha256.Sum256(payload)
	entry := archive.BlockEntry{
		Index: 0, SHA256: hex.EncodeToString(sum[:]),
		Status: archive.StatusCommitted,
	}
	if code := VerifyBlock(entry, payload); code != "" {
		t.Fatalf("matching block must verify, got %s", code)
	}
	if code := VerifyBlock(entry, []byte("tampered")); code != archive.ErrBlockCorrupt {
		t.Fatalf("want %s, got %q", archive.ErrBlockCorrupt, code)
	}

	r := &Report{}
	r.SetVolume(1200, 1000)
	if !r.VolumeOver {
		t.Fatal("overshooting the target must be reported, not hidden")
	}
	r.SetVolume(900, 1000)
	if r.VolumeOver {
		t.Fatal("within target must not flag overshoot")
	}
}
