package gitx

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lynicis/undoanything/internal/domain"
)

func repo(t *testing.T) *Repo {
	t.Helper()
	d := t.TempDir()
	git(t, d, "init", "-q")
	r, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func put(t *testing.T, r *Repo, p, s string) {
	t.Helper()
	f := filepath.Join(r.Root, p)
	if err := os.MkdirAll(filepath.Dir(f), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte(s), 0644); err != nil {
		t.Fatal(err)
	}
}
func snap(t *testing.T, r *Repo) string {
	t.Helper()
	id, _, err := r.Capture(1024)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func TestCapture(t *testing.T) {
	r := repo(t)
	put(t, r, "tracked", "staged")
	put(t, r, "secret", "hidden")
	git(t, r.Root, "add", "tracked", "secret")
	index := git(t, r.Root, "write-tree")
	for p, s := range map[string]string{".gitignore": ".env\n", ".env": "PASSWORD", ".undoanythingignore": "secret\ntmp/*\n", "tmp/key": "skip", ".undoanything/config.toml": "x", "tracked": "real\r\n", "large": strings.Repeat("L", 1025), "a\nb": "ok", "-name": "ok", ".gitattributes": "tracked text eol=lf\n"} {
		put(t, r, p, s)
	}
	id, skipped, err := r.Capture(1024)
	if err != nil || !reflect.DeepEqual(skipped, []string{"large"}) {
		t.Fatal(id, skipped, err)
	}
	entries, err := r.Entries(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 6 || entries["-name"].OID == "" || entries["a\nb"].OID == "" {
		t.Fatal(entries)
	}
	b, err := r.Blob(entries["tracked"].OID)
	if err != nil || string(b) != "real\r\n" {
		t.Fatalf("stored %q %v", b, err)
	}
	if got := git(t, r.Root, "write-tree"); got != index {
		t.Fatalf("real index changed: %s", got)
	}
	if id != snap(t, r) {
		t.Fatal("non-deterministic snapshot")
	}
	if err := r.Pin("snap", id, id); err != nil {
		t.Fatal(err)
	}
	if got := git(t, r.Root, "rev-parse", "refs/undoanything/snap/"+id); got != id {
		t.Fatal(got)
	}
}
func TestFootprints(t *testing.T) {
	r := repo(t)
	put(t, r, "a", "a\nb\nc\nd\n")
	put(t, r, "bin", "\x00")
	put(t, r, "from", "content")
	put(t, r, "script", "x")
	pre := snap(t, r)
	put(t, r, "a", "X\na\nB\nc\n")
	put(t, r, "bin", "\x00abc")
	if err := os.Rename(filepath.Join(r.Root, "from"), filepath.Join(r.Root, "to")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(r.Root, "script"), 0755); err != nil {
		t.Fatal(err)
	}
	post := snap(t, r)
	changes, err := r.Diff(pre, post)
	if err != nil || len(changes) != 5 {
		t.Fatal(changes, err)
	}
	want := []domain.Hunk{{Old: domain.Range{}, New: domain.Range{Start: 0, Count: 1}}, {Old: domain.Range{Start: 1, Count: 1}, New: domain.Range{Start: 2, Count: 1}}, {Old: domain.Range{Start: 3, Count: 1}, New: domain.Range{Start: 4}}}
	if !reflect.DeepEqual(changes[0].Hunks, want) || !changes[1].Binary || changes[2].Rename != "to" || changes[3].New.Mode != "100755" || changes[4].Rename != "from" {
		t.Fatalf("bad footprint %+v", changes)
	}
	m := map[string]domain.Entry{}
	for _, c := range changes {
		m[c.Path] = c.Old
	}
	if got, err := r.Tree(post, m); err != nil || got != pre {
		t.Fatalf("restore got %s %v, want %s", got, err, pre)
	}
}
func TestRawBatchRechecksChangedPaths(t *testing.T) {
	r := repo(t)
	put(t, r, "a", "inside")
	root, err := os.OpenRoot(r.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	path := filepath.Join(r.Root, "a")
	old, err := FileInfo(root, "a")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	_, err = r.hashBatch(root, []string{"a"}, []os.FileInfo{old})
	if err == nil {
		t.Fatal("did not revalidate opened descriptor")
	}
}

func TestRejectPathOrRepoEscape(t *testing.T) {
	r := repo(t)
	for _, p := range []string{"", "..", "./x", "/x", "a/../x", "a//b", ".git/config", "p/.GIT/x", "a\x00b", "bad\xff"} {
		if ValidPath(p) {
			t.Errorf("accepted %q", p)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(r.Root, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Capture(1024); err == nil {
		t.Fatal("followed symlink")
	}
	if err := r.Preflight(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"MERGE_HEAD", "rebase-merge", "rebase-apply", "CHERRY_PICK_HEAD"} {
		f := filepath.Join(r.GitDir, p)
		if err := os.WriteFile(f, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if r.Preflight() == nil {
			t.Errorf("missed %s", p)
		}
		os.Remove(f)
	}
	git(t, r.Root, "config", "merge.untrusted.driver", "exit 0")
	if r.Preflight() == nil {
		t.Fatal("custom merge driver was allowed")
	}
}
