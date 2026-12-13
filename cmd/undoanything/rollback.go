package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"undoanything/internal/domain"
	"undoanything/internal/engine"
	"undoanything/internal/sandbox"
	"undoanything/internal/tx"
)

type request struct {
	Kind, Name                                 string
	Cascade, ConfirmTainted, ConfirmStructural bool
	Fingerprint                                string
}

func (a *app) rollback(cmd, name string) error {
	staged, err := a.r.Staged()
	if err != nil {
		return err
	}
	fingerprint := domain.Digest([]any{"v1", a.head, a.headLog, a.tree, a.state.Revision, staged, a.out.Skipped, a.cfg, a.trusted})
	q := request{cmd, name, a.o.cascade, a.o.confirmTainted, a.o.confirmStructural, fingerprint}
	var savedID string
	if cmd == "apply" {
		savedID = name
		found, err := a.db.Get("plan", savedID, &q)
		if err != nil {
			return err
		}
		if !found || q.Fingerprint != fingerprint {
			a.out.Block(domain.StalePlan, "", "unknown plan or repository, configuration, trust or metadata changed")
			return nil
		}
		cmd, name = q.Kind, q.Name
	}
	if a.state.Active != "" || a.state.Features[name].Name == "" {
		return errors.New("need a recorded feature and no open window")
	}
	if err := a.appendSegment(domain.Unowned); err != nil {
		return err
	}
	planning := a.state
	var warnings []string
	if cmd != "redo" {
		planning, warnings, err = a.evidence()
		if err != nil {
			return err
		}
	}
	if cmd == "impact" {
		a.out.Plan = engine.Impact(planning, name, a.cfg.Context)
		var verified []domain.Edge
		if _, err := a.db.Get("evidence", fingerprint+name, &verified); err != nil {
			return err
		}
		if len(verified) > 0 {
			a.out.Notices = nil
			a.out.Edges = append(a.out.Edges, verified...)
		}
		a.out.Notices = append(a.out.Notices, warnings...)
		return nil
	}
	opt := engine.Options{Context: a.cfg.Context, Cascade: q.Cascade, ConfirmTainted: q.ConfirmTainted, ConfirmStructural: q.ConfirmStructural, Staged: staged, Skipped: a.out.Skipped}
	var original domain.Operation
	var p domain.Plan
	if cmd == "redo" {
		f := a.state.Features[name]
		if !f.Removed() {
			return errors.New("feature is not undone")
		}
		original, err = a.db.Operation(f.UndoID)
		if err != nil {
			return err
		}
		for _, prev := range original.Previous {
			if a.state.Features[prev.Name].UndoID != f.UndoID {
				return errors.New("cascade no longer matches undo transaction")
			}
		}
		p, err = engine.Redo(a.r, a.state, original, a.tree, opt)
	} else {
		p, err = engine.Undo(a.r, planning, a.tree, name, opt)
		p.Notices = append(p.Notices, warnings...)
	}
	if err != nil {
		return err
	}
	if p.Tier != domain.Blocked {
		changes, err := a.r.Diff(p.Before, p.After)
		if err != nil {
			return err
		}
		if err = a.writer.Check(changes); errors.Is(err, tx.ErrChanged) {
			p.Block(domain.PathCollision, "", err.Error())
		} else if err != nil {
			return err
		}
	}
	p.ID = domain.Digest([]any{q, p})[:24]
	a.out.Plan = p
	if savedID != "" && p.ID != savedID {
		a.out.Block(domain.StalePlan, "", "candidate no longer matches plan")
		return nil
	}
	if p.Tier != domain.Blocked {
		if err = a.verify(fingerprint + name); err != nil {
			return err
		}
	}
	v := a.out
	if v.Tier == domain.Blocked || v.Tier == domain.Failed {
		if a.o.export {
			if err := a.bundle(q.Cascade, original); err != nil {
				return err
			}
		}
		if v.Tier == domain.Blocked || !a.o.force || a.o.dry {
			return nil
		}
		v.Forced = true
	}
	if a.o.dry {
		if err := a.pin(p.After); err != nil {
			return err
		}
		return a.db.Put("plan", p.ID, q)
	}
	// A net-zero cascade still changes which features are active.
	if cmd == "undo" && a.state.Features[name].Removed() {
		return nil
	}
	if err := a.r.Preflight(); err != nil {
		return err
	}
	head, headLog, err := a.r.Head()
	if err != nil {
		return err
	}
	cfg, err := sandbox.Load(a.r)
	if err != nil {
		return err
	}
	if head != a.head || headLog != a.headLog || domain.Digest(cfg) != domain.Digest(a.cfg) {
		v.Block(domain.StalePlan, "", "HEAD or configuration changed during planning")
		return nil
	}
	op := a.operation(cmd, name, p.Before, p.After)
	op.Forced = v.Forced
	op.PlanID = p.ID
	if cmd == "redo" {
		op.Parent = original.ID
		for _, prev := range original.Previous {
			op.Previous = append(op.Previous, a.state.Features[prev.Name])
			a.state.Features[prev.Name] = prev
		}
	} else {
		names := []string{name}
		if q.Cascade {
			names = p.Cascade
		}
		for _, n := range names {
			f := a.state.Features[n]
			op.Previous = append(op.Previous, f)
			f.State = domain.Undone
			f.UndoID = op.ID
			a.state.Features[n] = f
		}
	}
	a.state.Head = a.head
	a.state.HeadLog = a.headLog
	a.state.Last = p.After
	if err := a.pin(p.Before); err != nil {
		return err
	}
	if err := a.writer.Apply(op, func(op domain.Operation) error { return a.db.Record(&a.state, op) }); err != nil {
		if j, readErr := a.writer.Pending(); j != nil || readErr != nil {
			v.Pending = true
			if !errors.Is(err, tx.ErrInterrupted) {
				err = errors.Join(tx.ErrInterrupted, err)
			}
		}
		if errors.Is(err, tx.ErrInterrupted) {
			v.Checkpoint = op.ID
		}
		return err
	}
	v.Checkpoint = op.ID
	return nil
}

