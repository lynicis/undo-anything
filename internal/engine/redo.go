package engine

import (
	"slices"

	"github.com/lynicis/undoanything/internal/domain"
)

func redoState(objects Objects, undo domain.Operation, current string) (domain.State, error) {
	changes, err := objects.Diff(undo.Before, undo.After)
	if err != nil {
		return domain.State{}, err
	}
	name := undo.Feature
	state := domain.State{
		Features: map[string]domain.Feature{name: {Name: name, State: domain.Closed}},
		Segments: []domain.Segment{{Feature: name, Pre: undo.Before, Post: undo.After, Changes: changes}},
	}
	if current != undo.After {
		drift, err := objects.Diff(undo.After, current)
		if err != nil {
			return domain.State{}, err
		}
		state.Segments = append(state.Segments, domain.Segment{
			Feature: domain.Unowned, Pre: undo.After, Post: current, Changes: drift,
		})
	}
	return state, nil
}

func RedoStale(o Objects, undo domain.Operation, current string, contextLines int) (bool, error) {
	if undo.After == current {
		return false, nil
	}
	state, err := redoState(o, undo, current)
	if err != nil {
		return false, err
	}
	return len(dependencies(state, contextLines)) > 0, nil
}

func Redo(objects Objects, live domain.State, undo domain.Operation, current string, opt Options) (domain.Plan, error) {
	var restoring []string
	for _, f := range undo.Previous {
		restoring = append(restoring, f.Name)
	}
	blocked := domain.Plan{Kind: "redo", Target: undo.Feature, Before: current, Cascade: restoring}
	for _, e := range live.Edges {
		if e.Evidence == domain.Declared && slices.Contains(restoring, e.From) &&
			live.Features[e.To].Removed() && !slices.Contains(restoring, e.To) {
			blocked.Edges = append(blocked.Edges, e)
			blocked.Block(domain.DependencyBlock, e.Path, e.From+" requires undone feature "+e.To)
		}
	}
	if blocked.Tier == domain.Blocked {
		return blocked, nil
	}
	state, err := redoState(objects, undo, current)
	if err != nil {
		return domain.Plan{}, err
	}
	plan, err := Undo(objects, state, current, undo.Feature, opt)
	if len(plan.Edges) > 0 {
		plan.Notices = append(plan.Notices, domain.Stale+": post-undo edits intersect the transaction")
	}
	plan.Kind = "redo"
	plan.Cascade = restoring
	return plan, err
}
