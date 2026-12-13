package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestMergeInverse(t *testing.T) {
	d := t.TempDir()
	git(t, d, "init", "-q")
	file := filepath.Join(d, "x")
	tree := func(content string) string {
		if err := os.WriteFile(file, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		git(t, d, "add", "x")
		return git(t, d, "write-tree")
	}
	pre := tree("before\n2\n3\n4\n5\n6\n7\n")
	post := tree("after\n2\n3\n4\n5\n6\n7\n")
	conflict := tree("later\n2\n3\n4\n5\n6\n7\n")
	want := tree("before\n2\n3\n4\n5\n6\nedit\n")
	current := tree("after\n2\n3\n4\n5\n6\nedit\n")
	r, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ ours, want string }{{current, want}, {post, pre}, {pre, pre}, {conflict, ""}} {
		got, err := r.Merge(post, tc.ours, pre)
		if err != nil || got != tc.want {
			t.Errorf("merge(%s): got %s, %v; want %s", tc.ours, got, err, tc.want)
		}
	}
	if git(t, d, "write-tree") != current || git(t, d, "diff") != "" {
		t.Fatal("merge changed checkout")
	}
}
