package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"undoanything/internal/domain"
	"undoanything/internal/engine"
)

type featureSlice struct {
	Feature string      `json:"feature"`
	Path    string      `json:"path"`
	Hunk    domain.Hunk `json:"hunk"`
	Old     string      `json:"removed,omitempty"`
	New     string      `json:"added,omitempty"`
	Current []string    `json:"conflicting_lines,omitempty"`
}

func (a *app) bundle(cascade bool, undo domain.Operation) error {
	v := a.out
	bundle := struct {
		Tier      string            `json:"tier"`
		Conflicts []domain.Conflict `json:"conflicts,omitempty"`
		Slices    []featureSlice    `json:"slices,omitempty"`
		Symbols   []domain.Edge     `json:"symbols,omitempty"`
		Checks    []domain.Check    `json:"diagnostics,omitempty"`
	}{Tier: v.Tier, Conflicts: v.Conflicts}
	for _, e := range v.Edges {
		if e.Evidence == domain.Structural && slices.ContainsFunc(v.Conflicts, func(c domain.Conflict) bool { return c.Path == e.Path }) {
			bundle.Symbols = append(bundle.Symbols, e)
		}
	}
	for _, c := range v.Checks {
		if c.Outcome != "PASS" {
			bundle.Checks = append(bundle.Checks, c)
		}
	}
	part := func(entry domain.Entry, h domain.Range) (string, error) {
		if h.Count == 0 {
			return "", nil
		}
		b, err := a.r.Blob(entry.OID)
		if err != nil {
			return "", err
		}
		lines := bytes.SplitAfter(b, []byte("\n"))
		if h.Start < 0 || h.End() > len(lines) {
			return "", errors.New("invalid bundle hunk")
		}
		return string(bytes.Join(lines[h.Start:h.End()], nil)), nil
	}
	segments := a.state.Segments
	if v.Kind == "redo" {
		changes, err := a.r.Diff(undo.Before, undo.After)
		if err != nil {
			return err
		}
		segments = []domain.Segment{{Feature: v.Target, Post: undo.After, Changes: changes}}
	}
	for _, seg := range segments {
		if seg.Feature != v.Target && !(cascade && slices.Contains(v.Cascade, seg.Feature)) {
			continue
		}
		drift := map[string]domain.Change{}
		if v.Tier == domain.Blocked {
			changes, err := a.r.Diff(seg.Post, a.tree)
			if err != nil {
				return err
			}
			for _, d := range changes {
				drift[d.Path] = d
			}
		}
		for _, c := range seg.Changes {
			if c.Binary || v.Tier == domain.Blocked && !slices.ContainsFunc(v.Conflicts, func(k domain.Conflict) bool { return k.Path == c.Path }) {
				continue
			}
			for _, h := range c.Hunks {
				var current []string
				if v.Tier == domain.Blocked {
					d := drift[c.Path]
					if d.Binary || c.Excluded {
						continue
					}
					for _, edit := range d.Hunks {
						if !engine.Intersects(h.New, edit.Old, a.cfg.Context) {
							continue
						}
						text, err := part(d.New, edit.New)
						if err != nil {
							return err
						}
						current = append(current, text)
					}
					if len(current) == 0 {
						continue
					}
				}
				old, err := part(c.Old, h.Old)
				if err != nil {
					return err
				}
				next, err := part(c.New, h.New)
				if err != nil {
					return err
				}
				bundle.Slices = append(bundle.Slices, featureSlice{seg.Feature, c.Path, h, old, next, current})
			}
		}
	}
	f, err := os.CreateTemp(a.r.Data, "bundle-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = errors.Join(json.NewEncoder(f).Encode(bundle), f.Close()); err != nil {
		return err
	}
	path := filepath.Join(a.r.Data, "bundle-"+v.ID+".json")
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	v.Bundle = path
	return a.db.Put("bundle", v.ID, v.ID)
}
