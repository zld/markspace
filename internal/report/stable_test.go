package report

import (
	"bytes"
	"strings"
	"testing"

	"medialint/internal/model"
)

func sample(name string, findings ...*model.Error) Sample {
	return Sample{
		Name:        name,
		Kind:        "test",
		InputDigest: strings.Repeat("a", 64),
		Size:        100,
		Codec:       "h264",
		Timebase:    90_000,
		Findings:    findings,
	}
}

func TestDigestIndependentOfFindingOrder(t *testing.T) {
	a := model.NewError(model.CodeScanTruncated, "scan", "v").WithBytes(model.ByteRange{Start: 10, End: 20})
	b := model.NewError(model.CodeIndexMissing, "index", "f").WithBytes(model.ByteRange{Start: 30, End: 40})
	s1 := sample("x", a, b)
	s2 := sample("x", b, a)
	if s1.Digest() != s2.Digest() {
		t.Fatal("sample digest must be order-independent")
	}
}

func TestDigestExcludesDetail(t *testing.T) {
	a := model.NewError(model.CodeScanTruncated, "scan", "v").WithBytes(model.ByteRange{Start: 10, End: 20}).WithDetail("one")
	b := model.NewError(model.CodeScanTruncated, "scan", "v").WithBytes(model.ByteRange{Start: 10, End: 20}).WithDetail("two")
	if sample("x", a).Digest() != sample("x", b).Digest() {
		t.Fatal("detail must not change the sample digest")
	}
}

func TestExitCode(t *testing.T) {
	clean := Report{Samples: []Sample{sample("a")}}
	if clean.ExitCode() != 0 {
		t.Fatalf("clean exit=%d", clean.ExitCode())
	}
	bad := Report{Samples: []Sample{sample("a", model.NewError(model.CodeScanTruncated, "scan", "v"))}}
	if bad.ExitCode() != 1 {
		t.Fatalf("bad exit=%d", bad.ExitCode())
	}
	info := Report{Samples: []Sample{sample("a", model.NewError(model.CodeTxnRollback, "txn", "j"))}}
	if info.ExitCode() != 0 {
		t.Fatalf("info-only exit=%d, want 0", info.ExitCode())
	}
	broken := Report{Failures: []string{"boom"}}
	if broken.ExitCode() != 2 {
		t.Fatalf("failure exit=%d", broken.ExitCode())
	}
}

func TestWriteIsStable(t *testing.T) {
	r := Report{Seed: 7, Samples: []Sample{sample("a",
		model.NewError(model.CodeScanTruncated, "scan", "v").WithBytes(model.ByteRange{Start: 1, End: 2}),
		model.NewError(model.CodeIndexMissing, "index", "f").WithBytes(model.ByteRange{Start: 3, End: 4}),
	)}}
	var b1, b2 bytes.Buffer
	if err := r.Write(&b1); err != nil {
		t.Fatal(err)
	}
	if err := r.Write(&b2); err != nil {
		t.Fatal(err)
	}
	if b1.String() != b2.String() {
		t.Fatal("report output is not stable")
	}
	out := b1.String()
	for _, want := range []string{"report-sha256:", "sample-sha256:", "deviation:", "digest:"} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q", want)
		}
	}
}

func TestSortSamplesByName(t *testing.T) {
	r := Report{Samples: []Sample{sample("b"), sample("a")}}
	SortSamples(r.Samples)
	if r.Samples[0].Name != "a" || r.Samples[1].Name != "b" {
		t.Fatalf("samples not sorted: %v", r.Samples)
	}
}
