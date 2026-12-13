package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"undoanything/internal/domain"
)

func (a *app) reattribute() error {
	s := &a.state
	o := a.o
	if s.Active != "" {
		return errors.New("end the active feature first")
	}
	if o.hunk < 0 || o.hunk != 0 && (o.all || o.pick) || o.all && o.pick || o.json && !o.all && o.hunk == 0 {
		return errors.New("choose --all, --hunk N or -p")
	}
	scan := bufio.NewScanner(a.in)
	if o.to == "" && !o.json {
		fmt.Fprint(a.prompt, "Move to feature: ")
		if scan.Scan() {
			o.to = strings.TrimSpace(scan.Text())
		}
	}
	if o.to != domain.Unowned && !validName(o.to) || s.Features[o.to].Removed() {
		return errors.New("invalid --to feature")
	}
	if err := a.appendSegment(domain.Unowned); err != nil {
		return err
	}
	i := len(s.Segments) - 1
	for ; i >= 0; i-- {
		seg := s.Segments[i]
		if seg.Feature == o.from || strconv.Itoa(seg.Seq) == o.from {
			break
		}
	}
	if i < 0 {
		return errors.New("no matching source segment")
	}
	seg := s.Segments[i]
	if slices.ContainsFunc(seg.Changes, func(c domain.Change) bool { return c.Excluded }) {
		return errors.New("cannot split a segment with an excluded file image")
	}
	if seg.Feature == o.to || s.Features[seg.Feature].Removed() {
		return errors.New("source is undone or identical to destination")
	}
	edits := map[string]domain.Entry{}
	num := 0
	for _, c := range seg.Changes {
		if o.path != "" && o.path != c.Path {
			continue
		}
		if c.Rename != "" && (o.path != "" || !o.all) {
			return errors.New("move renames as a complete segment with --all")
		}
		choose := func(preview string) bool {
			num++
			if o.all || o.hunk != 0 {
				return o.all || o.hunk == num
			}
			fmt.Fprintf(a.prompt, "%q #%d %s\nMove this change? [y/N] ", c.Path, num, preview)
			return scan.Scan() && strings.EqualFold(strings.TrimSpace(scan.Text()), "y")
		}
		if c.Binary || c.Old.Mode != c.New.Mode || len(c.Hunks) == 0 {
			if choose("whole file") {
				edits[c.Path] = c.New
			}
			continue
		}
		pre, err := a.r.Blob(c.Old.OID)
		if err != nil {
			return err
		}
		post, err := a.r.Blob(c.New.OID)
		if err != nil {
			return err
		}
		old, next := bytes.SplitAfter(pre, []byte("\n")), bytes.SplitAfter(post, []byte("\n"))
		var b bytes.Buffer
		start := 0
		for _, h := range c.Hunks {
			if h.Old.End() > len(old) || h.New.End() > len(next) {
				return errors.New("invalid hunk range")
			}
			removed := bytes.Join(old[h.Old.Start:h.Old.End()], nil)
			added := bytes.Join(next[h.New.Start:h.New.End()], nil)
			if choose(fmt.Sprintf("-%q +%q", removed, added)) {
				b.Write(bytes.Join(old[start:h.Old.Start], nil))
				b.Write(added)
				start = h.Old.End()
			}
		}
		b.Write(bytes.Join(old[start:], nil))
		if !bytes.Equal(b.Bytes(), pre) {
			oid, err := a.r.Store(b.Bytes())
			if err != nil {
				return err
			}
			edits[c.Path] = domain.Entry{Mode: c.New.Mode, OID: oid}
		}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	if len(edits) == 0 {
		return errors.New("no hunks selected")
	}
	mid, err := a.r.Tree(seg.Pre, edits)
	if err != nil {
		return err
	}
	if err := a.pin(mid); err != nil {
		return err
	}
	moved := seg
	moved.Feature = o.to
	moved.Post = mid
	moved.Changes, err = a.r.Diff(seg.Pre, mid)
	if err != nil {
		return err
	}
	s.Segments[i] = moved
	if mid != seg.Post {
		seg.Pre = mid
		seg.Changes, err = a.r.Diff(mid, seg.Post)
		if err != nil {
			return err
		}
		s.Segments = slices.Insert(s.Segments, i+1, seg)
	}
	for i := range s.Segments {
		s.Segments[i].Seq = i + 1
	}
	for _, name := range []string{seg.Feature, o.to} {
		if name == domain.Unowned {
			continue
		}
		f := s.Features[name]
		f.Name = name
		f.State = domain.Closed
		for _, part := range s.Of(name) {
			if part.Tainted {
				f.State = domain.Tainted
			}
		}
		s.Features[name] = f
	}
	return a.record("reattribute", o.to, a.tree)
}
