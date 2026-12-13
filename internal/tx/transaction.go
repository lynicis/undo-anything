package tx

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"undoanything/internal/domain"
	"undoanything/internal/gitx"
)

var ErrInterrupted = errors.New("execution interrupted after journal preparation")

type Writer struct {
	Repo        *gitx.Repo
	Limit       int64
	Observe     func(string)
	RegisterPin func(kind, id, tree string) error
}

// Register before publishing: even a crash before the journal or operation
// record must leave a way for retention GC to find the pin.
func (w Writer) Pin(kind, id, tree string) error {
	if w.RegisterPin != nil {
		if err := w.RegisterPin(kind, id, tree); err != nil {
			return err
		}
	}
	return w.Repo.Pin(kind, id, tree)
}

func (w Writer) event(point string) {
	if w.Observe != nil {
		w.Observe(point)
	}
}

type Journal struct {
	Operation domain.Operation  `json:"operation"`
	Changes   []domain.Change   `json:"changes"`
	Phase     string            `json:"phase"`
	Restore   *domain.Operation `json:"restore,omitempty"`
}

func (w Writer) path() string { return filepath.Join(w.Repo.Data, "journal.json") }
func (w Writer) Pending() (*Journal, error) {
	fi, err := os.Lstat(w.path())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("invalid journal path")
	}
	data, err := os.ReadFile(w.path())
	if err != nil {
		return nil, err
	}
	var j Journal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, err
	}
	if j.Operation.ID == "" || j.Operation.Before == "" || j.Operation.After == "" {
		return nil, errors.New("invalid journal")
	}
	return &j, nil
}
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func (w Writer) save(j *Journal, phase string) error {
	j.Phase = phase
	f, err := os.CreateTemp(w.Repo.Data, "journal-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(j); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), w.path()); err != nil {
		return err
	}
	if err := syncDir(w.Repo.Data); err != nil {
		return err
	}
	w.event(phase)
	return nil
}
func (w Writer) clear() error {
	files, err := os.ReadDir(w.Repo.Data)
	if err != nil {
		return err
	}
	for _, f := range files {
		if !f.IsDir() && (strings.HasPrefix(f.Name(), "payload-") || strings.HasPrefix(f.Name(), "journal-")) {
			if err := os.Remove(filepath.Join(w.Repo.Data, f.Name())); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(w.path()); err != nil {
		return err
	}
	if err := syncDir(w.Repo.Data); err != nil {
		return err
	}
	w.event("cleared")
	return nil
}
func (w Writer) verify(expected string) error {
	tree, _, err := w.Repo.Capture(w.Limit)
	if err != nil {
		return err
	}
	if tree != expected {
		return fmt.Errorf("%w: tree is %s, expected %s", ErrChanged, tree, expected)
	}
	return nil
}
func (w Writer) finish(j *Journal, op domain.Operation, changes []domain.Change, record func(domain.Operation) error) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(ErrInterrupted, err)
		}
	}()
	for _, c := range changes {
		if err := w.write(c); err != nil {
			return err
		}
	}
	if err := w.verify(op.After); err != nil {
		return err
	}
	w.event("verified")
	if err := w.save(j, "committed"); err != nil {
		return err
	}
	if err := record(op); err != nil {
		return err
	}
	w.event("metadata")
	return w.clear()
}
func (w Writer) Apply(op domain.Operation, record func(domain.Operation) error) error {
	if j, err := w.Pending(); err != nil {
		return err
	} else if j != nil {
		return errors.New("pending recovery")
	}
	changes, err := w.Repo.Diff(op.Before, op.After)
	if err != nil {
		return err
	}
	if err = w.Check(changes); err != nil {
		return err
	}
	if err = w.verify(op.Before); err != nil {
		return err
	}
	if err = w.Pin("recovery", op.ID, op.Before); err != nil {
		return err
	}
	if err = w.Pin("snap", op.After, op.After); err != nil {
		return err
	}
	w.event("pinned")
	j := &Journal{Operation: op, Changes: changes}
	if err = w.save(j, "prepared"); err != nil {
		return err
	}
	return w.finish(j, op, changes, record)
}

// Restore checks the entire observed tree before writing: only the two known
// images of each journaled path are admissible, even after a second crash.
func (w Writer) Restore(op domain.Operation, record func(domain.Operation) error) error {
	j, err := w.Pending()
	if err != nil {
		return err
	}
	current, _, err := w.Repo.Capture(w.Limit)
	if err != nil {
		return err
	}
	if j == nil {
		if op.Kind != "undo" && op.Kind != "redo" {
			return errors.New("no restorable checkpoint")
		}
		if current != op.After {
			return ErrChanged
		}
		changes, err := w.Repo.Diff(op.Before, op.After)
		if err != nil {
			return err
		}
		j = &Journal{Operation: op, Changes: changes}
	} else {
		op = j.Operation
	}
	pin, err := w.Repo.Text("rev-parse", "--verify", "refs/undoanything/recovery/"+op.ID)
	if err != nil || pin != op.Before {
		return errors.New("missing or invalid recovery checkpoint")
	}
	known, err := w.Repo.Diff(op.Before, op.After)
	if err != nil {
		return err
	}
	reverse, err := w.Repo.Diff(current, op.Before)
	if err != nil {
		return err
	}
	for _, change := range reverse {
		if !slices.ContainsFunc(known, func(c domain.Change) bool { return c.Path == change.Path && c.Old == change.New && c.New == change.Old }) {
			return fmt.Errorf("%w: %s", ErrChanged, change.Path)
		}
	}
	if err := w.Check(reverse); err != nil {
		return err
	}
	if j.Restore == nil {
		restore := domain.Operation{Kind: "recover", Before: current, After: op.Before, Parent: op.ID, Tier: domain.Unverified, ID: domain.Digest([]string{"recover", op.ID, current})[:24]}
		if err := w.Pin("recovery", restore.ID, current); err != nil {
			return err
		}
		j.Restore = &restore
	}
	if j.Restore.After != op.Before || j.Restore.Parent != op.ID {
		return errors.New("invalid restore target")
	}
	if err := w.save(j, "restoring"); err != nil {
		return err
	}
	return w.finish(j, *j.Restore, reverse, record)
}
