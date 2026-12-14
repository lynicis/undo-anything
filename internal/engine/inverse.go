package engine

import (
	"bytes"
	"fmt"
	"path"
	"slices"

	"github.com/lynicis/undoanything/internal/domain"
)

// Objects supplies deterministic answers about immutable, content-addressed trees.
type Objects interface {
	Diff(pre, post string) ([]domain.Change, error)
	Merge(base, ours, theirs string) (string, error)
	Blob(oid string) ([]byte, error)
	Store(data []byte) (string, error)
	Tree(base string, entries map[string]domain.Entry) (string, error)
}

func lines(b []byte) [][]byte {
	v := bytes.SplitAfter(b, []byte("\n"))
	if len(v[len(v)-1]) == 0 {
		v = v[:len(v)-1]
	}
	return v
}

func validRange(lines domain.Range, size int) bool {
	return lines.Start >= 0 && lines.Count >= 0 && lines.End() <= size
}

func shiftedStart(after domain.Range, drift []domain.Hunk) (int, bool) {
	start := after.Start
	for _, d := range drift {
		if Intersects(after, d.Old, 0) {
			return 0, false
		}
		if d.Old.End() <= after.Start {
			start += d.New.Count - d.Old.Count
		}
	}
	return start, true
}

// Reconstruct only the authorized inverse edits, independently of merge-tree.
// A clean Git merge is accepted only if it agrees byte for byte.
func project(pre, post, current []byte, edits, drift []domain.Hunk) ([]byte, domain.Code) {
	old, base, now := lines(pre), lines(post), lines(current)
	var result bytes.Buffer
	cursor := 0
	for _, edit := range edits {
		after := edit.New
		if !validRange(edit.Old, len(old)) || !validRange(after, len(base)) {
			return nil, domain.Spillover
		}
		context := bytes.Join(base[max(0, after.Start-3):min(len(base), after.End()+3)], nil)
		if len(context) == 0 || bytes.Count(post, context) > 1 || bytes.Count(current, context) > 1 {
			return nil, domain.Ambiguous
		}
		start, ok := shiftedStart(after, drift)
		if !ok {
			return nil, domain.TextOverlap
		}
		end := start + after.Count
		if start < cursor || end > len(now) ||
			!bytes.Equal(bytes.Join(now[start:end], nil), bytes.Join(base[after.Start:after.End()], nil)) {
			return nil, domain.Ambiguous
		}
		result.Write(bytes.Join(now[cursor:start], nil))
		result.Write(bytes.Join(old[edit.Old.Start:edit.Old.End()], nil))
		cursor = end
	}
	result.Write(bytes.Join(now[cursor:], nil))
	return result.Bytes(), ""
}

func expected(objects Objects, change, drift domain.Change) ([]byte, domain.Code, error) {
	if code := change.Divergence(drift.New); code != "" {
		return nil, code, nil
	}
	if drift.Binary {
		return nil, domain.BinaryDivergence, nil
	}
	if len(drift.Hunks) == 0 || len(change.Hunks) == 0 {
		return nil, domain.TextOverlap, nil
	}
	pre, err := objects.Blob(change.Old.OID)
	if err != nil {
		return nil, "", err
	}
	post, err := objects.Blob(change.New.OID)
	if err != nil {
		return nil, "", err
	}
	current, err := objects.Blob(drift.New.OID)
	if err != nil {
		return nil, "", err
	}
	b, code := project(pre, post, current, change.Hunks, drift.Hunks)
	return b, code, nil
}

func inverseFootprint(
	objects Objects, plan *domain.Plan, seg domain.Segment, diff []domain.Change,
) (map[string]domain.Entry, map[string][]byte, error) {
	drift := map[string]domain.Change{}
	for _, change := range diff {
		drift[change.Path] = change
	}
	want := map[string]domain.Entry{}
	projected := map[string][]byte{}
	for _, change := range seg.Changes {
		if d, changed := drift[change.Path]; changed {
			if d.New == change.Old {
				plan.Notices = append(plan.Notices, "ALREADY_REVERSED: "+change.Path)
				continue
			}
			data, code, err := expected(objects, change, d)
			if err != nil {
				return nil, nil, err
			}
			if code != "" {
				plan.Block(code, change.Path, seg.Feature)
				continue
			}
			projected[change.Path] = data
		}
		want[change.Path] = change.Old
	}
	return want, projected, nil
}

func verifyInverse(
	objects Objects, plan *domain.Plan, seg domain.Segment,
	actual []domain.Change, want map[string]domain.Entry, projected map[string][]byte,
) error {
	for _, change := range actual {
		entry, ok := want[change.Path]
		matches := ok && entry == change.New
		if b, partial := projected[change.Path]; partial && change.New.Mode == entry.Mode {
			data, err := objects.Blob(change.New.OID)
			if err != nil {
				return err
			}
			matches = bytes.Equal(data, b)
		}
		if !matches {
			plan.Block(domain.Spillover, change.Path, seg.Feature)
		}
		delete(want, change.Path)
	}
	for _, change := range seg.Changes {
		if _, ok := want[change.Path]; ok {
			plan.Block(domain.Spillover, change.Path, "missing inverse edit")
		}
	}
	return nil
}

