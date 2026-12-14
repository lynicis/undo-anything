package tx

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
)

const limit = 5 << 20

func TestSyncDirRequiresDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := syncDir(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := syncDir(path); err == nil {
		t.Fatal("directory sync accepted a regular file")
	}
}

func fixture(t *testing.T) (*gitx.Repo, domain.Operation) {
	t.Helper()
	d := t.TempDir()
	if err := exec.Command("git", "init", "-q", d).Run(); err != nil {
		t.Fatal(err)
	}
	r, err := gitx.Open(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(r.Data, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a", "b", "outside"} {
		if err := os.WriteFile(filepath.Join(d, p), []byte("old\r\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	before, _, err := r.Capture(limit)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := r.Store([]byte("new\x00"))
	if err != nil {
		t.Fatal(err)
	}
	after, err := r.Tree(before, map[string]domain.Entry{"a": {OID: blob, Mode: "100755"}, "b": {}, "sub/c": {OID: blob, Mode: "100644"}})
	if err != nil {
		t.Fatal(err)
	}
	return r, domain.Operation{Kind: "undo", ID: "test", Before: before, After: after, Tier: domain.Unverified}
}
func record(domain.Operation) error { return nil }
func TestCrashWriter(t *testing.T) {
	if os.Getenv("UA_CHILD") == "" {
		t.Skip("helper process")
	}
	r, err := gitx.Open(os.Getenv("UA_CHILD"))
	if err != nil {
		t.Fatal(err)
	}
	w := Writer{Repo: r, Limit: limit, Observe: func(at string) {
		if at == os.Getenv("UA_STOP") {
			os.Exit(67)
		}
	}}
	op := domain.Operation{Kind: "undo", ID: "test", Before: os.Getenv("UA_PRE"), After: os.Getenv("UA_POST"), Tier: domain.Unverified}
	if err := w.Apply(op, record); err != nil {
		t.Fatal(err)
	}
}
func TestCrashEveryStep(t *testing.T) {
	r, op := fixture(t)
	for _, point := range []string{"pinned", "prepared", "temp:a", "write:a", "sync:a", "write:b", "sync:b", "temp:sub/c", "write:sub/c", "sync:sub/c", "verified", "committed", "metadata", "cleared"} {
		t.Run(point, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashWriter$")
			cmd.Env = append(os.Environ(), "UA_CHILD="+r.Root, "UA_STOP="+point, "UA_PRE="+op.Before, "UA_POST="+op.After)
			out, err := cmd.CombinedOutput()
			if err == nil || cmd.ProcessState.ExitCode() != 67 {
				t.Fatalf("missed crash point: %v %s", err, out)
			}
			w := Writer{Repo: r, Limit: limit}
			j, err := w.Pending()
			if err != nil {
				t.Fatal(err)
			}
			if (j == nil) != (point == "pinned" || point == "cleared") {
				t.Fatalf("bad journal %+v", j)
			}
			if point != "pinned" {
				if err := w.Restore(op, record); err != nil {
					t.Fatal(err)
				}
			}
			tree, _, err := r.Capture(limit)
			if err != nil || tree != op.Before {
				t.Fatal("not restored", tree, err)
			}
			if j, e := w.Pending(); j != nil || e != nil {
				t.Fatal(j, e)
			}
		})
	}
}
func TestRestoreLegacyJournal(t *testing.T) {
	r, op := fixture(t)
	w := Writer{Repo: r, Limit: limit}
	if err := w.Apply(op, func(domain.Operation) error { return errors.New("database unavailable") }); !errors.Is(err, ErrInterrupted) {
		t.Fatalf("expected a pending journal, got %v", err)
	}
	path := filepath.Join(r.Data, "journal.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"changes"`) {
		t.Fatal("new journal still stores the change list")
	}
	legacy := `{"changes":[{"path":"a"}],` + strings.TrimPrefix(string(data), "{")
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(domain.Operation{}, record); err != nil {
		t.Fatal(err)
	}
	if tree, _, err := r.Capture(limit); err != nil || tree != op.Before {
		t.Fatalf("legacy journal did not restore the original tree: %s, %v", tree, err)
	}
}
func TestExternalWriteAndResume(t *testing.T) {
	r, op := fixture(t)
	b := filepath.Join(r.Root, "b")
	w := Writer{Repo: r, Limit: limit}
	w.Observe = func(at string) {
		if at == "sync:a" {
			if err := os.WriteFile(b, []byte("external"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Apply(op, record); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	w.Observe = nil
	if err := w.Restore(op, record); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(b); string(data) != "external" {
		t.Fatal("clobbered external edit")
	}
	if err := os.WriteFile(b, []byte("old\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(op, func(domain.Operation) error { return errors.New("database unavailable") }); err == nil {
		t.Fatal("missed failing metadata commit")
	}
	if err := w.Restore(op, record); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := r.Capture(limit); got != op.Before {
		t.Fatal(got)
	}
}
func TestPrivateRecreation(t *testing.T) {
	r, op := fixture(t)
	for _, mode := range []os.FileMode{0600, 0700} {
		path := filepath.Join(r.Root, "b")
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		tree, _, err := r.Capture(limit)
		if err != nil {
			t.Fatal(err)
		}
		op.Before = tree
		w := Writer{Repo: r, Limit: limit}
		if err := w.Apply(op, record); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(op, record); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != mode {
			t.Errorf("restored %o as %o", mode, fi.Mode().Perm())
		}
	}
}
func TestCrossDevicePreflight(t *testing.T) {
	r, op := fixture(t)
	list, err := r.Diff(op.Before, op.After)
	if err != nil {
		t.Fatal(err)
	}
	r.Data = "/dev" // Read-only probe of a separate devfs; never run Apply against it.
	w := Writer{Repo: r, Limit: limit}
	for _, c := range list {
		if err := w.Check([]domain.Change{c}); !errors.Is(err, syscall.EXDEV) {
			t.Errorf("%s not refused before application: %v", c.Path, err)
		}
	}
}
func TestNoFollow(t *testing.T) {
	r, op := fixture(t)
	outside := t.TempDir()
	w := Writer{Repo: r, Limit: limit, Observe: func(at string) {
		if at == "prepared" {
			if err := os.Symlink(outside, filepath.Join(r.Root, "sub")); err != nil {
				t.Fatal(err)
			}
		}
	}}
	if err := w.Apply(op, record); err == nil {
		t.Fatal("wrote through symlink")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	for _, p := range []string{"../escaped", ".git/config", "/absolute", "./file", strings.Repeat("../", 5) + "file"} {
		if err := w.write(domain.Change{Path: p}); err == nil {
			t.Error("accepted", p)
		}
	}
}
