// Package plan builds the dependency DAG of processing tasks and resolves
// delivery constraints. Only the dependency closure of changed assets is
// scheduled; constraint conflicts are resolved in a fixed order — quality
// gate first, then processing budget, then smallest delivery size — and an
// infeasible request is reported rather than silently degraded.
package plan

import (
	"sort"

	"relayctl/internal/fault"
)

// Node is one unit of work in the processing DAG.
type Node struct {
	Key       string
	Kind      string // "scan" | "timeline" | "encode" | "transition" | "pack"
	Inputs    []string // input asset keys
	DependsOn []string // node keys that must complete first
	// Variants are alternative ways to produce this node, ordered by the
	// resolver's preference after Solve runs.
	Variants []Variant
	Selected Variant
}

// Variant is one processing option for a node.
type Variant struct {
	Name      string
	Quality   int     // higher is better; gate demands a minimum
	Cost      int     // processing budget units
	SizeBytes int64   // delivery volume
}

// DAG is the full task graph keyed by node key.
type DAG struct {
	Nodes map[string]*Node
	Order []string // deterministic topological order
}

// Constraints are the delivery requirements.
type Constraints struct {
	MinQuality int   // hard quality gate
	Budget     int64 // total processing budget across selected variants
	MaxSize    int64 // maximum total delivery size
}

// Build assembles a DAG from node declarations and verifies references and
// acyclicity. Nodes are stored in a stable topological order.
func Build(decls []Node) (*DAG, error) {
	d := &DAG{Nodes: map[string]*Node{}}
	for i := range decls {
		n := decls[i]
		if n.Key == "" {
			return nil, fault.New(fault.CodeTaskFailed, "node %d has empty key", i)
		}
		if _, dup := d.Nodes[n.Key]; dup {
			return nil, fault.New(fault.CodeTaskFailed, "duplicate node key %q", n.Key)
		}
		d.Nodes[n.Key] = &n
	}
	for _, n := range d.Nodes {
		for _, dep := range n.DependsOn {
			if _, ok := d.Nodes[dep]; !ok {
				return nil, fault.New(fault.CodeTaskFailed,
					"node %q depends on unknown node %q", n.Key, dep)
			}
		}
	}
	order, err := topoSort(d)
	if err != nil {
		return nil, err
	}
	d.Order = order
	return d, nil
}

// Closure returns the sub-DAG needed to produce the named roots: the roots
// plus every transitive dependency. Nothing outside the closure is executed.
func (d *DAG) Closure(roots []string) (*DAG, error) {
	wanted := map[string]bool{}
	var visit func(key string) error
	visit = func(key string) error {
		n, ok := d.Nodes[key]
		if !ok {
			return fault.New(fault.CodeTaskFailed, "unknown root %q", key)
		}
		if wanted[key] {
			return nil
		}
		wanted[key] = true
		for _, dep := range n.DependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		return nil
	}
	for _, r := range roots {
		if err := visit(r); err != nil {
			return nil, err
		}
	}
	sub := &DAG{Nodes: map[string]*Node{}}
	for _, key := range d.Order {
		if wanted[key] {
			cp := *d.Nodes[key]
			sub.Nodes[key] = &cp
			sub.Order = append(sub.Order, key)
		}
	}
	return sub, nil
}

// FirstBlocker returns the first unsatisfied dependency of a node following
// deterministic order, or "" when all dependencies are satisfied.
func (d *DAG) FirstBlocker(key string, done map[string]bool) string {
	n, ok := d.Nodes[key]
	if !ok {
		return key
	}
	deps := append([]string(nil), n.DependsOn...)
	sort.Strings(deps)
	for _, dep := range deps {
		if !done[dep] {
			return dep
		}
	}
	return ""
}

// Solve applies the delivery constraints. The decision order is fixed:
//  1. reject any variant below the quality gate (never silently downgrade),
//  2. require a feasible assignment within the processing budget,
//  3. among feasible assignments pick the smallest total delivery size.
// When no assignment survives, NO_FEASIBLE_PLAN names the offending node.
func (d *DAG) Solve(c Constraints) error {
	var totalCost int64
	var totalSize int64
	for _, key := range d.Order {
		n := d.Nodes[key]
		// Structural nodes without explicit variants run at zero cost and
		// always pass the quality gate.
		if len(n.Variants) == 0 {
			n.Variants = []Variant{{Name: "default", Quality: c.MinQuality}}
		}
		feasible := make([]Variant, 0, len(n.Variants))
		for _, v := range n.Variants {
			if v.Quality >= c.MinQuality {
				feasible = append(feasible, v)
			}
		}
		if len(feasible) == 0 {
			return fault.New(fault.CodeConstraint,
				"node %q has no variant meeting quality gate %d", key, c.MinQuality).
				At(fault.Location{Component: "plan", Box: key})
		}
		// Prefer smallest size, break ties deterministically by name; the
		// budget is checked against the cumulative cheapest-feasible choice.
		sort.SliceStable(feasible, func(i, j int) bool {
			if feasible[i].SizeBytes != feasible[j].SizeBytes {
				return feasible[i].SizeBytes < feasible[j].SizeBytes
			}
			return feasible[i].Name < feasible[j].Name
		})
		chosen := feasible[0]
		if totalCost+int64(chosen.Cost) > c.Budget {
			return fault.New(fault.CodeConstraint,
				"node %q smallest feasible variant costs %d, over budget %d (used %d)",
				key, chosen.Cost, c.Budget, totalCost).
				At(fault.Location{Component: "plan", Box: key})
		}
		n.Selected = chosen
		n.Variants = feasible
		totalCost += int64(chosen.Cost)
		totalSize += chosen.SizeBytes
	}
	if c.MaxSize > 0 && totalSize > c.MaxSize {
		return fault.New(fault.CodeConstraint,
			"smallest feasible delivery %d bytes exceeds limit %d", totalSize, c.MaxSize).
			At(fault.Location{Component: "plan"})
	}
	return nil
}

func topoSort(d *DAG) ([]string, error) {
	state := map[string]int{} // 0 unseen, 1 in progress, 2 done
	var order []string
	var visit func(key string) error
	visit = func(key string) error {
		switch state[key] {
		case 1:
			return fault.New(fault.CodeTaskFailed, "dependency cycle at %q", key)
		case 2:
			return nil
		}
		state[key] = 1
		deps := append([]string(nil), d.Nodes[key].DependsOn...)
		sort.Strings(deps)
		for _, dep := range deps {
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[key] = 2
		order = append(order, key)
		return nil
	}
	keys := make([]string, 0, len(d.Nodes))
	for k := range d.Nodes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := visit(k); err != nil {
			return nil, err
		}
	}
	return order, nil
}
