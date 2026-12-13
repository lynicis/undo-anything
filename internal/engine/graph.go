// Package engine plans over immutable objects. It has no filesystem, Git,
// command execution or database dependency.
package engine

import (
	"cmp"
	"slices"
	"strings"

	"undoanything/internal/domain"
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
func advance(r *region, c domain.Change, k int) bool {
	if r.atomic || atomic(c) {
		r.atomic = true
		return true
	}
	start, end := r.lines.Start, r.lines.End()
	hit := false
	for _, h := range c.Hunks {
		hit = hit || Intersects(r.lines, h.Old, k)
		delta := h.New.Count - h.Old.Count
		switch {
		case h.Old == r.lines:
			start, end = h.New.Start, h.New.End()
		case h.Old.End() <= r.lines.Start:
			start += delta
			end += delta
		case h.Old.Start < r.lines.End():
			start = min(start, h.New.Start)
			end = max(h.New.End(), end+delta)
		}
	}
	r.lines = domain.Range{Start: start, Count: end - start}
	return hit
}

func dependencies(s domain.State, k int) []domain.Edge {
	edges := slices.Clone(s.Edges)
	regions := map[string][]region{}
	for _, seg := range s.Segments {
		if s.Features[seg.Feature].Removed() {
			continue
		}
		for _, c := range seg.Changes {
			prior := regions[c.Path]
			for i := range prior {
				r := &prior[i]
				if advance(r, c, k) && seg.Feature != "" && r.owner != seg.Feature && r.owner != domain.Unowned {
					edges = append(edges, domain.Edge{From: seg.Feature, To: r.owner, Evidence: domain.Overlap, Path: c.Path})
				}
			}
			if seg.Feature == "" {
				continue
			}
			if atomic(c) {
				prior = append(prior, region{owner: seg.Feature, atomic: true})
			} else {
				for _, h := range c.Hunks {
					prior = append(prior, region{owner: seg.Feature, lines: h.New})
				}
			}
			regions[c.Path] = prior
		}
	}
	owner := func(loc domain.Location) region {
		for _, r := range slices.Backward(regions[loc.Path]) {
			if r.atomic || r.lines.Start <= loc.Line && loc.Line < r.lines.End() {
				return r
			}
		}
		return region{}
	}
	for _, ref := range s.References {
		def, use := owner(ref.Definition), owner(ref.Use)
		if def.owner == "" || def.owner == domain.Unowned || use.owner == "" || use.owner == def.owner {
			continue
		}
		edges = append(edges, domain.Edge{From: use.owner, To: def.owner, Evidence: domain.Structural, Path: ref.Use.Path, Detail: ref.Definition.Path + ": " + ref.Symbol})
	}
	slices.SortFunc(edges, func(a, b domain.Edge) int {
		return cmp.Or(strings.Compare(a.From, b.From), strings.Compare(a.To, b.To), strings.Compare(a.Evidence, b.Evidence), strings.Compare(a.Path, b.Path), strings.Compare(a.Detail, b.Detail))
	})
	return slices.Compact(edges)
}

func Impact(s domain.State, target string, k int) domain.Plan {
	return impact(s, target, k, false)
}
func impact(s domain.State, target string, k int, confirmed bool) domain.Plan {
	p := domain.Plan{Kind: "impact", Target: target, Tier: domain.Unverified}
	edges := dependencies(s, k)
	graph := map[string][]string{}
	for _, e := range edges {
		if !s.Features[e.From].Removed() && e.From != domain.Unowned && e.Evidence != domain.RuntimeRisk && e.Evidence != domain.Demonstrated && !(confirmed && e.Evidence == domain.Structural) {
			graph[e.To] = append(graph[e.To], e.From)
		}
	}
	// Tarjan's stack also identifies the full reverse dependency closure.
	number, low := map[string]int{}, map[string]int{}
	stack := []string{}
	active := map[string]bool{}
	var visit func(string)
	visit = func(v string) {
		number[v] = len(number) + 1
		low[v] = number[v]
		stack = append(stack, v)
		active[v] = true
		for _, w := range graph[v] {
			if number[w] == 0 {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if active[w] {
				low[v] = min(low[v], number[w])
			}
		}
		if low[v] == number[v] {
			var group []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				active[w] = false
				group = append(group, w)
				if w == v {
					break
				}
			}
			if len(group) > 1 {
				slices.Sort(group)
				p.Cycles = append(p.Cycles, group)
			}
		}
	}
	visit(target)
	for _, e := range edges {
		if number[e.To] != 0 && !s.Features[e.From].Removed() {
			p.Edges = append(p.Edges, e)
		}
	}
	last := map[string]int{}
	for i, seg := range s.Segments {
		last[seg.Feature] = i + 1
	}
	for name := range number {
		p.Cascade = append(p.Cascade, name)
	}
	slices.SortFunc(p.Cascade, func(a, b string) int { return cmp.Or(cmp.Compare(last[b], last[a]), strings.Compare(a, b)) })
	if len(p.Edges) == 0 {
		p.Notices = append(p.Notices, "no dependency evidence found")
	}
	return p
}
