package report

import (
	"bytes"
	"strings"
	"testing"

	"mediatrace/internal/fixture"
	"mediatrace/internal/ingest"
	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
	"mediatrace/internal/validate"
	"mediatrace/internal/worker"
)

func pipeline(t *testing.T, name string, budget int64, policy ingest.Source) (
	*rebuild.State, rebuild.Metrics, *planner.Plan, *worker.Result, validate.Report) {
	t.Helper()
	b := fixture.Build(name)
	mxf, _ := ingest.ParseMXF(b.MXF)
	mp4, _ := ingest.ParseMP4(b.MP4)
	ev, _ := ingest.ParseEvents(b.Events)
	rt, _ := ingest.ParseRTP(b.RTP)
	in := rebuild.Input{MXF: mxf, MP4: mp4, Events: ev, RTP: rt, ColorPolicy: policy}
	st := rebuild.Build(in)
	m := rebuild.CountMetrics(in, st)
	plan := planner.Choose(planner.CandidatesFromState(st, m), budget, planner.DefaultGate())
	res := worker.Run(st, &plan, 4)
	vr := validate.Check(st, m, &plan, res)
	return st, m, &plan, res, vr
}

func TestStableHashesAcrossRuns(t *testing.T) {
	st1, m1, p1, r1, v1 := pipeline(t, "normal", 120, ingest.SourceMXF)
	st2, m2, p2, r2, v2 := pipeline(t, "normal", 120, ingest.SourceMXF)

	sum1 := BuildSummary("normal", m1, p1, r1, st1, v1)
	sum2 := BuildSummary("normal", m2, p2, r2, st2, v2)
	if Hash(sum1) != Hash(sum2) {
		t.Fatal("summary hash must be stable across runs")
	}
	if MappingHash(r1) != MappingHash(r2) {
		t.Fatal("mapping hash must be stable across runs")
	}
	if len(Hash(sum1)) != 64 {
		t.Fatalf("sha256 hex length = %d", len(Hash(sum1)))
	}
}

func TestTextReportContainsRequiredFields(t *testing.T) {
	st, m, p, r, vr := pipeline(t, "normal", 120, ingest.SourceMXF)
	var buf bytes.Buffer
	tr, err := WriteText(&buf, st, m, p, r, vr, "normal")
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"items=12", "missing=1", "duplicates=2",
		"input_bytes=", "output_bytes=", "byte_delta=",
		"summary_sha256=", "mapping_sha256=", "validation=PASS",
		"src_offset", "late_ns",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q\n%s", want, out)
		}
	}
	if tr.SummaryHash == "" || tr.MapHash == "" {
		t.Fatal("hashes must be returned")
	}
}

func TestDamagedReportShowsOffsets(t *testing.T) {
	st, m, p, r, vr := pipeline(t, "damaged", 120, ingest.SourceMXF)
	var buf bytes.Buffer
	if _, err := WriteText(&buf, st, m, p, r, vr, "damaged"); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "@") || !strings.Contains(out, "validation=PASS") {
		t.Fatalf("damage offsets and pass status expected:\n%s", out)
	}
}

func TestInfeasibleReportFails(t *testing.T) {
	st, m, p, r, vr := pipeline(t, "recovery", 10, ingest.SourceMXF)
	var buf bytes.Buffer
	tr, err := WriteText(&buf, st, m, p, r, vr, "recovery")
	if err != nil {
		t.Fatal(err)
	}
	if tr.Summary.Passed {
		t.Fatal("infeasible run must not pass")
	}
	if !strings.Contains(buf.String(), "INFEASIBLE") {
		t.Fatalf("want INFEASIBLE in output:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "validation=FAIL") {
		t.Fatal("want validation=FAIL")
	}
}

func TestBoundaryConflictReport(t *testing.T) {
	st, m, p, r, vr := pipeline(t, "boundary", 120, "")
	var buf bytes.Buffer
	WriteText(&buf, st, m, p, r, vr, "boundary")
	out := buf.String()
	if !strings.Contains(out, ingest.CodeColorAmbiguous) || !strings.Contains(out, "validation=FAIL") {
		t.Fatalf("want color ambiguity failure:\n%s", out)
	}
}