func (a *app) verify(key string) error {
	p := &a.out.Plan
	p.Notices = append(p.Notices, "Runtime behavior, external state and unsaved buffers are not verified.")
	if len(a.cfg.Verify) == 0 {
		p.Notices = append(p.Notices, "No verification configured.")
		return nil
	}
	if !a.trusted {
		p.Notices = append(p.Notices, "Configuration not trusted. Review it before running undoanything trust.")
		return nil
	}
	var base []domain.Result
	id := domain.Digest([]any{a.tree, a.cfg})
	found, err := a.db.Get("baseline", id, &base)
	if err != nil {
		return err
	}
	notPassed := func(r domain.Result) bool { return r.Status != "PASS" }
	if !found || slices.ContainsFunc(base, notPassed) {
		base, err = sandbox.Run(a.r, p.Before, a.cfg)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(base, notPassed) {
			if err = a.db.Put("baseline", id, base); err != nil {
				return err
			}
		}
	}
	candidate, err := sandbox.Run(a.r, p.After, a.cfg)
	if err != nil {
		return err
	}
	prior := len(p.Edges)
	sandbox.Compare(p, base, candidate)
	if len(p.Edges) > prior {
		p.Notices = slices.DeleteFunc(p.Notices, func(s string) bool { return s == "no dependency evidence found" })
	}
	if err = a.db.Put("verification", p.ID, p.Checks); err != nil {
		return err
	}
	var known []domain.Edge
	if _, err := a.db.Get("evidence", key, &known); err != nil {
		return err
	}
	// A passing cascade says nothing about the target-only candidate.
	known = slices.DeleteFunc(known, func(e domain.Edge) bool { return e.PlanID == p.ID })
	known = append(known, p.Edges[prior:]...)
	slices.SortStableFunc(known, func(a, b domain.Edge) int { return strings.Compare(a.PlanID, b.PlanID) })
	return a.db.Put("evidence", key, known)
}

func (a *app) recover(j *tx.Journal) error {
	if a.o.restore && a.o.status {
		return errors.New("choose --restore or --status")
	}
	history, err := a.db.History()
	if err != nil {
		return err
	}
	var last, op domain.Operation
	if len(history) > 0 {
		last = history[len(history)-1]
	}
	if j != nil {
		op = j.Operation
	} else if last.Kind == "undo" || last.Kind == "redo" {
		op = last
	}
	a.out.Checkpoint = op.ID
	if !a.o.restore {
		return nil
	}
	if op.ID == "" {
		return errors.New("no pending or immediately preceding rollback to restore")
	}
	err = a.writer.Restore(op, func(restore domain.Operation) error {
		if last.ID == restore.ID {
			return nil
		}
		if last.ID == op.ID {
			for _, prev := range op.Previous {
				a.state.Features[prev.Name] = prev
			}
			a.state.Last = op.Before
		}
		return a.db.Record(&a.state, restore)
	})
	if err != nil {
		if errors.Is(err, tx.ErrInterrupted) {
			pending, readErr := a.writer.Pending()
			a.out.Pending = pending != nil || readErr != nil
		}
		return err
	}
	a.out.Pending = false
	a.out.Message = fmt.Sprintf("Restored checkpoint %s", op.ID)
	return nil
}
