package pipeline

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"mediasync/internal/fault"
	"mediasync/internal/store"
	"mediasync/internal/timeline"
)

func testGraph(t *testing.T) *timeline.Graph {
	t.Helper()
	g, _ := timeline.NewGraph(timeline.MustRational(90000, 1))
	for _, tr := range []timeline.Track{
		{ID: 1, Kind: timeline.KindVideo, Timescale: timeline.MustRational(90000, 1), DurationTicks: 90000},
		{ID: 2, Kind: timeline.KindAudio, Timescale: timeline.MustRational(48000, 1), DurationTicks: 48000, Deps: []uint32{1}},
		{ID: 3, Kind: timeline.KindSubtitle, Timescale: timeline.MustRational(1000, 1), DurationTicks: 1000, Deps: []uint32{2}},
	} {
		if err := g.Add(tr); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.TempDir(), "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	return s
}

func stagesOf(execOrder *[]string) []Stage {
	mk := func(key string, track uint32) Stage {
		return Stage{Key: key, Track: track, Produce: func(context.Context) ([]byte, error) {
			*execOrder = append(*execOrder, key)
			return []byte("artifact:" + key), nil
		}}
	}
	return []Stage{mk("subs", 3), mk("video", 1), mk("audio", 2)}
}

func TestRunDependencyOrderAndReuse(t *testing.T) {
	g := testGraph(t)
	s := newStore(t)
	var order []string
	rep := Run(context.Background(), g, s, stagesOf(&order), Options{FailFast: true})
	if !rep.Complete || rep.Errors() != 0 {
		t.Fatalf("run incomplete: %+v", rep)
	}
	want := []string{"video", "audio", "subs"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("execution order %v, want %v", order, want)
		}
	}
	if rep.Store.Published != 3 || rep.Store.Duplicates != 0 {
		t.Fatalf("store stats = %+v", rep.Store)
	}

	// Rerun: every artifact must be reused, none republished.
	s2 := reopen(t, s)
	var order2 []string
	rep2 := Run(context.Background(), g, s2, stagesOf(&order2), Options{FailFast: true})
	if !rep2.Complete {
		t.Fatalf("rerun incomplete: %+v", rep2)
	}
	if rep2.Store.Reused != 3 || rep2.Store.Published != 0 {
		t.Fatalf("rerun stats = %+v", rep2.Store)
	}
	if rep2.Store.Duplicates != 0 || rep2.Store.Unrecorded != 0 {
		t.Fatalf("rerun published duplicates: %+v", rep2.Store)
	}
	// Execution order must be identical.
	for i := range want {
		if order2[i] != want[i] {
			t.Fatalf("rerun order %v differs", order2)
		}
	}
}

func reopen(t *testing.T, prev *store.Store) *store.Store {
	t.Helper()
	s, err := store.Open(prev.Dir(), prev.Task())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPlanRejectsBadStages(t *testing.T) {
	g := testGraph(t)
	stages := []Stage{
		{Key: "a", Track: 1, Produce: okProducer},
		{Key: "a", Track: 2, Produce: okProducer},
		{Key: "b", Track: 99, Produce: okProducer},
		{Key: "c"},
	}
	_, rep := Plan(g, stages)
	kinds := map[fault.Kind]int{}
	for _, f := range rep.Faults {
		kinds[f.Kind]++
	}
	if kinds[fault.KindPublishConflict] != 1 || kinds[fault.KindMissingAnchor] < 2 {
		t.Fatalf("bad stages not reported: %+v", rep.Faults)
	}
}

func okProducer(context.Context) ([]byte, error) { return []byte("x"), nil }

func TestPlanMissingDependencyBlocksRun(t *testing.T) {
	g := testGraph(t)
	s := newStore(t)
	var order []string
	if err := g.Add(timeline.Track{ID: 9, Timescale: timeline.MustRational(1, 1), Deps: []uint32{77}}); err != nil {
		t.Fatal(err)
	}
	rep := Run(context.Background(), g, s, stagesOf(&order), Options{})
	if len(order) != 0 {
		t.Fatalf("stages ran despite invalid graph: %v", order)
	}
	if rep.Errors() == 0 || rep.Complete {
		t.Fatalf("invalid graph not reported: %+v", rep)
	}
}

func TestVerifyFailureStopsBeforePublish(t *testing.T) {
	g := testGraph(t)
	s := newStore(t)
	stages := []Stage{{
		Key: "video", Track: 1,
		Produce: okProducer,
		Verify: func([]byte) fault.Report {
			rep := fault.Report{}
			rep.Add(fault.Fault{Kind: fault.KindArtifactMismatch, Detail: "hash mismatch"})
			return rep
		},
	}}
	rep := Run(context.Background(), g, s, stages, Options{})
	if rep.Complete {
		t.Fatal("failed verification must not complete")
	}
	if len(s.Recorded()) != 0 {
		t.Fatalf("failed stage was published: %+v", s.Recorded())
	}
	if rep.Stages[0].Faults.Errors() != 1 {
		t.Fatalf("stage faults = %+v", rep.Stages[0].Faults)
	}
}

func TestProduceErrorAndCancel(t *testing.T) {
	g := testGraph(t)
	s := newStore(t)
	stages := []Stage{
		{Key: "video", Track: 1, Produce: func(context.Context) ([]byte, error) {
			return nil, errors.New("decoder exploded")
		}},
		{Key: "audio", Track: 2, Produce: okProducer},
	}
	rep := Run(context.Background(), g, s, stages, Options{FailFast: true})
	if rep.Complete || len(rep.Stages) != 1 {
		t.Fatalf("fail-fast did not stop: %+v", rep)
	}
	if rep.Stages[0].Err != "decoder exploded" {
		t.Fatalf("stage error = %q", rep.Stages[0].Err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var order []string
	rep = Run(ctx, g, s, stagesOf(&order), Options{})
	if len(order) != 0 || rep.Complete {
		t.Fatalf("cancelled run executed stages: %v", order)
	}
}

func TestDeterministicReport(t *testing.T) {
	g := testGraph(t)
	s := newStore(t)
	var order []string
	rep := Run(context.Background(), g, s, stagesOf(&order), Options{})
	a, err := MarshalReport(rep)
	if err != nil {
		t.Fatal(err)
	}
	rep2 := Run(context.Background(), g, reopen(t, s), stagesOf(&order), Options{})
	b, err := MarshalReport(rep2)
	if err != nil {
		t.Fatal(err)
	}
	// Action fields legitimately differ (published vs reused); the stable
	// parts must match: hashes and order.
	if len(a) == 0 || len(b) == 0 {
		t.Fatal("empty report")
	}
	for _, st := range rep.Stages {
		found := false
		for _, st2 := range rep2.Stages {
			if st.Key == st2.Key && st.SHA256 == st2.SHA256 && st.Size == st2.Size {
				found = true
			}
		}
		if !found {
			t.Fatalf("stage %q hash changed across runs", st.Key)
		}
	}
	if fmt.Sprint(rep.Order) != fmt.Sprint(rep2.Order) {
		t.Fatal("plan order changed across runs")
	}
}
