package engine

import (
	"bytes"
	"fmt"
	"path"
	"slices"

	"undoanything/internal/domain"
)

// Objects supplies deterministic answers about immutable, content-addressed trees.
type Objects interface {
	Diff(pre, post string) ([]domain.Change, error)
	Merge(base, ours, theirs string) (string, error)
	Blob(oid string) ([]byte, error)
}

func lines(b []byte) [][]byte {
	v := bytes.SplitAfter(b, []byte("\n"))
	if len(v[len(v)-1]) == 0 {
		v = v[:len(v)-1]
	}
	return v
}

// Reconstruct only the authorized inverse edits, independently of merge-tree.
// A clean Git merge is accepted only if it agrees byte for byte.
func project(pre, post, current []byte, edits, drift []domain.Hunk) ([]byte, domain.Code) {
	old, base, now := lines(pre), lines(post), lines(current)
	var result bytes.Buffer
	cursor := 0
	for _, h := range edits {
		r := h.New
		if h.Old.Start < 0 || h.Old.Count < 0 || h.Old.End() > len(old) || r.Start < 0 || r.Count < 0 || r.End() > len(base) {
			return nil, domain.Spillover
		}
		context := bytes.Join(base[max(0, r.Start-3):min(len(base), r.End()+3)], nil)
		if len(context) == 0 || bytes.Count(post, context) > 1 || bytes.Count(current, context) > 1 {
			return nil, domain.Ambiguous
		}
		start := r.Start
		for _, d := range drift {
			if Intersects(r, d.Old, 0) {
				return nil, domain.TextOverlap
			}
			if d.Old.End() <= r.Start {
				start += d.New.Count - d.Old.Count
			}
		}
		end := start + r.Count
		if start < cursor || end > len(now) || !bytes.Equal(bytes.Join(now[start:end], nil), bytes.Join(base[r.Start:r.End()], nil)) {
			return nil, domain.Ambiguous
		}
		result.Write(bytes.Join(now[cursor:start], nil))
		result.Write(bytes.Join(old[h.Old.Start:h.Old.End()], nil))
		cursor = end
	}
	result.Write(bytes.Join(now[cursor:], nil))
	return result.Bytes(), ""
}

func expected(o Objects, c, d domain.Change) ([]byte, domain.Code, error) {
	if code := c.Divergence(d.New); code != "" {
		return nil, code, nil
	}
	if d.Binary {
		return nil, domain.BinaryDivergence, nil
	}
	if len(d.Hunks) == 0 || len(c.Hunks) == 0 {
		return nil, domain.TextOverlap, nil
	}
	pre, err := o.Blob(c.Old.OID)
	if err != nil {
		return nil, "", err
	}
	post, err := o.Blob(c.New.OID)
	if err != nil {
		return nil, "", err
	}
	current, err := o.Blob(d.New.OID)
	if err != nil {
		return nil, "", err
	}
	b, code := project(pre, post, current, c.Hunks, d.Hunks)
	return b, code, nil
}

func step(o Objects, p *domain.Plan, current string, s domain.Segment) (string, error) {
	diff, err := o.Diff(s.Post, current)
	if err != nil {
		return "", err
	}
	drift := map[string]domain.Change{}
	for _, d := range diff {
		drift[d.Path] = d
	}
	want := map[string]domain.Entry{}
	projected := map[string][]byte{}
	for _, c := range s.Changes {
		if d, changed := drift[c.Path]; changed {
			if d.New == c.Old {
				p.Notices = append(p.Notices, "ALREADY_REVERSED: "+c.Path)
				continue
			}
			data, code, err := expected(o, c, d)
			if err != nil {
				return "", err
			}
			if code != "" {
				p.Block(code, c.Path, s.Feature)
				continue
			}
			projected[c.Path] = data
		}
		want[c.Path] = c.Old
	}
	if p.Tier == domain.Blocked || len(want) == 0 {
		return current, nil
	}
	candidate, err := o.Merge(s.Post, current, s.Pre)
	if err != nil {
		return "", err
	}
	if candidate == "" {
		for _, c := range s.Changes {
			if _, ok := want[c.Path]; ok {
				p.Block(domain.TextOverlap, c.Path, s.Feature)
			}
		}
		return current, nil
	}
	actual, err := o.Diff(current, candidate)
	if err != nil {
		return "", err
	}
	for _, c := range actual {
		entry, ok := want[c.Path]
		matches := ok && entry == c.New
		if b, partial := projected[c.Path]; partial && c.New.Mode == entry.Mode {
			data, err := o.Blob(c.New.OID)
			if err != nil {
				return "", err
			}
			matches = bytes.Equal(data, b)
		}
		if !matches {
			p.Block(domain.Spillover, c.Path, s.Feature)
		}
		delete(want, c.Path)
	}
	for _, c := range s.Changes {
		if _, ok := want[c.Path]; ok {
			p.Block(domain.Spillover, c.Path, "missing inverse edit")
		}
	}
	return candidate, nil
}

