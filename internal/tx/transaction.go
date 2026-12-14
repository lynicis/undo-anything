package tx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	json "github.com/bytedance/sonic"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
	"golang.org/x/sys/unix"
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
func (w Writer) Pin(kind, pinID, tree string) error {
	if w.RegisterPin != nil {
		if err := w.RegisterPin(kind, pinID, tree); err != nil {
			return err
		}
	}
	return w.Repo.Pin(kind, pinID, tree)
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
	info, err := os.Lstat(w.path())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("invalid journal path")
	}
	data, err := os.ReadFile(w.path())
	if err != nil {
		return nil, err
	}
	var journal Journal
	if err := json.Unmarshal(data, &journal); err != nil {
		return nil, err
	}
	if journal.Operation.ID == "" || journal.Operation.Before == "" || journal.Operation.After == "" {
		return nil, errors.New("invalid journal")
	}
	return &journal, nil
}
func syncDir(dir string) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	return errors.Join(unix.Fsync(fd), unix.Close(fd))
}
func (w Writer) save(journal *Journal, phase string) error {
	journal.Phase = phase
	file, err := os.CreateTemp(w.Repo.Data, "journal-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = json.ConfigFastest.NewEncoder(file).Encode(journal); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(file.Name(), w.path()); err != nil {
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
func (w Writer) finish(
	journal *Journal, operation domain.Operation, changes []domain.Change, record func(domain.Operation) error,
) (err error) {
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
	if err := w.verify(operation.After); err != nil {
		return err
	}
	w.event("verified")
	if err := w.save(journal, "committed"); err != nil {
		return err
	}
	if err := record(operation); err != nil {
		return err
	}
	w.event("metadata")
	return w.clear()
}
func (w Writer) Apply(operation domain.Operation, record func(domain.Operation) error) error {
	if j, err := w.Pending(); err != nil {
		return err
	} else if j != nil {
		return errors.New("pending recovery")
	}
	changes, err := w.Repo.Diff(operation.Before, operation.After)
	if err != nil {
		return err
	}
	if err = w.Check(changes); err != nil {
		return err
	}
	if err = w.verify(operation.Before); err != nil {
		return err
	}
	if err = w.Pin("snap", operation.Before, operation.Before); err != nil {
		return err
	}
	if operation.Restorable() {
		if err = w.Pin("recovery", operation.ID, operation.Before); err != nil {
			return err
		}
	}
	if err = w.Pin("snap", operation.After, operation.After); err != nil {
		return err
	}
	w.event("pinned")
	j := &Journal{Operation: operation, Changes: changes}
	if err = w.save(j, "prepared"); err != nil {
		return err
	}
	return w.finish(j, operation, changes, record)
}

// Restore checks the entire observed tree before writing: only the two known
// images of each journaled path are admissible, even after a second crash.
func (w Writer) Restore(checkpoint domain.Operation, record func(domain.Operation) error) error {
	journal, err := w.Pending()
	if err != nil {
		return err
	}
	current, _, err := w.Repo.Capture(w.Limit)
	if err != nil {
		return err
	}
	if journal == nil {
		journal, err = w.completedCheckpoint(checkpoint, current)
		if err != nil {
			return err
		}
	}
	operation := journal.Operation
	reverse, err := w.recoveryChanges(operation, current)
	if err != nil {
		return err
	}
	if journal.Restore == nil {
		restore := domain.Operation{
			Kind:   "recover",
			Before: current,
			After:  operation.Before,
			Parent: operation.ID,
			Tier:   domain.Unverified,
			ID:     domain.Digest([]string{"recover", operation.ID, current})[:24],
		}
		if err := w.Pin("recovery", restore.ID, current); err != nil {
			return err
		}
		journal.Restore = &restore
	}
	if journal.Restore.After != operation.Before || journal.Restore.Parent != operation.ID {
		return errors.New("invalid restore target")
	}
	if err := w.save(journal, "restoring"); err != nil {
		return err
	}
	return w.finish(journal, *journal.Restore, reverse, record)
}

func (w Writer) completedCheckpoint(operation domain.Operation, current string) (*Journal, error) {
	if !operation.Restorable() {
		return nil, errors.New("no restorable checkpoint")
	}
	if current != operation.After {
		return nil, ErrChanged
	}
	changes, err := w.Repo.Diff(operation.Before, operation.After)
	if err != nil {
		return nil, err
	}
	return &Journal{Operation: operation, Changes: changes}, nil
}

func (w Writer) recoveryChanges(operation domain.Operation, current string) ([]domain.Change, error) {
	ref := w.Repo.Ref("recovery", operation.ID)
	if operation.Irreversible {
		// Only a pending journal can use the segment snapshot for crash recovery.
		ref = w.Repo.Ref("snap", operation.Before)
	}
	pin, err := w.Repo.Text("rev-parse", "--verify", ref)
	if err != nil || pin != operation.Before {
		return nil, errors.New("missing or invalid recovery checkpoint")
	}
	known, err := w.Repo.Diff(operation.Before, operation.After)
	if err != nil {
		return nil, err
	}
	reverse, err := w.Repo.Diff(current, operation.Before)
	if err != nil {
		return nil, err
	}
	for _, change := range reverse {
		if !slices.ContainsFunc(known, func(candidate domain.Change) bool {
			return candidate.Path == change.Path && candidate.Old == change.New && candidate.New == change.Old
		}) {
			return nil, fmt.Errorf("%w: %s", ErrChanged, change.Path)
		}
	}
	return reverse, w.Check(reverse)
}
