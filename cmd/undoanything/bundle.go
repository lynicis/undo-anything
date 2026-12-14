package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"

	json "github.com/bytedance/sonic"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/engine"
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
	output := a.out
	bundle := struct {
		Tier      string            `json:"tier"`
		Conflicts []domain.Conflict `json:"conflicts,omitempty"`
		Slices    []featureSlice    `json:"slices,omitempty"`
		Symbols   []domain.Edge     `json:"symbols,omitempty"`
		Checks    []domain.Check    `json:"diagnostics,omitempty"`
	}{Tier: output.Tier, Conflicts: output.Conflicts}
	for _, edge := range output.Edges {
		if edge.Evidence == domain.Structural && a.bundleConflict(edge.Path) {
			bundle.Symbols = append(bundle.Symbols, edge)
		}
	}
	for _, check := range output.Checks {
		if check.Outcome != "PASS" {
			bundle.Checks = append(bundle.Checks, check)
		}
	}
	var err error
	bundle.Slices, err = a.bundleSlices(cascade, undo)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(a.r.Data, "bundle-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = errors.Join(json.ConfigFastest.NewEncoder(file).Encode(bundle), file.Close()); err != nil {
		return err
	}
	path := filepath.Join(a.r.Data, "bundle-"+output.ID+".json")
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}
	output.Bundle = path
	return a.db.Put("bundle", output.ID, output.ID)
}

func (a *app) bundleConflict(path string) bool {
	return slices.ContainsFunc(a.out.Conflicts, func(conflict domain.Conflict) bool { return conflict.Path == path })
}

func (a *app) bundleSlices(cascade bool, undo domain.Operation) ([]featureSlice, error) {
	output := a.out
	segments := a.state.Segments
	if output.Kind == cmdRedo {
		changes, err := a.r.Diff(undo.Before, undo.After)
		if err != nil {
			return nil, err
		}
		segments = []domain.Segment{{Feature: output.Target, Post: undo.After, Changes: changes}}
	}
	var result []featureSlice
	for _, seg := range segments {
		if seg.Feature != output.Target && !(cascade && slices.Contains(output.Cascade, seg.Feature)) {
			continue
		}
		var err error
		result, err = a.appendBundleSegment(result, seg)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (a *app) appendBundleSegment(result []featureSlice, seg domain.Segment) ([]featureSlice, error) {
	blocked := a.out.Tier == domain.Blocked
	drift := map[string]domain.Change{}
	if blocked {
		changes, err := a.r.Diff(seg.Post, a.tree)
		if err != nil {
			return nil, err
		}
		for _, change := range changes {
			drift[change.Path] = change
		}
	}
	for _, change := range seg.Changes {
		if change.Binary || blocked && !a.bundleConflict(change.Path) {
			continue
		}
		var err error
		result, err = a.appendBundleChange(result, seg.Feature, change, drift[change.Path])
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (a *app) appendBundleChange(
	result []featureSlice, feature string, change, drift domain.Change,
) ([]featureSlice, error) {
	for _, hunk := range change.Hunks {
		var current []string
		if a.out.Tier == domain.Blocked {
			if drift.Binary || change.Excluded {
				continue
			}
			var err error
			current, err = a.bundleCurrent(drift, hunk)
			if err != nil {
				return nil, err
			}
			if len(current) == 0 {
				continue
			}
		}
		old, err := a.bundlePart(change.Old, hunk.Old)
		if err != nil {
			return nil, err
		}
		next, err := a.bundlePart(change.New, hunk.New)
		if err != nil {
			return nil, err
		}
		result = append(result, featureSlice{feature, change.Path, hunk, old, next, current})
	}
	return result, nil
}

func (a *app) bundleCurrent(drift domain.Change, hunk domain.Hunk) ([]string, error) {
	var current []string
	for _, edit := range drift.Hunks {
		if !engine.Intersects(hunk.New, edit.Old, a.cfg.Context) {
			continue
		}
		text, err := a.bundlePart(drift.New, edit.New)
		if err != nil {
			return nil, err
		}
		current = append(current, text)
	}
	return current, nil
}

func (a *app) bundlePart(entry domain.Entry, span domain.Range) (string, error) {
	if span.Count == 0 {
		return "", nil
	}
	data, err := a.r.Blob(entry.OID)
	if err != nil {
		return "", err
	}
	lines := bytes.SplitAfter(data, []byte("\n"))
	if span.Start < 0 || span.End() > len(lines) {
		return "", errors.New("invalid bundle hunk")
	}
	return string(bytes.Join(lines[span.Start:span.End()], nil)), nil
}
