package engine

import (
	"testing"

	"github.com/lynicis/undoanything/internal/domain"
)

func TestResolutionFootprint(t *testing.T) {
	r := objects(t)
	mk := func(x string) string { return tree(t, r, map[string]string{"x": x}) }
	undo := domain.Operation{Feature: "A", Before: mk("new\ntop\nmid\nfeature\nend\n"), After: mk("top\nmid\nold\nend\n")}
	live := mk("top\nmid\nconflict\nkept\n")
	opt := Options{Context: 3}
	plan, err := Redo(r, domain.State{}, undo, live, opt)
	if err != nil || !Resolvable(plan, opt) {
		t.Fatal(plan, err)
	}
	draft, err := Resolve(r, domain.State{}, undo, plan, opt, true)
	if err != nil || draft.Tree != mk("new\ntop\nmid\nconflict\nkept\n") {
		t.Fatal("clean hunk was not applied independently", draft, err)
	}
	for _, tc := range []struct {
		text    string
		allowed bool
	}{
		{"new\ntop\nmid\nresolved\nkept\n", true},
		{"new\ntop\nmid\none\ntwo\nkept\n", true},
		{"new\ntop\nmid\nresolved\nchanged\n", false},
		{"new\ntop\nwrong\nconflict\nkept\n", false},
		{"new\ntop\nmid\nconflict\ninserted\nkept\n", false},
	} {
		diff, err := r.Diff(draft.Tree, mk(tc.text))
		if err != nil || (draft.Validate(diff) == nil) != tc.allowed {
			t.Fatalf("unexpected authorization: %q %v %v", tc.text, diff, err)
		}
	}
}

func TestResolutionBoundaries(t *testing.T) {
	r := objects(t)
	mk := func(x string) string { return tree(t, r, map[string]string{"x": x}) }
	for _, tc := range []struct{ name, base, desired, live, want string }{
		{"competing-insert", "a\nb\n", "a\nnew\nb\n", "a\nother\nb\n", "a\nnew\nb\n"},
		{"deletion", "a\nold\nb\n", "a\nb\n", "a\nlater\nb\n", "a\nb\n"},
		{"adjacent-insert", "a\nold\nb\n", "a\nnew\nb\n", "a\nkeep\nold\nb\n", "a\nkeep\nnew\nb\n"},
		{"ambiguous", "a\nold\nb\n", "a\nnew\nb\n", "a\ncombined\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			undo := domain.Operation{Feature: "A", Before: mk(tc.desired), After: mk(tc.base)}
			opt := Options{Context: 3}
			plan, err := Redo(r, domain.State{}, undo, mk(tc.live), opt)
			if err != nil || !Resolvable(plan, opt) {
				t.Fatal(plan, err)
			}
			got, err := Resolve(r, domain.State{}, undo, plan, opt, false)
			if tc.want == "" {
				if err == nil {
					t.Fatal("ambiguous overwrite was allowed")
				}
			} else if err != nil || got.Tree != mk(tc.want) {
				t.Fatal(got, err)
			}
		})
	}
}
