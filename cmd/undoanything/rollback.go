package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/engine"
	"github.com/lynicis/undoanything/internal/sandbox"
	"github.com/lynicis/undoanything/internal/tx"
)

type request struct {
	Kind, Name                                 string
	Cascade, ConfirmTainted, ConfirmStructural bool
	Fingerprint                                string
	Destructive                                bool `json:",omitempty"`
}

func (a *app) rollback(cmd, name string) error {
	staged, err := a.r.Staged()
	if err != nil {
		return err
	}
	fingerprint := domain.Digest([]any{
		"v1", a.head, a.headLog, a.tree, a.state.Revision, staged, a.out.Skipped, a.cfg, a.trusted,
	})
	req := request{
		Kind: cmd, Name: name, Cascade: a.o.cascade, ConfirmTainted: a.o.confirmTainted,
		ConfirmStructural: a.o.confirmStructural, Fingerprint: fingerprint, Destructive: a.o.destructive,
	}
	var savedID string
	if cmd == cmdApply {
		savedID = name
		found, err := a.db.Get("plan", savedID, &req)
		if err != nil {
			return err
		}
		if !found || req.Fingerprint != fingerprint {
			a.out.Block(domain.StalePlan, "", "unknown plan or repository, configuration, trust or metadata changed")
			return nil
		}
	}
	if a.state.Active != "" || a.state.Features[req.Name].Name == "" {
		return errors.New("need a recorded feature and no open window")
	}
	if err := a.appendSegment(domain.Unowned); err != nil {
		return err
	}
	return a.planRollback(req, savedID, staged)
}

func (a *app) planRollback(req request, savedID string, staged []string) error {
	planning := a.state
	var warnings []string
	if req.Kind != cmdRedo {
		var err error
		planning, warnings, err = a.evidence()
		if err != nil {
			return err
		}
	}
	key := req.Fingerprint + req.Name
	if req.Kind == cmdImpact {
		return a.rollbackImpact(planning, req.Name, key, warnings)
	}
	plan, original, err := a.rollbackCandidate(req, planning, staged, warnings)
	if err != nil {
		return err
	}
	if req.Kind == cmdUndo && req.Destructive {
		plan.Notices = append(plan.Notices, "Destructive undo: no redo or recovery checkpoint after completion.")
	}
	plan.ID = domain.Digest([]any{req, plan})[:24]
	a.out.Plan = plan
	if savedID != "" && plan.ID != savedID {
		a.out.Block(domain.StalePlan, "", "candidate no longer matches plan")
		return nil
	}
	if plan.Tier != domain.Blocked {
		if err := a.verify(key); err != nil {
			return err
		}
	}
	return a.finishRollback(req, plan, original)
}

func (a *app) rollbackImpact(planning domain.State, name, key string, warnings []string) error {
	a.out.Plan = engine.Impact(planning, name, a.cfg.Context)
	var verified []domain.Edge
	if _, err := a.db.Get("evidence", key, &verified); err != nil {
		return err
	}
	if len(verified) > 0 {
		a.out.Notices = nil
		a.out.Edges = append(a.out.Edges, verified...)
	}
	a.out.Notices = append(a.out.Notices, warnings...)
	return nil
}

func (a *app) rollbackCandidate(
	req request, planning domain.State, staged, warnings []string,
) (domain.Plan, domain.Operation, error) {
	opt := engine.Options{
		Context: a.cfg.Context, Cascade: req.Cascade, ConfirmTainted: req.ConfirmTainted,
		ConfirmStructural: req.ConfirmStructural, Staged: staged, Skipped: a.out.Skipped,
	}
	var original domain.Operation
	var plan domain.Plan
	var err error
	if req.Kind == cmdRedo {
		original, err = a.redoOriginal(req.Name)
		if err != nil {
			return plan, original, err
		}
		plan, err = engine.Redo(a.r, a.state, original, a.tree, opt)
	} else {
		plan, err = engine.Undo(a.r, planning, a.tree, req.Name, opt)
		plan.Notices = append(plan.Notices, warnings...)
	}
	if err != nil {
		return plan, original, err
	}
	if engine.Resolvable(plan, opt) {
		a.interactive = a.interactive && !a.o.json && !a.o.dry && a.out.Kind != cmdApply
		a.out.Plan = plan
		plan, err = a.resolveConflict(req, planning, original, opt, plan)
	} else if plan.Tier != domain.Blocked {
		err = a.checkCandidate(&plan)
	}
	return plan, original, err
}

