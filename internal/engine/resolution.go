package engine

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/lynicis/undoanything/internal/domain"
)

// Only the synthetic unowned overlap can be resolved, never a prerequisite or a path guard.
func Resolvable(plan domain.Plan, opt Options) bool {
	if plan.Tier != domain.Blocked || len(plan.Conflicts) == 0 {
		return false
	}
	for _, edge := range plan.Edges {
		if blocksUndo(edge, opt) && (edge.From != domain.Unowned || edge.Evidence != domain.Overlap) {
			return false
		}
	}
	for _, conflict := range plan.Conflicts {
		if !resolvableConflict(conflict) {
			return false
		}
	}
	return true
}

func resolvableConflict(conflict domain.Conflict) bool {
	code := conflict.Code
	return conflict.Path != "" &&
		(code == domain.DependencyBlock || code == domain.TextOverlap || wholeFileConflict(code))
}

// A draft includes clean inverse edits. Assisted drafts leave conflicts untouched for review.
type Resolution struct {
	Tree    string
	Regions map[string][]domain.Range
}

func resolutionSegment(
	objects Objects, state domain.State, undo domain.Operation, plan domain.Plan, opt Options,
) (domain.Segment, error) {
	seg := domain.Segment{Feature: plan.Target, Pre: undo.Before, Post: undo.After}
	if plan.Kind == "undo" {
		plan.Tier = domain.Unverified
		selected := undoSegments(&plan, state.Segments, opt)
		if len(selected) == 0 || plan.Tier == domain.Blocked {
			return seg, errors.New("no recorded edits to resolve")
		}
		if len(selected) == 1 {
			return selected[0], nil
		}
		// Collapse the selected edits before accounting for later work, not whole files.
		seg.Post = selected[len(selected)-1].Post
		inv, err := Inverse(objects, seg.Post, selected)
		if err != nil {
			return seg, err
		}
		if inv.Tier == domain.Blocked {
			return seg, errors.New("cannot isolate interleaved conflicts; resolve manually")
		}
		seg.Pre = inv.After
	}
	var err error
	seg.Changes, err = objects.Diff(seg.Pre, seg.Post)
	return seg, err
}

func Resolve(
	objects Objects, state domain.State, undo domain.Operation, plan domain.Plan, opt Options, assisted bool,
) (Resolution, error) {
	var draft Resolution
	if !Resolvable(plan, opt) {
		return draft, errors.New("conflict cannot be overridden")
	}
	seg, err := resolutionSegment(objects, state, undo, plan, opt)
	if err != nil {
		return draft, err
	}
	if assisted {
		draft.Regions = map[string][]domain.Range{}
	}
	want, err := draft.entries(objects, seg, plan.Before)
	if err != nil {
		return draft, err
	}
	if assisted && len(draft.Regions) == 0 {
		return draft, errors.New("no unambiguous text regions for AI resolution")
	}
	draft.Tree, err = objects.Tree(plan.Before, want)
	if err != nil {
		return draft, err
	}
	actual, err := objects.Diff(plan.Before, draft.Tree)
	if err != nil {
		return draft, err
	}
	var check domain.Plan
	if err := verifyInverse(objects, &check, seg, actual, want, nil); err != nil {
		return draft, err
	}
	if check.Tier == domain.Blocked {
		return draft, errors.New("resolution changed paths outside the rollback footprint")
	}
	return draft, nil
}

func (r Resolution) entries(objects Objects, seg domain.Segment, current string) (map[string]domain.Entry, error) {
	diff, err := objects.Diff(seg.Post, current)
	if err != nil {
		return nil, err
	}
	drift := map[string]domain.Change{}
	for _, change := range diff {
		drift[change.Path] = change
	}
	want := map[string]domain.Entry{}
	for _, change := range seg.Changes {
		later, changed := drift[change.Path]
		if !changed {
			want[change.Path] = change.Old
		} else if later.New != change.Old {
			entry, err := r.resolveEntry(objects, change, later)
			if err != nil {
				return nil, fmt.Errorf("%q: %w", change.Path, err)
			}
			if entry != later.New {
				want[change.Path] = entry
			}
		}
	}
	return want, nil
}

