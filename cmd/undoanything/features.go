package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
)

func validName(name string) bool {
	return len(name) > 0 && len(name) <= 200 && utf8.ValidString(name) && name != domain.Unowned &&
		!strings.HasPrefix(name, "-") && strings.TrimSpace(name) == name && strings.IndexFunc(name, unicode.IsControl) < 0
}
func (a *app) operation(kind, name, pre, post string) domain.Operation {
	op := domain.Operation{Kind: kind, Feature: name, Before: pre, After: post, Tier: a.out.Tier}
	op.ID = domain.Digest([]any{a.r.Scope(), a.state.Revision, op})[:24]
	return op
}
func (a *app) pin(tree string) error {
	return a.writer.Pin("snap", tree, tree)
}
func (a *app) record(kind, name, post string) error {
	if err := a.pin(post); err != nil {
		return err
	}
	op := a.operation(kind, name, a.state.Last, post)
	a.state.Last = post
	a.state.Head = a.head
	a.state.HeadLog = a.headLog
	return a.db.Record(&a.state, op)
}
func (a *app) appendSegment(name string) error {
	state := &a.state
	changes, err := a.r.Diff(state.Last, a.tree)
	if err != nil {
		return err
	}
	excluded, err := a.r.Exclusions(a.out.Skipped)
	if err != nil {
		return err
	}
	for i, c := range changes {
		changes[i].Excluded = c.Old.OID == "" && gitx.Excluded(state.Excluded, c.Path) ||
			c.New.OID == "" && gitx.Excluded(excluded, c.Path)
	}
	state.Excluded = excluded
	if len(changes) == 0 && name == domain.Unowned {
		return nil
	}
	seg := domain.Segment{
		Feature: name, Seq: len(state.Segments) + 1, Pre: state.Last, Post: a.tree,
		HeadStart: state.Head, HeadEnd: a.head, Tainted: state.Head != a.head || state.HeadLog != a.headLog,
		Changes: changes,
	}
	state.Segments = append(state.Segments, seg)
	if name != domain.Unowned {
		a.closeFeature(name)
	}
	return nil
}
func (a *app) closeFeature(name string) {
	feature := a.state.Features[name]
	feature.State = domain.Closed
	for _, prior := range a.state.Of(name) {
		if prior.Tainted {
			feature.State = domain.Tainted
			break
		}
	}
	a.state.Features[name] = feature
}
func (a *app) validateBoundary(cmd, name string) error {
	active := a.state.Active
	if cmd == cmdBegin && active != "" {
		return fmt.Errorf("%q already open; use switch", active)
	}
	if cmd != cmdBegin && active == "" {
		return errors.New("no open feature")
	}
	if cmd != cmdEnd && (!validName(name) || a.state.Features[name].Removed() || name == active) {
		return fmt.Errorf("invalid, active or undone feature %q", name)
	}
	return nil
}
func (a *app) boundary(cmd, name string) error {
	if err := a.validateBoundary(cmd, name); err != nil {
		return err
	}
	state := &a.state
	previous := state.Active
	if previous == "" {
		previous = domain.Unowned
	}
	if err := a.appendSegment(previous); err != nil {
		return err
	}
	state.Active = name
	if name != "" {
		feature := state.Features[name]
		feature.Name = name
		feature.State = domain.Open
		if a.o.label != "" {
			feature.Label = a.o.label
		}
		state.Features[name] = feature
	} else {
		name = previous
	}
	a.out.Active = state.Active
	return a.record(cmd, name, a.tree)
}
func (a *app) depend(name string) error {
	on := a.o.on
	if name == on || a.state.Features[name].Name == "" || a.state.Features[on].Name == "" {
		return errors.New("depend requires two different recorded features")
	}
	e := domain.Edge{From: name, To: on, Evidence: domain.Declared}
	if slices.Contains(a.state.Edges, e) {
		return nil
	}
	a.state.Edges = append(a.state.Edges, e)
	return a.db.Record(&a.state, a.operation(cmdDepend, name, a.state.Last, a.state.Last))
}
func (a *app) inspect(cmd, name string) error {
	result := a.out
	switch cmd {
	case cmdHistory:
		var err error
		result.History, err = a.db.History()
		return err
	case cmdList:
		for _, f := range a.state.Features {
			result.Features = append(result.Features, f)
		}
		slices.SortFunc(result.Features, func(a, b domain.Feature) int { return strings.Compare(a.Name, b.Name) })
	case cmdShow, cmdDiff:
		if name != domain.Unowned {
			f, ok := a.state.Features[name]
			if !ok {
				return fmt.Errorf("unknown feature %q", name)
			}
			result.Feature = &f
		}
		result.Segments = a.state.Of(name)
		for _, e := range a.state.Edges {
			if e.From == name || e.To == name {
				result.Edges = append(result.Edges, e)
			}
		}
		if cmd == cmdDiff {
			return a.inspectDiff()
		}
	}
	return nil
}
func (a *app) inspectDiff() error {
	var buf strings.Builder
	for _, seg := range a.out.Segments {
		out, err := a.r.Run(nil, "diff", "--no-ext-diff", "--no-textconv", "--no-color", seg.Pre, seg.Post, "--")
		if err != nil {
			return err
		}
		buf.Write(out)
	}
	a.out.Diff = buf.String()
	return nil
}