func (a *app) checkCandidate(plan *domain.Plan) error {
	changes, err := a.r.Diff(plan.Before, plan.After)
	if err != nil {
		return err
	}
	if plan.Resolution != "" {
		plan.Paths = nil
		for _, change := range changes {
			plan.Paths = append(plan.Paths, change.Path)
		}
	}
	if err = a.writer.Check(changes); errors.Is(err, tx.ErrChanged) {
		plan.Block(domain.PathCollision, "", err.Error())
		return nil
	}
	return err
}

func (a *app) redoOriginal(name string) (domain.Operation, error) {
	feature := a.state.Features[name]
	if !feature.Removed() {
		return domain.Operation{}, errors.New("feature is not undone")
	}
	if !feature.HasUndo() {
		return domain.Operation{}, errors.New("destructive undo saved no redo record")
	}
	original, err := a.db.Operation(feature.UndoID)
	if err != nil {
		return domain.Operation{}, err
	}
	for _, prev := range original.Previous {
		if a.state.Features[prev.Name].UndoID != feature.UndoID {
			return domain.Operation{}, errors.New("cascade no longer matches undo transaction")
		}
	}
	return original, nil
}

func (a *app) finishRollback(req request, plan domain.Plan, original domain.Operation) error {
	output := a.out
	if output.Tier == domain.Blocked || output.Tier == domain.Failed {
		if a.o.export {
			if err := a.bundle(req.Cascade, original); err != nil {
				return err
			}
		}
		if output.Tier == domain.Blocked || !a.o.force || a.o.dry || plan.Resolution == resolutionAI {
			return nil
		}
		output.Forced = true
	}
	if a.o.dry {
		if err := a.pin(plan.After); err != nil {
			return err
		}
		return a.db.Put("plan", plan.ID, req)
	}
	return a.commitRollback(req, plan, original)
}

func (a *app) commitRollback(req request, plan domain.Plan, original domain.Operation) error {
	// A net-zero cascade still changes which features are active.
	if req.Kind == cmdUndo && a.state.Features[req.Name].Removed() {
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
		a.out.Block(domain.StalePlan, "", "HEAD or configuration changed during planning")
		return nil
	}
	operation := a.operation(req.Kind, req.Name, plan.Before, plan.After)
	operation.Forced = a.out.Forced
	operation.PlanID = plan.ID
	operation.Irreversible = req.Kind == cmdUndo && req.Destructive
	operation.Resolution = plan.Resolution
	a.updateRollbackFeatures(&operation, req, plan, original)
	a.state.Head = a.head
	a.state.HeadLog = a.headLog
	a.state.Last = plan.After
	return a.applyRollback(operation)
}

func (a *app) updateRollbackFeatures(
	operation *domain.Operation, req request, plan domain.Plan, original domain.Operation,
) {
	if req.Kind == cmdRedo {
		operation.Parent = original.ID
		for _, prev := range original.Previous {
			operation.Previous = append(operation.Previous, a.state.Features[prev.Name])
			a.state.Features[prev.Name] = prev
		}
		return
	}
	names := []string{req.Name}
	if req.Cascade {
		names = plan.Cascade
	}
	for _, name := range names {
		feature := a.state.Features[name]
		operation.Previous = append(operation.Previous, feature)
		feature.State = domain.Undone
		if !operation.Irreversible {
			feature.UndoID = operation.ID
		}
		a.state.Features[name] = feature
	}
}

