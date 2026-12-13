package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (a *app) gc() error {
	keep := map[string]bool{a.state.Last: true}
	for _, seg := range a.state.Segments {
		keep[seg.Pre] = true
		keep[seg.Post] = true
	}
	for _, f := range a.state.Features {
		if f.Removed() {
			op, err := a.db.Operation(f.UndoID)
			if err != nil {
				return err
			}
			keep[op.Before] = true
			keep[op.After] = true
		}
	}
	items, err := a.db.Expired(a.cfg.RetentionDays)
	if err != nil {
		return err
	}
	refs, err := a.r.Text("for-each-ref", "--format=%(refname) %(objectname)", "refs/undoanything/")
	if err != nil {
		return err
	}
	live := map[string]string{}
	for _, line := range strings.Split(refs, "\n") {
		ref, oid, _ := strings.Cut(line, " ")
		live[ref] = oid
	}
	count := 0
	for _, item := range items {
		if item.Kind == "snap" && keep[item.ID] {
			continue
		}
		if item.Tree != "" {
			ref := a.r.Ref(item.Kind, item.ID)
			if live[ref] == item.Tree {
				a.out.Notices = append(a.out.Notices, ref)
				if !a.o.dry {
					if _, err := a.r.Text("update-ref", "--no-deref", "-d", ref, item.Tree); err != nil {
						return err
					}
				}
			}
		}
		count++
		if a.o.dry {
			continue
		}
		if item.Kind == "bundle" && len(item.ID) == 24 && strings.Trim(item.ID, "0123456789abcdef") == "" {
			if err := os.Remove(filepath.Join(a.r.Data, "bundle-"+item.ID+".json")); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if err := a.db.Forget(item); err != nil {
			return err
		}
	}
	a.out.Message = fmt.Sprintf("Expired: %d private refs, %d cache entries. Git controls object pruning.", len(a.out.Notices), count)
	return nil
}
