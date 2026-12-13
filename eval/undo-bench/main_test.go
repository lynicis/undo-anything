package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplay(t *testing.T) {
	d := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = d
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for _, version := range []string{"old\nb\nc\nd\ne\nf\ng\nh\n", "feature\nb\nc\nd\ne\nf\ng\nh\n", "feature\nb\nc\nd\ne\nf\ng\nkeep\n"} {
		if err := os.WriteFile(filepath.Join(d, "file.go"), []byte(version), 0644); err != nil {
			t.Fatal(err)
		}
		git("add", "file.go")
		git("-c", "user.name=test", "-c", "user.email=test@invalid", "commit", "-qm", "boundary")
	}
	head := git("rev-parse", "HEAD")
	row, err := replay(d, head, "/usr/bin/true")
	if err != nil || !row.Baseline || !row.Clean || !row.Verified || !row.Oracle || row.FalseClean || row.Revert || !row.CommittedRevert {
		t.Fatalf("unexpected results: %+v %v", row, err)
	}
	if git("status", "--porcelain") != "" || git("rev-parse", "HEAD") != head {
		t.Error("benchmark changed input")
	}
	git("-c", "user.name=test", "-c", "user.email=test@invalid", "revert", "--no-edit", "HEAD")
	row, err = replay(d, git("rev-parse", "HEAD"), "/usr/bin/true")
	if err != nil || !row.Oracle || row.FalseClean {
		t.Fatalf("retained patch is already in the parent: %+v %v", row, err)
	}
}

func TestGate(t *testing.T) {
	s := summary{Repos: 20, N: 100, Clean: 80, Verified: 80, Revert: 60, Checked: 80}
	if !s.pass() {
		t.Fatal("20 point improvement should pass")
	}
	s.Clean--
	if s.pass() {
		t.Fatal("19 points passed")
	}
	s.Clean++
	s.FalseClean++
	if s.pass() {
		t.Fatal("higher false-clean rate passed")
	}
	s.FalseClean = 0
	s.Checked--
	if s.pass() {
		t.Fatal("unscored verified candidates passed")
	}
}
