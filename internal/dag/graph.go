package dag

import (
	"fmt"
	"strings"

	"mediakernel/internal/fault"
)

// validate checks name uniqueness, dependency existence and acyclicity, then
// returns a topological order (dependencies before dependents).
func validate(nodes []*Node) (map[string]*Node, []string, error) {
	byName := map[string]*Node{}
	for _, n := range nodes {
		if n == nil || n.Name == "" {
			return nil, nil, fault.New(fault.CodeBadArgument, "node with empty name")
		}
		if n.Input.End < n.Input.Start {
			return nil, nil, fault.New(fault.CodeEmptyRange,
				"node %s has inverted input interval", n.Name).AtNode(n.Name)
		}
		if _, dup := byName[n.Name]; dup {
			return nil, nil, fault.New(fault.CodeDuplicateTrack,
				"duplicate node name %q", n.Name).AtNode(n.Name)
		}
		byName[n.Name] = n
	}
	for _, n := range nodes {
		for _, d := range n.Deps {
			if _, ok := byName[d]; !ok {
				return nil, nil, fault.New(fault.CodeBlockedDependency,
					"node %s depends on unknown node %q", n.Name, d).AtNode(n.Name)
			}
		}
	}
	topo, err := topoSort(byName)
	if err != nil {
		return nil, nil, err
	}
	return byName, topo, nil
}

// Kahn's algorithm; ties broken by name for deterministic ordering.
func topoSort(byName map[string]*Node) ([]string, error) {
	indeg := map[string]int{}
	for name := range byName {
		indeg[name] = 0
	}
	for _, n := range byName {
		indeg[n.Name] = len(n.Deps)
	}
	var ready []string
	for name, d := range indeg {
		if d == 0 {
			ready = append(ready, name)
		}
	}
	var topo []string
	for len(ready) > 0 {
		sortStrings(ready)
		cur := ready[0]
		ready = ready[1:]
		topo = append(topo, cur)
		// Find nodes that depend on cur.
		for _, n := range byName {
			for _, d := range n.Deps {
				if d == cur {
					indeg[n.Name]--
					if indeg[n.Name] == 0 {
						ready = append(ready, n.Name)
					}
				}
			}
		}
	}
	if len(topo) != len(byName) {
		var cycle []string
		for name, d := range indeg {
			if d > 0 {
				cycle = append(cycle, name)
			}
		}
		sortStrings(cycle)
		return nil, fault.New(fault.CodeBlockedDependency,
			"dependency cycle involving %v", cycle)
	}
	return topo, nil
}

// blockingFault identifies the first pending node (in topo order) that cannot
// run and attributes the blockage to its first unfinished dependency. When
// the blocker previously failed, the returned fault carries both the blocked
// node name and the root cause's stable code and byte offset.
func (s *Scheduler) blockingFault(topo []string, pending map[string]bool) error {
	for _, name := range topo {
		if !pending[name] {
			continue
		}
		n := s.nodeByName[name]
		for _, d := range n.Deps {
			if _, done := s.lastResults[d]; !done {
				s.mu.Lock()
				rec, hasRec := s.records[d]
				s.mu.Unlock()
				if hasRec && rec.Status == "failed" && rec.Fault != nil {
					return &fault.Error{
						Code: fault.CodeBlockedDependency,
						Message: fmt.Sprintf("node %s blocked by failed dependency %q: %s",
							name, d, rec.Fault.Message),
						Offset:  rec.Fault.Offset,
						TrackID: rec.Fault.TrackID,
						Node:    name,
					}
				}
				return fault.New(fault.CodeBlockedDependency,
					"node %s blocked by unfinished dependency %q", name, d).AtNode(name)
			}
		}
	}
	return fault.New(fault.CodeUnknown, "scheduler stalled without a ready node")
}

// safeName makes a logical output name filesystem-safe.
func safeName(s string) string {
	r := strings.NewReplacer("/", "_", " ", "_", "..", "_")
	out := r.Replace(s)
	if out == "" {
		return "out"
	}
	return out
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j-1] > a[j]; j-- {
			a[j-1], a[j] = a[j], a[j-1]
		}
	}
}
