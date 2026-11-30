// Package report renders findings and sample outcomes as a stable, sorted
// text report. Two runs over identical input must produce byte-identical
// output; every line that can vary is derived from integers or SHA-256.
package report

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"

	"medialint/internal/model"
)

// Sample is one generated fixture's outcome.
type Sample struct {
	Name        string
	InputDigest string
	Size        int64
	Codec       string
	Timebase    int64
	Findings    []*model.Error
	// Recovered lists repair ranges that were rebuilt and committed.
	Recovered []model.ByteRange
	// CommittedDigest is the work digest after a successful transaction.
	CommittedDigest string
	// ExpectedNote carries a human note that is excluded from the digest.
	ExpectedNote string
	// Kind classifies the sample for the summary line.
	Kind string
}

// Digest is the stable digest of everything digest-relevant in the sample.
// Notes and ordering of the input slices are normalised away by sorting.
func (s Sample) Digest() string {
	var b strings.Builder
	fmt.Fprintf(&b, "name=%s\ninput=%s\nsize=%d\ncodec=%s\ntb=%d\ncommitted=%s\n",
		s.Name, s.InputDigest, s.Size, s.Codec, s.Timebase, s.CommittedDigest)
	for _, r := range model.MergeByteRanges(s.Recovered) {
		fmt.Fprintf(&b, "recover=%s\n", r)
	}
	findings := append([]*model.Error(nil), s.Findings...)
	model.SortErrors(findings)
	for _, e := range findings {
		b.WriteString("finding=")
		b.WriteString(e.DigestInput())
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// Report is a full run's output.
type Report struct {
	Seed    int64
	Samples []Sample
	// Failures are non-finding, fatal problems (I/O, journal refusal).
	Failures []string
}

// ExitCode selects the process exit code:
//
//	0 - processing and validation passed with no anomalies
//	1 - media anomalies were found (error-severity findings)
//	2 - journal, input, or recovery validation failed
func (r Report) ExitCode() int {
	if len(r.Failures) > 0 {
		return 2
	}
	for _, s := range r.Samples {
		if model.HasError(s.Findings) {
			return 1
		}
	}
	return 0
}

// AggregateDigest digests the whole report in sample order.
func (r Report) AggregateDigest() string {
	var b strings.Builder
	fmt.Fprintf(&b, "seed=%d\n", r.Seed)
	for _, s := range r.Samples {
		fmt.Fprintf(&b, "sample=%s digest=%s\n", s.Name, s.Digest())
	}
	for _, f := range r.Failures {
		fmt.Fprintf(&b, "failure=%s\n", f)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// Write renders the report. The layout is fixed and every varying field is an
// integer or a digest.
func (r Report) Write(w io.Writer) error {
	bw := &errWriter{w: w}
	bw.printf("medialint demo report\n")
	bw.printf("seed: %d\n", r.Seed)
	bw.printf("samples: %d\n", len(r.Samples))
	bw.printf("report-sha256: %s\n", r.AggregateDigest())
	bw.printf("\n")

	for _, s := range r.Samples {
		s.write(bw)
	}

	if len(r.Failures) > 0 {
		bw.printf("failures:\n")
		for _, f := range r.Failures {
			bw.printf("  - %s\n", f)
		}
	}
	bw.printf("\nresult: exit %d (%s)\n", r.ExitCode(), exitReason(r.ExitCode()))
	return bw.err
}

func exitReason(code int) string {
	switch code {
	case 0:
		return "ok"
	case 1:
		return "media anomalies"
	case 2:
		return "journal/input/recovery validation failed"
	default:
		return "unknown"
	}
}

func (s Sample) write(bw *errWriter) {
	counts := model.CountBySeverity(s.Findings)
	bw.printf("sample: %s\n", s.Name)
	bw.printf("  kind: %s\n", s.Kind)
	if s.ExpectedNote != "" {
		bw.printf("  note: %s\n", s.ExpectedNote)
	}
	bw.printf("  input-sha256: %s\n", s.InputDigest)
	bw.printf("  input-bytes: %d\n", s.Size)
	bw.printf("  codec: %s\n", s.Codec)
	bw.printf("  timebase: %d\n", s.Timebase)
	bw.printf("  anomalies: %d (info=%d warn=%d error=%d)\n",
		len(s.Findings), counts[model.SeverityInfo], counts[model.SeverityWarning], counts[model.SeverityError])

	findings := append([]*model.Error(nil), s.Findings...)
	model.SortErrors(findings)
	for i, e := range findings {
		s.writeFinding(bw, i, e)
	}

	if len(s.Recovered) > 0 {
		bw.printf("  recovered-ranges:\n")
		for _, br := range model.MergeByteRanges(s.Recovered) {
			bw.printf("    %s\n", br)
		}
	}
	if s.CommittedDigest != "" {
		bw.printf("  committed-sha256: %s\n", s.CommittedDigest)
	}
	bw.printf("  sample-sha256: %s\n", s.Digest())
	bw.printf("\n")
}

func (s Sample) writeFinding(bw *errWriter, i int, e *model.Error) {
	bw.printf("  [%02d] %s severity=%s stage=%s subject=%s\n", i, e.Code, e.Severity, e.Stage, e.Subject)
	if e.Bytes != nil {
		bw.printf("       bytes: %s\n", e.Bytes)
	} else {
		bw.printf("       bytes: -\n")
	}
	if e.Time != nil && s.Timebase > 0 {
		tb := model.Timebase{Timescale: s.Timebase}
		bw.printf("       time: %s ms=[%d,%d) ticks=[%d,%d)\n",
			e.Time, tb.ToMillis(e.Time.Start), tb.ToMillis(e.Time.End), e.Time.Start, e.Time.End)
	} else {
		bw.printf("       time: -\n")
	}
	if e.FailKind != "" {
		bw.printf("       fail-%s: %d\n", e.FailKind, e.FailAt)
	} else {
		bw.printf("       fail: -\n")
	}
	bw.printf("       deviation: time=%d ticks byte=%d\n", e.TimeDeviation, e.ByteDeviation)
	bw.printf("       digest: %s\n", e.Digest())
}

// errWriter stops writing after the first error while recording it.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) printf(format string, args ...any) {
	if e.err != nil {
		return
	}
	_, e.err = fmt.Fprintf(e.w, format, args...)
}

// SortSamples orders samples by name so the report is independent of
// generation order.
func SortSamples(samples []Sample) {
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].Name < samples[j].Name })
}