func wholeFileConflict(code domain.Code) bool {
	switch code {
	case domain.ModifiedCreated, domain.RecreatedDeleted, domain.BinaryDivergence, domain.PathCollision:
		return true
	}
	return false
}

func (r Resolution) resolveEntry(objects Objects, change, drift domain.Change) (domain.Entry, error) {
	entry := change.Old
	code := change.Divergence(drift.New)
	if code != "" || drift.Binary {
		if r.Regions == nil && wholeFileConflict(code) && drift.Rename == "" && change.Rename == "" {
			return entry, nil
		}
		return entry, errors.New("cannot isolate a text edit; resolve manually")
	}
	pre, err := objects.Blob(change.Old.OID)
	if err != nil {
		return entry, err
	}
	current, err := objects.Blob(drift.New.OID)
	if err != nil {
		return entry, err
	}
	data, regions, err := resolveText(pre, current, change.Hunks, drift.Hunks, r.Regions != nil)
	if err != nil {
		return entry, err
	}
	if len(regions) > 0 {
		r.Regions[change.Path] = regions
	}
	entry.OID, err = objects.Store(data)
	return entry, err
}

func containsEdit(span, edit domain.Range) bool {
	return edit.Start >= span.Start && edit.End() <= span.End() && (edit.Count > 0 || span.Count == 0)
}

// Map a recorded span into the live file. Adjacent replacements can share a Git hunk.
func liveSpan(span domain.Range, drift []domain.Hunk) (domain.Range, bool, error) {
	live := span
	overlap := false
	for _, hunk := range drift {
		delta := hunk.New.Count - hunk.Old.Count
		switch {
		case span.Count == 0 && span == hunk.Old:
			return hunk.New, true, nil
		case hunk.Old.End() <= span.Start:
			live.Start += delta
		case hunk.Old.Start >= span.End():
			return live, overlap, nil
		case containsEdit(span, hunk.Old):
			live.Count += delta
			overlap = true
		case delta == 0 && span.Count > 0:
			overlap = true
		default:
			return live, false, errors.New("ambiguous conflict boundary; resolve manually")
		}
	}
	return live, overlap, nil
}

func resolveText(pre, current []byte, edits, drift []domain.Hunk, assisted bool) ([]byte, []domain.Range, error) {
	if len(edits) == 0 || len(drift) == 0 {
		return nil, nil, errors.New("missing text footprint")
	}
	old, now := lines(pre), lines(current)
	var result bytes.Buffer
	var regions []domain.Range
	cursor, offset := 0, 0
	for _, edit := range edits {
		live, conflict, err := liveSpan(edit.New, drift)
		if err != nil {
			return nil, nil, err
		}
		if !validRange(edit.Old, len(old)) || !validRange(live, len(now)) || live.Start < cursor {
			return nil, nil, errors.New("invalid conflict range")
		}
		result.Write(bytes.Join(now[cursor:live.Start], nil))
		if assisted && conflict {
			regions = append(regions, domain.Range{Start: live.Start + offset, Count: live.Count})
			result.Write(bytes.Join(now[live.Start:live.End()], nil))
		} else {
			result.Write(bytes.Join(old[edit.Old.Start:edit.Old.End()], nil))
			offset += edit.Old.Count - live.Count
		}
		cursor = live.End()
	}
	result.Write(bytes.Join(now[cursor:], nil))
	return result.Bytes(), regions, nil
}

// Check the actual zero-context diff, not the assistant's description of its patch.
func (r Resolution) Validate(changes []domain.Change) error {
	if len(changes) != len(r.Regions) || len(changes) == 0 {
		return errors.New("proposal must resolve every conflicting file and no others")
	}
	for _, change := range changes {
		regions := r.Regions[change.Path]
		if len(regions) == 0 || atomic(change) {
			return fmt.Errorf("unauthorized proposal for %q", change.Path)
		}
		touched := make([]bool, len(regions))
		for _, h := range change.Hunks {
			allowed := false
			for i, span := range regions {
				if containsEdit(span, h.Old) {
					touched[i], allowed = true, true
					break
				}
			}
			if !allowed {
				return fmt.Errorf("proposal outside authorized conflict regions in %q", change.Path)
			}
		}
		if slices.Contains(touched, false) {
			return fmt.Errorf("unresolved conflict in %q", change.Path)
		}
	}
	return nil
}
