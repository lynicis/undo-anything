package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lynicis/undoanything/internal/domain"
)

func TestAtomicHistory(t *testing.T) {
	d := filepath.Join(t.TempDir(), "db? #")
	if _, err := Open(d, false); err == nil {
		t.Fatal("missing init silently succeeded")
	}
	s, err := Open(d, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(d, false); err == nil {
		t.Fatal("second writer acquired lock")
	}
	state := domain.State{Last: "tree1"}
	op := domain.Operation{ID: "one", Kind: "init", After: state.Last}
	if err := s.Record(&state, op); err != nil {
		t.Fatal(err)
	}
	state.Last = "bad"
	if err := s.Record(&state, op); err == nil {
		t.Fatal("overwrote history")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(d, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	got, err := s.State()
	if err != nil || got.Last != "tree1" || got.Revision != 1 {
		t.Fatal(got, err)
	}
	ops, err := s.History()
	if err != nil || len(ops) != 1 || ops[0].ID != "one" {
		t.Fatal(ops, err)
	}
	if _, err := os.Stat(filepath.Join(d, "metadata.db")); err != nil {
		t.Fatal(err)
	}
}
func TestRejectMetadataSymlink(t *testing.T) {
	d := filepath.Join(t.TempDir(), "data")
	outside := t.TempDir()
	if err := os.Symlink(outside, d); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(d, true); err == nil {
		t.Fatal("followed symlink")
	}
	if files, _ := os.ReadDir(outside); len(files) != 0 {
		t.Fatal(files)
	}
}