func (a *app) applyRollback(operation domain.Operation) error {
	if err := a.writer.Apply(operation, func(op domain.Operation) error {
		if op.Irreversible {
			// Keep the pre-image and ownership only in the in-flight journal.
			op.Before, op.Previous = "", nil
		}
		return a.db.Record(&a.state, op)
	}); err != nil {
		if journal, readErr := a.writer.Pending(); journal != nil || readErr != nil {
			a.out.Pending = true
			if !errors.Is(err, tx.ErrInterrupted) {
				err = errors.Join(tx.ErrInterrupted, err)
			}
		}
		if errors.Is(err, tx.ErrInterrupted) {
			a.out.Checkpoint = operation.ID
		}
		return err
	}
	if operation.Restorable() {
		a.out.Checkpoint = operation.ID
	}
	return nil
}

func (a *app) verify(key string) error {
	plan := &a.out.Plan
	plan.Notices = append(plan.Notices, "Runtime behavior, external state and unsaved buffers are not verified.")
	if len(a.cfg.Verify) == 0 {
		plan.Notices = append(plan.Notices, "No verification configured.")
		return nil
	}
	if !a.trusted {
		plan.Notices = append(plan.Notices, "Configuration not trusted. Review it before running undoanything trust.")
		return nil
	}
	base, err := a.verificationBaseline(plan.Before)
	if err != nil {
		return err
	}
	candidate, err := sandbox.Run(a.r, plan.After, a.cfg)
	if err != nil {
		return err
	}
	prior := len(plan.Edges)
	sandbox.Compare(plan, base, candidate)
	if len(plan.Edges) > prior {
		plan.Notices = slices.DeleteFunc(plan.Notices, func(s string) bool { return s == "no dependency evidence found" })
	}
	if err = a.db.Put("verification", plan.ID, plan.Checks); err != nil {
		return err
	}
	var known []domain.Edge
	if _, err := a.db.Get("evidence", key, &known); err != nil {
		return err
	}
	// A passing cascade says nothing about the target-only candidate.
	known = slices.DeleteFunc(known, func(e domain.Edge) bool { return e.PlanID == plan.ID })
	known = append(known, plan.Edges[prior:]...)
	slices.SortStableFunc(known, func(a, b domain.Edge) int { return strings.Compare(a.PlanID, b.PlanID) })
	return a.db.Put("evidence", key, known)
}

func (a *app) verificationBaseline(before string) ([]domain.Result, error) {
	var base []domain.Result
	baselineID := domain.Digest([]any{a.tree, a.cfg})
	found, err := a.db.Get("baseline", baselineID, &base)
	if err != nil {
		return nil, err
	}
	notPassed := func(result domain.Result) bool { return result.Status != "PASS" }
	if !found || slices.ContainsFunc(base, notPassed) {
		base, err = sandbox.Run(a.r, before, a.cfg)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(base, notPassed) {
			if err = a.db.Put("baseline", baselineID, base); err != nil {
				return nil, err
			}
		}
	}
	return base, nil
}

func (a *app) recover(journal *tx.Journal) error {
	if a.o.restore && a.o.status {
		return errors.New("choose --restore or --status")
	}
	history, err := a.db.History()
	if err != nil {
		return err
	}
	var last, operation domain.Operation
	if len(history) > 0 {
		last = history[len(history)-1]
	}
	if journal != nil {
		operation = journal.Operation
	} else if last.Restorable() {
		operation = last
	}
	a.out.Checkpoint = operation.ID
	if !a.o.restore {
		return nil
	}
	if operation.ID == "" {
		return errors.New("no pending or immediately preceding rollback to restore")
	}
	return a.restoreRollback(last, operation)
}

func (a *app) restoreRollback(last, operation domain.Operation) error {
	err := a.writer.Restore(operation, func(restore domain.Operation) error {
		if last.ID == restore.ID {
			return nil
		}
		if last.ID == operation.ID {
			for _, prev := range operation.Previous {
				a.state.Features[prev.Name] = prev
			}
			a.state.Last = operation.Before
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
	a.out.Message = fmt.Sprintf("Restored checkpoint %s", operation.ID)
	return nil
}