func Inverse(o Objects, current string, segments []domain.Segment) (domain.Plan, error) {
	p := domain.Plan{Tier: domain.Unverified, Before: current}
	candidate := current
	for _, s := range slices.Backward(segments) {
		var err error
		candidate, err = step(o, &p, candidate, s)
		if err != nil || p.Tier == domain.Blocked {
			return p, err
		}
	}
	changes, err := o.Diff(current, candidate)
	if err != nil {
		return p, err
	}
	for _, c := range changes {
		p.Paths = append(p.Paths, c.Path)
	}
	slices.Sort(p.Paths)
	p.After = candidate
	return p, nil
}

type Options struct {
	Context                                    int
	Cascade, ConfirmTainted, ConfirmStructural bool
	Staged, Skipped                            []string
}

func Undo(o Objects, s domain.State, current, target string, opt Options) (domain.Plan, error) {
	p := impact(s, target, opt.Context, opt.ConfirmStructural)
	p.Kind = "undo"
	p.Before = current
	f, ok := s.Features[target]
	if !ok || target == domain.Unowned || s.Active != "" {
		return p, fmt.Errorf("need a recorded feature and no open window")
	}
	if f.Removed() {
		p.After = current
		p.Notices = append(p.Notices, "ALREADY_REVERSED: "+target)
		return p, nil
	}
	for _, e := range p.Edges {
		if e.Evidence == domain.RuntimeRisk || e.Evidence == domain.Demonstrated || e.Evidence == domain.Structural && opt.ConfirmStructural && e.From != domain.Unowned {
			continue
		}
		if !opt.Cascade || e.From == domain.Unowned {
			p.Block(domain.DependencyBlock, e.Path, e.From+" -> "+e.To+" ("+e.Evidence+")")
		}
	}
	var segments []domain.Segment
	for _, seg := range s.Segments {
		if seg.Feature != target && (!opt.Cascade || !slices.Contains(p.Cascade, seg.Feature)) {
			continue
		}
		if seg.Tainted && !opt.ConfirmTainted {
			p.Block(domain.Unsupported, "", seg.Feature+": HEAD changed; requires --confirm-tainted")
		}
		for _, c := range seg.Changes {
			if c.Excluded || path.Base(c.Path) == ".gitignore" || c.Path == ".undoanythingignore" {
				p.Block(domain.Unsupported, c.Path, "excluded image or snapshot policy change; restore manually")
			}
			if slices.Contains(opt.Staged, c.Path) {
				p.Block(domain.IndexConflict, c.Path, seg.Feature)
			}
			if slices.Contains(opt.Skipped, c.Path) {
				p.Block(domain.Unsupported, c.Path, "file exceeds size cap")
			}
			if domain.Artifact(c.Path) {
				p.Notices = append(p.Notices, "dependency or migration artifact; review manually: "+c.Path)
			}
		}
		segments = append(segments, seg)
	}
	if p.Tier == domain.Blocked {
		// Provide specific diagnostics alongside a dependency block, never an applicable tree.
		if len(segments) > 0 {
			detail, err := Inverse(o, current, segments)
			if err != nil {
				return p, err
			}
			p.Conflicts = append(p.Conflicts, detail.Conflicts...)
		}
		return p, nil
	}
	inv, err := Inverse(o, current, segments)
	inv.Target = target
	inv.Kind = "undo"
	inv.Edges = p.Edges
	inv.Cascade = p.Cascade
	inv.Cycles = p.Cycles
	inv.Notices = append(p.Notices, inv.Notices...)
	return inv, err
}
