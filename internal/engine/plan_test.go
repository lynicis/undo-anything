package engine

import (
	"bytes"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	json "github.com/bytedance/sonic"
	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
)

func objects(t *testing.T) *gitx.Repo {
	t.Helper()
	d := t.TempDir()
	if err := exec.Command("git", "init", "-q", d).Run(); err != nil {
		t.Fatal(err)
	}
	r, e := gitx.Open(d)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func tree(t *testing.T, r *gitx.Repo, files map[string]string) string {
	t.Helper()
	m := map[string]domain.Entry{}
	for p, s := range files {
		oid, err := r.Store([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		m[p] = domain.Entry{OID: oid, Mode: "100644"}
	}
	v, err := r.Tree("", m)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func segment(t *testing.T, r *gitx.Repo, feature, pre, post string) domain.Segment {
	t.Helper()
	v, err := r.Diff(pre, post)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Segment{Feature: feature, Pre: pre, Post: post, Changes: v}
}
func TestProperties(t *testing.T) {
	r := objects(t)
	mk := func(x, y string) string { return tree(t, r, map[string]string{"x": x, "y": y, "z": "unchanged"}) }
	before, after, both, retained := mk("a", "b"), mk("A", "b"), mk("A", "B"), mk("a", "B")
	a, b := segment(t, r, "A", before, after), segment(t, r, "B", after, both)
	undo := func(s domain.Segment, current string) domain.Plan {
		t.Helper()
		p, e := Inverse(r, current, []domain.Segment{s})
		if e != nil || p.Tier != domain.Unverified {
			t.Fatalf("%+v %v", p, e)
		}
		return p
	}
	if undo(a, after).After != before {
		t.Fatal("P1: inverse did not restore pre-image")
	}
	if p := undo(a, before); p.After != before || !strings.Contains(strings.Join(p.Notices, ","), "ALREADY_REVERSED") {
		t.Fatal("P2: not idempotent", p)
	}
	p := undo(a, both)
	if p.After != retained {
		t.Fatal("P5: lost independent edits", p)
	}
	if undo(segment(t, r, "redo", both, p.After), p.After).After != both {
		t.Fatal("P3: lost pre-undo tree")
	}
	if undo(a, undo(b, both).After).After != undo(b, p.After).After {
		t.Fatal("P4: disjoint operations did not commute")
	}
	one, _ := json.Marshal(p)
	two, _ := json.Marshal(undo(a, both))
	if !bytes.Equal(one, two) {
		t.Fatal("P6: non-deterministic output")
	}
}

type unexpectedMerge struct {
	Objects
	tree string
}

func (o unexpectedMerge) Merge(_, _, _ string) (string, error) { return o.tree, nil }
func TestRejectSpillover(t *testing.T) {
	r := objects(t)
	mk := func(a, b string) string { return tree(t, r, map[string]string{"target": a, "untouched": b}) }
	pre, post := mk("old", "keep"), mk("new", "keep")
	seg := segment(t, r, "A", pre, post)
	for _, bad := range []string{mk("old", "lost"), mk("unrelated", "keep"), post} {
		p, err := Inverse(unexpectedMerge{r, bad}, post, []domain.Segment{seg})
		if err != nil || p.Tier != domain.Blocked || p.Conflicts[0].Code != domain.Spillover || p.After != "" {
			t.Fatal(p, err)
		}
	}
}

func TestAlignedText(t *testing.T) {
	r := objects(t)
	mk := func(s string) string { return tree(t, r, map[string]string{"x": s}) }
	pre := "a\nb\nc\nold\ne\nf\ng\nh\n"
	post := strings.Replace(pre, "old", "new", 1)
	s := segment(t, r, "A", mk(pre), mk(post))
	p, err := Inverse(r, mk("initial\n"+post+"kept\n"), []domain.Segment{s})
	if err != nil || p.After != mk("initial\n"+pre+"kept\n") {
		t.Fatal(p, err)
	}
	for _, tc := range []struct {
		text string
		code domain.Code
	}{{strings.Replace(post, "new", "conflict", 1), domain.TextOverlap}, {post + post, domain.Ambiguous}} {
		p, err := Inverse(r, mk(tc.text), []domain.Segment{s})
		if err != nil || p.Tier != domain.Blocked || p.Conflicts[0].Code != tc.code {
			t.Fatal(p, err)
		}
	}
}
func TestDependencyClosure(t *testing.T) {
	seg := func(f string, start, n int) domain.Segment {
		return domain.Segment{Feature: f, Changes: []domain.Change{{Path: "x", Old: domain.Entry{Mode: "100644", OID: "a"}, New: domain.Entry{Mode: "100644", OID: "b"}, Hunks: []domain.Hunk{{Old: domain.Range{Start: start, Count: 1}, New: domain.Range{Start: start, Count: n}}}}}}
	}
	s := domain.State{Segments: []domain.Segment{seg("A", 10, 1), seg("far", 0, 8), seg("B", 20, 1), seg("C", 40, 1), seg(domain.Unowned, 40, 1)}, Edges: []domain.Edge{{From: "C", To: "B", Evidence: domain.Declared}, {From: "B", To: "C", Evidence: domain.Declared}}}
	p := Impact(s, "A", 3)
	if !reflect.DeepEqual(p.Cascade, []string{"C", "B", "A"}) || !reflect.DeepEqual(p.Cycles, [][]string{{"B", "C"}}) || len(p.Edges) != 4 {
		t.Fatalf("incomplete graph: %+v", p)
	}
	if got := Impact(s, "A", 2); len(got.Edges) != 0 {
		t.Fatalf("context leaked: %+v", got)
	}
}
func FuzzFootprint(f *testing.F) {
	f.Add("first\n", "last\n", uint8(3))
	f.Add("\x00", "", uint8(1))
	f.Add("aa\r\n", "x\r\n", uint8(0))
	f.Fuzz(func(t *testing.T, prefix, suffix string, n uint8) {
		if len(prefix)+len(suffix) > 65536 {
			return
		}
		prefix += "\n"
		suffix = "\n" + suffix
		offset := strings.Count(prefix, "\n")
		insert := strings.Repeat("unchanged\n", int(n))
		h := domain.Hunk{Old: domain.Range{Start: offset, Count: 1}, New: domain.Range{Start: offset, Count: 1}}
		delta := domain.Hunk{New: domain.Range{Count: int(n)}}
		got, code := project([]byte(prefix+"before\n"+suffix), []byte(prefix+"after\n"+suffix), []byte(insert+prefix+"after\n"+suffix), []domain.Hunk{h}, []domain.Hunk{delta})
		if code != "" && code != domain.Ambiguous {
			t.Fatal(code)
		}
		if code == "" && string(got) != insert+prefix+"before\n"+suffix {
			t.Fatal("changed bytes outside feature")
		}
	})
}
