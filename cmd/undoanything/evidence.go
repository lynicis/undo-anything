package main

import (
	"context"
	"slices"
	"time"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/engine"
	"github.com/lynicis/undoanything/internal/lang"
)

func (a *app) evidence() (domain.State, []string, error) {
	state := a.state
	state.Edges = slices.Clone(state.Edges)
	paths := map[string]bool{}
	// Bridge gaps between surviving segments with the actual tree transitions.
	// They move line coordinates but never acquire ownership or get undone.
	state.Segments = nil
	var previous string
	bridge := func(next string) error {
		if previous == "" || previous == next {
			return nil
		}
		changes, err := a.r.Diff(previous, next)
		if err != nil {
			return err
		}
		state.Segments = append(state.Segments, domain.Segment{Pre: previous, Post: next, Changes: changes})
		return nil
	}
	for _, seg := range a.state.Segments {
		if state.Features[seg.Feature].Removed() {
			continue
		}
		if err := bridge(seg.Pre); err != nil {
			return state, nil, err
		}
		state.Segments = append(state.Segments, seg)
		previous = seg.Post
		for _, c := range seg.Changes {
			paths[c.Path] = c.New.OID != ""
			if c.Risk != "" {
				state.Edges = append(state.Edges, domain.Edge{
					From: "runtime", To: seg.Feature, Evidence: domain.RuntimeRisk, Path: c.Path, Detail: c.Risk,
				})
			}
		}
	}
	if err := bridge(a.tree); err != nil {
		return state, nil, err
	}
	warnings, err := a.collectReferences(&state, paths)
	return state, warnings, err
}

func (a *app) collectReferences(state *domain.State, paths map[string]bool) ([]string, error) {
	if len(a.cfg.Analyzers) == 0 {
		return nil, nil
	}
	if !a.trusted {
		return []string{"Language analysis skipped: configuration not trusted."}, nil
	}
	var names, warnings []string
	for p, present := range paths {
		if present {
			names = append(names, p)
		}
	}
	slices.Sort(names)
	err := a.r.Detached(a.tree, func(dir string) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(a.cfg.Timeout)*time.Second)
		defer cancel()
		for _, name := range a.cfg.Analyzers {
			refs, err := lang.Analyzer(name).References(ctx, dir, names)
			if err != nil {
				warnings = append(warnings, name+": incomplete static analysis; missing references are possible.")
			}
			state.References = append(state.References, refs...)
		}
		return nil
	})
	return warnings, err
}

func (a *app) refreshStale() error {
	checked := map[string]bool{}
	for name, feature := range a.state.Features {
		if !feature.Removed() {
			continue
		}
		stale, ok := checked[feature.UndoID]
		if !ok {
			op, err := a.db.Operation(feature.UndoID)
			if err != nil {
				return err
			}
			stale, err = engine.RedoStale(a.r, op, a.tree, a.cfg.Context)
			if err != nil {
				return err
			}
			checked[feature.UndoID] = stale
		}
		feature.State = domain.Undone
		if stale {
			feature.State = domain.Stale
		}
		a.state.Features[name] = feature
	}
	return nil
}
