package domain

import "testing"

func TestDivergence(t *testing.T) {
	a, b, c := Entry{"a", "100644"}, Entry{"b", "100644"}, Entry{"c", "100644"}
	for _, tc := range []struct {
		change  Change
		current Entry
		want    Code
	}{
		{Change{Path: "x", New: b}, c, ModifiedCreated},
		{Change{Path: "x", Old: a}, c, RecreatedDeleted},
		{Change{Path: "x", Old: a, New: b, Binary: true}, c, BinaryDivergence},
		{Change{Path: "x", Old: a, New: b, Binary: true}, a, ""},
		{Change{Path: "x", Old: a, New: b}, Entry{}, PathCollision},
		{Change{Path: "x", Old: a, New: b}, Entry{"c", "100755"}, TypeMismatch},
		{Change{Path: "go.mod", Old: a, New: b}, c, ArtifactConflict},
		{Change{Path: "sub/package-lock.json", Old: a, New: b}, c, ArtifactConflict},
		{Change{Path: "migrations/002.sql", Old: a, New: b}, c, ArtifactConflict},
		{Change{Path: "test/main.go", Old: a, New: b}, c, ""},
	} {
		if got := tc.change.Divergence(tc.current); got != tc.want {
			t.Errorf("%+v: %s, want %s", tc, got, tc.want)
		}
	}
}
