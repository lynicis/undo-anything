package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/lynicis/undoanything/internal/domain"
)

func (a *app) reattribute() error {
	opts := a.o
	if err := a.validateReattribute(opts); err != nil {
		return err
	}
	scan := bufio.NewScanner(a.in)
	if opts.to == "" && !opts.json {
		fmt.Fprint(a.prompt, "Move to feature: ")
		if scan.Scan() {
			opts.to = strings.TrimSpace(scan.Text())
		}
	}
	if opts.to != domain.Unowned && !validName(opts.to) || a.state.Features[opts.to].Removed() {
		return errors.New("invalid --to feature")
	}
	if err := a.appendSegment(domain.Unowned); err != nil {
		return err
	}
	index, err := a.reattributeSource(opts)
	if err != nil {
		return err
	}
	seg := a.state.Segments[index]
	edits, err := a.reattributeEdits(opts, seg.Changes, scan)
	if err != nil {
		return err
	}
	return a.moveReattributedEdits(index, seg, opts.to, edits)
}

func (a *app) validateReattribute(opts options) error {
	if a.state.Active != "" {
		return errors.New("end the active feature first")
	}
	if opts.hunk < 0 || opts.hunk != 0 && (opts.all || opts.pick) ||
		opts.all && opts.pick || opts.json && !opts.all && opts.hunk == 0 {
		return errors.New("choose --all, --hunk N or -p")
	}
	return nil
}

func (a *app) reattributeSource(opts options) (int, error) {
	for index := len(a.state.Segments) - 1; index >= 0; index-- {
		seg := a.state.Segments[index]
		if seg.Feature != opts.from && strconv.Itoa(seg.Seq) != opts.from {
			continue
		}
		if slices.ContainsFunc(seg.Changes, func(change domain.Change) bool { return change.Excluded }) {
			return 0, errors.New("cannot split a segment with an excluded file image")
		}
		if seg.Feature == opts.to || a.state.Features[seg.Feature].Removed() {
			return 0, errors.New("source is undone or identical to destination")
		}
		return index, nil
	}
	return 0, errors.New("no matching source segment")
}

func (a *app) reattributeChoice(opts options, scan *bufio.Scanner) func(string, string) bool {
	num := 0
	return func(path, preview string) bool {
		num++
		if opts.all || opts.hunk != 0 {
			return opts.all || opts.hunk == num
		}
		fmt.Fprintf(a.prompt, "%q #%d %s\nMove this change? [y/N] ", path, num, preview)
		return scan.Scan() && strings.EqualFold(strings.TrimSpace(scan.Text()), "y")
	}
}

func (a *app) reattributeEdits(
	opts options, changes []domain.Change, scan *bufio.Scanner,
) (map[string]domain.Entry, error) {
	edits := map[string]domain.Entry{}
	choose := a.reattributeChoice(opts, scan)
	for _, change := range changes {
		if opts.path != "" && opts.path != change.Path {
			continue
		}
		if change.Rename != "" && (opts.path != "" || !opts.all) {
			return nil, errors.New("move renames as a complete segment with --all")
		}
		if err := a.selectReattributeChange(change, choose, edits); err != nil {
			return nil, err
		}
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	if len(edits) == 0 {
		return nil, errors.New("no hunks selected")
	}
	return edits, nil
}

func (a *app) selectReattributeChange(
	change domain.Change, choose func(string, string) bool, edits map[string]domain.Entry,
) error {
	if change.Binary || change.Old.Mode != change.New.Mode || len(change.Hunks) == 0 {
		if choose(change.Path, "whole file") {
			edits[change.Path] = change.New
		}
		return nil
	}
	return a.selectReattributeText(change, choose, edits)
}

func (a *app) selectReattributeText(
	change domain.Change, choose func(string, string) bool, edits map[string]domain.Entry,
) error {
	pre, err := a.r.Blob(change.Old.OID)
	if err != nil {
		return err
	}
	post, err := a.r.Blob(change.New.OID)
	if err != nil {
		return err
	}
	old, next := bytes.SplitAfter(pre, []byte("\n")), bytes.SplitAfter(post, []byte("\n"))
	var buffer bytes.Buffer
	start := 0
	for _, hunk := range change.Hunks {
		if hunk.Old.End() > len(old) || hunk.New.End() > len(next) {
			return errors.New("invalid hunk range")
		}
		removed := bytes.Join(old[hunk.Old.Start:hunk.Old.End()], nil)
		added := bytes.Join(next[hunk.New.Start:hunk.New.End()], nil)
		if choose(change.Path, fmt.Sprintf("-%q +%q", removed, added)) {
			buffer.Write(bytes.Join(old[start:hunk.Old.Start], nil))
			buffer.Write(added)
			start = hunk.Old.End()
		}
	}
	buffer.Write(bytes.Join(old[start:], nil))
	if !bytes.Equal(buffer.Bytes(), pre) {
		oid, err := a.r.Store(buffer.Bytes())
		if err != nil {
			return err
		}
		edits[change.Path] = domain.Entry{Mode: change.New.Mode, OID: oid}
	}
	return nil
}

func (a *app) moveReattributedEdits(index int, seg domain.Segment, target string, edits map[string]domain.Entry) error {
	state := &a.state
	mid, err := a.r.Tree(seg.Pre, edits)
	if err != nil {
		return err
	}
	if err := a.pin(mid); err != nil {
		return err
	}
	moved := seg
	moved.Feature = target
	moved.Post = mid
	moved.Changes, err = a.r.Diff(seg.Pre, mid)
	if err != nil {
		return err
	}
	state.Segments[index] = moved
	if mid != seg.Post {
		seg.Pre = mid
		seg.Changes, err = a.r.Diff(mid, seg.Post)
		if err != nil {
			return err
		}
		state.Segments = slices.Insert(state.Segments, index+1, seg)
	}
	for index := range state.Segments {
		state.Segments[index].Seq = index + 1
	}
	for _, name := range []string{seg.Feature, target} {
		if name == domain.Unowned {
			continue
		}
		feature := state.Features[name]
		feature.Name = name
		feature.State = domain.Closed
		for _, part := range state.Of(name) {
			if part.Tainted {
				feature.State = domain.Tainted
			}
		}
		state.Features[name] = feature
	}
	return a.record(cmdReattribute, target, a.tree)
}
