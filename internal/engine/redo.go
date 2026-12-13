package engine

import (
	"slices"
	"undoanything/internal/domain"
)

func redoState(o Objects, undo domain.Operation, current string) (domain.State, error) {
	changes, err := o.Diff(undo.Before, undo.After)
	if err != nil {
		return domain.State{}, err
	}
	name := undo.Feature
	state := domain.State{Features: map[string]domain.Feature{name: {Name: name, State: domain.Closed}}, Segments: []domain.Segment{{Feature: name, Pre: undo.Before, Post: undo.After, Changes: changes}}}
	if current != undo.After {
		drift, err := o.Diff(undo.After, current)
		if err != nil {
			return domain.State{}, err
		}
		state.Segments = append(state.Segments, domain.Segment{Feature: domain.Unowned, Pre: undo.After, Post: current, Changes: drift})
	}
	return state, nil
}

func RedoStale(o Objects, undo domain.Operation, current string, k int) (bool, error) {
	if undo.After == current {
		return false, nil
	}
	state, err := redoState(o, undo, current)
	if err != nil {
		return false, err
	}
	return len(dependencies(state, k)) > 0, nil
}

func Redo(o Objects, live domain.State, undo domain.Operation, current string, opt Options) (domain.Plan, error) {
	var restoring []string
	for _, f := range undo.Previous {
		restoring = append(restoring, f.Name)
	}
	blocked := domain.Plan{Kind: "redo", Target: undo.Feature, Before: current, Cascade: restoring}
	for _, e := range live.Edges {
		if e.Evidence == domain.Declared && slices.Contains(restoring, e.From) && live.Features[e.To].Removed() && !slices.Contains(restoring, e.To) {
			blocked.Edges = append(blocked.Edges, e)
			blocked.Block(domain.DependencyBlock, e.Path, e.From+" requires undone feature "+e.To)
		}
	}
	if blocked.Tier == domain.Blocked {
		return blocked, nil
	}
	state, err := redoState(o, undo, current)
	if err != nil {
		return domain.Plan{}, err
	}
	p, err := Undo(o, state, current, undo.Feature, opt)
	if len(p.Edges) > 0 {
		p.Notices = append(p.Notices, domain.Stale+": post-undo edits intersect the transaction")
	}
	p.Kind = "redo"
	p.Cascade = restoring
	return p, err
}
