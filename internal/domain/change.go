package domain

import (
	"bytes"
	"path"
	"strings"
)

type Code string

const (
	TextOverlap      Code = "TEXT_OVERLAP"
	Ambiguous        Code = "AMBIGUOUS_CONTEXT"
	ModifiedCreated  Code = "MODIFIED_CREATED_FILE"
	RecreatedDeleted Code = "RECREATED_DELETED_FILE"
	BinaryDivergence Code = "BINARY_DIVERGENCE"
	ArtifactConflict Code = "ARTIFACT_NON_COMMUTATIVE"
	PathCollision    Code = "PATH_COLLISION"
	TypeMismatch     Code = "TYPE_MISMATCH"
	IndexConflict    Code = "INDEX_CONFLICT"
	StalePlan        Code = "STALE_PLAN"
	ConcurrentWrite  Code = "CONCURRENT_WRITE"
	DependencyBlock  Code = "DEPENDENCY_BLOCK"
	Unsupported      Code = "UNSUPPORTED_STATE"
	Spillover        Code = "FOOTPRINT_VIOLATION"
)

type Entry struct {
	OID  string `json:"oid"`
	Mode string `json:"mode"`
}

// Ranges are zero-based, half-open. A zero length identifies an insertion point.
type Range struct {
	Start int `json:"start"`
	Count int `json:"count"`
}

func (r Range) End() int { return r.Start + r.Count }

type Hunk struct {
	Old Range `json:"old"`
	New Range `json:"new"`
}

type Change struct {
	Path     string `json:"path"`
	Old      Entry  `json:"old"`
	New      Entry  `json:"new"`
	Hunks    []Hunk `json:"hunks,omitempty"`
	Binary   bool   `json:"binary,omitempty"`
	Rename   string `json:"rename,omitempty"`
	Excluded bool   `json:"excluded_image,omitempty"`
	Risk     string `json:"runtime_risk,omitempty"`
}

// Risk uses zero-context patches so removals and additions get the same warning.
func Risk(p string, patch []byte) string {
	if strings.HasSuffix(strings.ToLower(p), ".sql") || strings.Contains("/"+p, "/migrations/") {
		return "migration or external state"
	}
	switch path.Ext(p) {
	case ".go", ".ts", ".tsx", ".js", ".py":
		for _, marker := range []string{
			"func init(", "reflect.", "os.Getenv(", "os.LookupEnv(",
			"context.WithValue(", "process.env", "os.environ", "os.getenv(",
		} {
			if bytes.Contains(patch, []byte(marker)) {
				return "unverified runtime behavior: " + marker
			}
		}
	}
	return ""
}

func Artifact(name string) bool {
	name = strings.ToLower(name)
	switch path.Base(name) {
	case "go.mod", "go.sum", "go.work", "go.work.sum", "package.json", "package-lock.json", "pnpm-lock.yaml",
		"yarn.lock", "bun.lockb", "cargo.toml", "pyproject.toml", "requirements.txt", "pom.xml", "gemfile",
		"composer.json", "terraform.tfstate", ".terraform.lock.hcl":
		return true
	}
	return strings.HasSuffix(name, ".lock") || strings.Contains("/"+name, "/migrations/") ||
		strings.HasSuffix(name, ".sql")
}

// Divergence returns a conflict when line merging would violate an atomic rule.
func (c Change) Divergence(current Entry) Code {
	switch {
	case current == c.New || current == c.Old:
		return ""
	case c.Old.OID == "":
		return ModifiedCreated
	case c.New.OID == "":
		return RecreatedDeleted
	case current.OID == "":
		return PathCollision
	case current.Mode != c.New.Mode || c.Old.Mode != c.New.Mode:
		return TypeMismatch
	case c.Binary:
		return BinaryDivergence
	case Artifact(c.Path):
		return ArtifactConflict
	case c.Rename != "":
		return TextOverlap
	}
	return ""
}