func step(objects Objects, plan *domain.Plan, current string, seg domain.Segment) (string, error) {
	diff, err := objects.Diff(seg.Post, current)
	if err != nil {
		return "", err
	}
	want, projected, err := inverseFootprint(objects, plan, seg, diff)
	if err != nil {
		return "", err
	}
	if plan.Tier == domain.Blocked || len(want) == 0 {
		return current, nil
	}
	candidate, err := objects.Merge(seg.Post, current, seg.Pre)
	if err != nil {
		return "", err
	}
	if candidate == "" {
		for _, change := range seg.Changes {
			if _, ok := want[change.Path]; ok {
				plan.Block(domain.TextOverlap, change.Path, seg.Feature)
			}
		}
		return current, nil
	}
	actual, err := objects.Diff(current, candidate)
	if err != nil {
		return "", err
	}
	if err := verifyInverse(objects, plan, seg, actual, want, projected); err != nil {
		return "", err
	}
	return candidate, nil
}

func Inverse(objects Objects, current string, segments []domain.Segment) (domain.Plan, error) {
	plan := domain.Plan{Tier: domain.Unverified, Before: current}
	candidate := current
	for _, s := range slices.Backward(segments) {
		var err error
		candidate, err = step(objects, &plan, candidate, s)
		if err != nil || plan.Tier == domain.Blocked {
			return plan, err
		}
	}
	changes, err := objects.Diff(current, candidate)
	if err != nil {
		return plan, err
	}
	for _, c := range changes {
		plan.Paths = append(plan.Paths, c.Path)
	}
	slices.Sort(plan.Paths)
	plan.After = candidate
	return plan, nil
}

type Options struct {
	Context                                    int
	Cascade, ConfirmTainted, ConfirmStructural bool
	Staged, Skipped                            []string
}

func blocksUndo(edge domain.Edge, opt Options) bool {
	if edge.Evidence == domain.RuntimeRisk || edge.Evidence == domain.Demonstrated ||
		edge.Evidence == domain.Structural && opt.ConfirmStructural && edge.From != domain.Unowned {
		return false
	}
	return !opt.Cascade || edge.From == domain.Unowned
}

func checkUndoDependencies(plan *domain.Plan, opt Options) {
	for _, edge := range plan.Edges {
		if blocksUndo(edge, opt) {
			plan.Block(domain.DependencyBlock, edge.Path, edge.From+" -> "+edge.To+" ("+edge.Evidence+")")
		}
	}
}

func checkUndoSegment(plan *domain.Plan, seg domain.Segment, opt Options) {
	if seg.Tainted && !opt.ConfirmTainted {
		plan.Block(domain.Unsupported, "", seg.Feature+": HEAD changed; requires --confirm-tainted")
	}
	for _, change := range seg.Changes {
		base := path.Base(change.Path)
		if change.Excluded || base == ".gitignore" || base == ".gitattributes" || change.Path == ".undoanythingignore" {
			plan.Block(domain.Unsupported, change.Path, "excluded image or snapshot policy change; restore manually")
		}
		if slices.Contains(opt.Staged, change.Path) {
			plan.Block(domain.IndexConflict, change.Path, seg.Feature)
		}
		if slices.Contains(opt.Skipped, change.Path) {
			plan.Block(domain.Unsupported, change.Path, "file exceeds size cap")
		}
		if domain.Artifact(change.Path) {
			plan.Notices = append(plan.Notices, "dependency or migration artifact; review manually: "+change.Path)
		}
	}
}

func undoSegments(plan *domain.Plan, available []domain.Segment, opt Options) []domain.Segment {
	var segments []domain.Segment
	for _, seg := range available {
		if seg.Feature != plan.Target && (!opt.Cascade || !slices.Contains(plan.Cascade, seg.Feature)) {
			continue
		}
		checkUndoSegment(plan, seg, opt)
		segments = append(segments, seg)
	}
	return segments
}

func Undo(objects Objects, state domain.State, current, target string, opt Options) (domain.Plan, error) {
	plan := impact(state, target, opt.Context, opt.ConfirmStructural)
	plan.Kind = "undo"
	plan.Before = current
	f, ok := state.Features[target]
	if !ok || target == domain.Unowned || state.Active != "" {
		return plan, fmt.Errorf("need a recorded feature and no open window")
	}
	if f.Removed() {
		plan.After = current
		plan.Notices = append(plan.Notices, "ALREADY_REVERSED: "+target)
		return plan, nil
	}
	checkUndoDependencies(&plan, opt)
	segments := undoSegments(&plan, state.Segments, opt)
	if plan.Tier == domain.Blocked {
		// Provide specific diagnostics alongside a dependency block, never an applicable tree.
		if len(segments) > 0 {
			detail, err := Inverse(objects, current, segments)
			if err != nil {
				return plan, err
			}
			plan.Conflicts = append(plan.Conflicts, detail.Conflicts...)
		}
		return plan, nil
	}
	inv, err := Inverse(objects, current, segments)
	inv.Target = target
	inv.Kind = plan.Kind
	inv.Edges = plan.Edges
	inv.Cascade = plan.Cascade
	inv.Cycles = plan.Cycles
	inv.Notices = append(plan.Notices, inv.Notices...)
	return inv, err
}
