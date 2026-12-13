package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"undoanything/internal/domain"
	"undoanything/internal/gitx"
)

func validName(name string) bool {
	return len(name) > 0 && len(name) <= 200 && utf8.ValidString(name) && name != domain.Unowned && !strings.HasPrefix(name, "-") && strings.TrimSpace(name) == name && strings.IndexFunc(name, unicode.IsControl) < 0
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
	s := &a.state
	changes, err := a.r.Diff(s.Last, a.tree)
	if err != nil {
		return err
	}
	excluded, err := a.r.Exclusions(a.out.Skipped)
	if err != nil {
		return err
	}
	for i, c := range changes {
		changes[i].Excluded = c.Old.OID == "" && gitx.Excluded(s.Excluded, c.Path) || c.New.OID == "" && gitx.Excluded(excluded, c.Path)
	}
	s.Excluded = excluded
	if len(changes) == 0 && name == domain.Unowned {
		return nil
	}
	seg := domain.Segment{Feature: name, Seq: len(s.Segments) + 1, Pre: s.Last, Post: a.tree, HeadStart: s.Head, HeadEnd: a.head, Tainted: s.Head != a.head || s.HeadLog != a.headLog, Changes: changes}
	s.Segments = append(s.Segments, seg)
	if name != domain.Unowned {
		f := s.Features[name]
		f.State = domain.Closed
		for _, prior := range s.Of(name) {
			if prior.Tainted {
				f.State = domain.Tainted
				break
			}
		}
		s.Features[name] = f
	}
	return nil
}
func (a *app) boundary(cmd, name string) error {
	s := &a.state
	if cmd == "begin" && s.Active != "" {
		return fmt.Errorf("%q already open; use switch", s.Active)
	}
	if cmd != "begin" && s.Active == "" {
		return errors.New("no open feature")
	}
	if cmd != "end" && (!validName(name) || s.Features[name].Removed() || name == s.Active) {
		return fmt.Errorf("invalid, active or undone feature %q", name)
	}
	previous := s.Active
	if previous == "" {
		previous = domain.Unowned
	}
	if err := a.appendSegment(previous); err != nil {
		return err
	}
	s.Active = name
	if name != "" {
		f := s.Features[name]
		f.Name = name
		f.State = domain.Open
		if a.o.label != "" {
			f.Label = a.o.label
		}
		s.Features[name] = f
	} else {
		name = previous
	}
	a.out.Active = s.Active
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
	return a.db.Record(&a.state, a.operation("depend", name, a.state.Last, a.state.Last))
}
func (a *app) inspect(cmd, name string) error {
	v := a.out
	switch cmd {
	case "history":
		var err error
		v.History, err = a.db.History()
		return err
	case "list":
		for _, f := range a.state.Features {
			v.Features = append(v.Features, f)
		}
		slices.SortFunc(v.Features, func(a, b domain.Feature) int { return strings.Compare(a.Name, b.Name) })
	case "show", "diff":
		if name != domain.Unowned {
			f, ok := a.state.Features[name]
			if !ok {
				return fmt.Errorf("unknown feature %q", name)
			}
			v.Feature = &f
		}
		v.Segments = a.state.Of(name)
		for _, e := range a.state.Edges {
			if e.From == name || e.To == name {
				v.Edges = append(v.Edges, e)
			}
		}
		if cmd == "diff" {
			var buf strings.Builder
			for _, seg := range v.Segments {
				out, err := a.r.Run(nil, "diff", "--no-ext-diff", "--no-textconv", "--no-color", seg.Pre, seg.Post, "--")
				if err != nil {
					return err
				}
				buf.Write(out)
			}
			v.Diff = buf.String()
		}
	}
	return nil
}
