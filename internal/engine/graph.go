// Package engine plans over immutable objects. It has no filesystem, Git,
// command execution or database dependency.
package engine

import (
	"cmp"
	"slices"
	"strings"

	"github.com/lynicis/undoanything/internal/domain"
)

type region struct {
	owner  string
	lines  domain.Range
	atomic bool
}

func Intersects(a, b domain.Range, k int) bool {
	return a.Start <= b.Start+max(1, b.Count)-1+k && b.Start <= a.Start+max(1, a.Count)-1+k
}
func atomic(c domain.Change) bool {
	return c.Binary || c.Rename != "" || c.Old.Mode != c.New.Mode || len(c.Hunks) == 0 || domain.Artifact(c.Path)
}

// Carry prior ownership forward. Line numbers recorded at two different
// boundaries aren't directly comparable after insertions or deletions.
func advance(prior *region, change domain.Change, contextLines int) bool {
	if prior.atomic || atomic(change) {
		prior.atomic = true
		return true
	}
	start, end := prior.lines.Start, prior.lines.End()
	hit := false
	for _, hunk := range change.Hunks {
		hit = hit || Intersects(prior.lines, hunk.Old, contextLines)
		delta := hunk.New.Count - hunk.Old.Count
		switch {
		case hunk.Old == prior.lines:
			start, end = hunk.New.Start, hunk.New.End()
		case hunk.Old.End() <= prior.lines.Start:
			start += delta
			end += delta
		case hunk.Old.Start < prior.lines.End():
			start = min(start, hunk.New.Start)
			end = max(hunk.New.End(), end+delta)
		}
	}
	prior.lines = domain.Range{Start: start, Count: end - start}
	return hit
}

func overlapEdges(edges []domain.Edge, regions map[string][]region, seg domain.Segment, k int) []domain.Edge {
	for _, change := range seg.Changes {
		prior := regions[change.Path]
		for i := range prior {
			r := &prior[i]
			if advance(r, change, k) && seg.Feature != "" && r.owner != seg.Feature && r.owner != domain.Unowned {
				edges = append(edges, domain.Edge{
					From: seg.Feature, To: r.owner, Evidence: domain.Overlap, Path: change.Path,
				})
			}
		}
		if seg.Feature == "" {
			continue
		}
		if atomic(change) {
			prior = append(prior, region{owner: seg.Feature, atomic: true})
		} else {
			for _, hunk := range change.Hunks {
				prior = append(prior, region{owner: seg.Feature, lines: hunk.New})
			}
		}
		regions[change.Path] = prior
	}
	return edges
}

func ownerAt(regions map[string][]region, loc domain.Location) string {
	for _, r := range slices.Backward(regions[loc.Path]) {
		if r.atomic || r.lines.Start <= loc.Line && loc.Line < r.lines.End() {
			return r.owner
		}
	}
	return ""
}

func dependencies(state domain.State, k int) []domain.Edge {
	edges := slices.Clone(state.Edges)
	regions := map[string][]region{}
	for _, seg := range state.Segments {
		if !state.Features[seg.Feature].Removed() {
			edges = overlapEdges(edges, regions, seg, k)
		}
	}
	for _, ref := range state.References {
		def, use := ownerAt(regions, ref.Definition), ownerAt(regions, ref.Use)
		if def == "" || def == domain.Unowned || use == "" || use == def {
			continue
		}
		edges = append(edges, domain.Edge{
			From: use, To: def, Evidence: domain.Structural, Path: ref.Use.Path,
			Detail: ref.Definition.Path + ": " + ref.Symbol,
		})
	}
	slices.SortFunc(edges, func(a, b domain.Edge) int {
		return cmp.Or(
			strings.Compare(a.From, b.From), strings.Compare(a.To, b.To), strings.Compare(a.Evidence, b.Evidence),
			strings.Compare(a.Path, b.Path), strings.Compare(a.Detail, b.Detail),
		)
	})
	return slices.Compact(edges)
}

func reverseGraph(features map[string]domain.Feature, edges []domain.Edge, confirmed bool) map[string][]string {
	graph := map[string][]string{}
	for _, edge := range edges {
		if !features[edge.From].Removed() && edge.From != domain.Unowned &&
			edge.Evidence != domain.RuntimeRisk && edge.Evidence != domain.Demonstrated &&
			!(confirmed && edge.Evidence == domain.Structural) {
			graph[edge.To] = append(graph[edge.To], edge.From)
		}
	}
	return graph
}

// Tarjan's stack also identifies the full reverse dependency closure.
func dependencyClosure(graph map[string][]string, target string) (map[string]int, [][]string) {
	var cycles [][]string
	number, low := map[string]int{}, map[string]int{}
	stack := []string{}
	active := map[string]bool{}
	var visit func(string)
	visit = func(feature string) {
		number[feature] = len(number) + 1
		low[feature] = number[feature]
		stack = append(stack, feature)
		active[feature] = true
		for _, w := range graph[feature] {
			if number[w] == 0 {
				visit(w)
				low[feature] = min(low[feature], low[w])
			} else if active[w] {
				low[feature] = min(low[feature], number[w])
			}
		}
		if low[feature] == number[feature] {
			var group []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				active[w] = false
				group = append(group, w)
				if w == feature {
					break
				}
			}
			if len(group) > 1 {
				slices.Sort(group)
				cycles = append(cycles, group)
			}
		}
	}
	visit(target)
	return number, cycles
}

func Impact(s domain.State, target string, k int) domain.Plan {
	return impact(s, target, k, false)
}

func impact(state domain.State, target string, k int, confirmed bool) domain.Plan {
	edges := dependencies(state, k)
	number, cycles := dependencyClosure(reverseGraph(state.Features, edges, confirmed), target)
	plan := domain.Plan{Kind: "impact", Target: target, Tier: domain.Unverified, Cycles: cycles}
	for _, e := range edges {
		if number[e.To] != 0 && !state.Features[e.From].Removed() {
			plan.Edges = append(plan.Edges, e)
		}
	}
	last := map[string]int{}
	for i, seg := range state.Segments {
		last[seg.Feature] = i + 1
	}
	for name := range number {
		plan.Cascade = append(plan.Cascade, name)
	}
	slices.SortFunc(plan.Cascade, func(a, b string) int {
		return cmp.Or(cmp.Compare(last[b], last[a]), strings.Compare(a, b))
	})
	if len(plan.Edges) == 0 {
		plan.Notices = append(plan.Notices, "no dependency evidence found")
	}
	return plan
}
