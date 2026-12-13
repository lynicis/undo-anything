package main

import (
	"context"
	"slices"
	"time"

	"undoanything/internal/domain"
	"undoanything/internal/engine"
	"undoanything/internal/lang"
)

func (a *app) evidence() (domain.State, []string, error) {
	s := a.state
	s.Edges = slices.Clone(s.Edges)
	var warnings []string
	paths := map[string]bool{}
	// Bridge gaps between surviving segments with the actual tree transitions.
	// They move line coordinates but never acquire ownership or get undone.
	s.Segments = nil
	var previous string
	bridge := func(next string) error {
		if previous == "" || previous == next {
			return nil
		}
		changes, err := a.r.Diff(previous, next)
		if err != nil {
			return err
		}
		s.Segments = append(s.Segments, domain.Segment{Pre: previous, Post: next, Changes: changes})
		return nil
	}
	for _, seg := range a.state.Segments {
		if s.Features[seg.Feature].Removed() {
			continue
		}
		if err := bridge(seg.Pre); err != nil {
			return s, nil, err
		}
		s.Segments = append(s.Segments, seg)
		previous = seg.Post
		for _, c := range seg.Changes {
			paths[c.Path] = c.New.OID != ""
			if c.Risk != "" {
				s.Edges = append(s.Edges, domain.Edge{From: "runtime", To: seg.Feature, Evidence: domain.RuntimeRisk, Path: c.Path, Detail: c.Risk})
			}
		}
	}
	if err := bridge(a.tree); err != nil {
		return s, nil, err
	}
	if len(a.cfg.Analyzers) == 0 {
		return s, nil, nil
	}
	if !a.trusted {
		return s, []string{"Language analysis skipped: configuration not trusted."}, nil
	}
	var names []string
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
			s.References = append(s.References, refs...)
		}
		return nil
	})
	return s, warnings, err
}

func (a *app) refreshStale() error {
	checked := map[string]bool{}
	for name, f := range a.state.Features {
		if !f.Removed() {
			continue
		}
		stale, ok := checked[f.UndoID]
		if !ok {
			op, err := a.db.Operation(f.UndoID)
			if err != nil {
				return err
			}
			stale, err = engine.RedoStale(a.r, op, a.tree, a.cfg.Context)
			if err != nil {
				return err
			}
			checked[f.UndoID] = stale
		}
		f.State = domain.Undone
		if stale {
			f.State = domain.Stale
		}
		a.state.Features[name] = f
	}
	return nil
}
