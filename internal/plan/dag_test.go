package plan

import (
	"testing"

	"relayctl/internal/fault"
)

func sampleDAG(t *testing.T) *DAG {
	t.Helper()
	d, err := Build([]Node{
		{Key: "pack-a", Kind: "pack", DependsOn: []string{"enc-a", "tr"}},
		{Key: "pack-b", Kind: "pack", DependsOn: []string{"enc-b"}},
		{Key: "enc-a", Kind: "encode", DependsOn: []string{"scan-a", "tl"},
			Variants: []Variant{{Name: "low", Quality: 4, Cost: 2, SizeBytes: 50},
				{Name: "high", Quality: 9, Cost: 5, SizeBytes: 90}}},
		{Key: "enc-b", Kind: "encode", DependsOn: []string{"scan-b"},
			Variants: []Variant{{Name: "low", Quality: 5, Cost: 3, SizeBytes: 40}}},
		{Key: "scan-a", Kind: "scan"},
		{Key: "scan-b", Kind: "scan"},
		{Key: "tl", Kind: "timeline"},
		{Key: "tr", Kind: "transition", DependsOn: []string{"tl"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTopoAndClosure(t *testing.T) {
	d := sampleDAG(t)
	pos := map[string]int{}
	for i, k := range d.Order {
		pos[k] = i
	}
	for _, n := range d.Nodes {
		for _, dep := range n.DependsOn {
			if pos[dep] >= pos[n.Key] {
				t.Fatalf("dependency %s must precede %s", dep, n.Key)
			}
		}
	}
	sub, err := d.Closure([]string{"pack-a"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"pack-a": true, "enc-a": true, "scan-a": true,
		"tl": true, "tr": true}
	if len(sub.Nodes) != len(want) {
		t.Fatalf("closure size = %d, want %d", len(sub.Nodes), len(want))
	}
	for k := range want {
		if sub.Nodes[k] == nil {
			t.Errorf("closure missing %s", k)
		}
	}
	if sub.Nodes["pack-b"] != nil {
		t.Error("closure must not include unrelated branch")
	}
}

func TestFirstBlocker(t *testing.T) {
	d := sampleDAG(t)
	done := map[string]bool{"scan-a": true, "tl": true}
	if b := d.FirstBlocker("enc-a", done); b != "" {
		t.Fatalf("enc-a should be runnable, blocker=%s", b)
	}
	done["enc-a"] = true
	b := d.FirstBlocker("pack-a", done)
	if b != "tr" {
		t.Fatalf("first blocker = %q, want tr", b)
	}
}

func TestSolveQualityGateFirst(t *testing.T) {
	d := sampleDAG(t)
	// Gate of 8 rules out enc-b's only variant (quality 5): no silent drop.
	err := d.Solve(Constraints{MinQuality: 8, Budget: 100, MaxSize: 1 << 20})
	if !fault.Is(err, fault.CodeConstraint) {
		t.Fatalf("want NO_FEASIBLE_PLAN, got %v", err)
	}
}

func TestSolveBudgetThenSize(t *testing.T) {
	d := sampleDAG(t)
	// Gate 4 keeps every variant; enc-a should choose its smaller "low".
	if err := d.Solve(Constraints{MinQuality: 4, Budget: 100, MaxSize: 0}); err != nil {
		t.Fatal(err)
	}
	if d.Nodes["enc-a"].Selected.Name != "low" {
		t.Fatalf("smallest-size variant not selected: %+v", d.Nodes["enc-a"].Selected)
	}
	// Tight budget rejects the cumulative cost instead of degrading quality.
	d2 := sampleDAG(t)
	err := d2.Solve(Constraints{MinQuality: 9, Budget: 6, MaxSize: 0})
	if !fault.Is(err, fault.CodeConstraint) {
		t.Fatalf("budget conflict must be explicit, got %v", err)
	}
}

func TestSolveDeliverySizeCap(t *testing.T) {
	d := sampleDAG(t)
	err := d.Solve(Constraints{MinQuality: 4, Budget: 100, MaxSize: 60})
	if !fault.Is(err, fault.CodeConstraint) {
		t.Fatalf("size cap conflict must be explicit, got %v", err)
	}
}

func TestBuildRejectsBadGraph(t *testing.T) {
	if _, err := Build([]Node{{Key: "a", DependsOn: []string{"ghost"}}}); !fault.Is(err, fault.CodeTaskFailed) {
		t.Fatalf("dangling dependency not rejected: %v", err)
	}
	if _, err := Build([]Node{
		{Key: "a", DependsOn: []string{"b"}},
		{Key: "b", DependsOn: []string{"a"}},
	}); !fault.Is(err, fault.CodeTaskFailed) {
		t.Fatalf("cycle not rejected: %v", err)
	}
}
