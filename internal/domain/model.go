package domain

import (
	"crypto/sha256"
	"encoding/hex"

	json "github.com/bytedance/sonic"
)

const (
	Unowned      = "unowned"
	Open         = "OPEN"
	Closed       = "CLOSED"
	Tainted      = "TAINTED"
	Undone       = "UNDONE"
	Stale        = "UNDONE_STALE"
	Verified     = "CLEAN_VERIFIED"
	Unverified   = "CLEAN_UNVERIFIED"
	Blocked      = "BLOCKED"
	Failed       = "FAILED_VERIFY"
	Declared     = "DECLARED"
	Demonstrated = "DEMONSTRATED"
	Structural   = "STRUCTURAL"
	Overlap      = "OVERLAP"
	RuntimeRisk  = "RUNTIME_RISK"
)

type Segment struct {
	Feature   string   `json:"feature"`
	Seq       int      `json:"seq"`
	Pre       string   `json:"pre"`
	Post      string   `json:"post"`
	HeadStart string   `json:"head_start"`
	HeadEnd   string   `json:"head_end"`
	Tainted   bool     `json:"tainted,omitempty"`
	Changes   []Change `json:"footprint"`
}

type Feature struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Label  string `json:"label,omitempty"`
	UndoID string `json:"undo_id,omitempty"`
}

func (f Feature) Removed() bool { return f.State == Undone || f.State == Stale }
func (f Feature) HasUndo() bool { return f.Removed() && f.UndoID != "" }

type Edge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Evidence string `json:"evidence"`
	PlanID   string `json:"plan_id,omitempty"`
	Path     string `json:"path,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

type Location struct {
	Path string
	Line int
}
type Reference struct {
	Definition Location
	Use        Location
	Symbol     string
}

type State struct {
	Revision   int
	Last       string
	Head       string
	HeadLog    int64
	Active     string
	Excluded   map[string]bool `json:",omitempty"`
	Features   map[string]Feature
	Segments   []Segment
	Edges      []Edge
	References []Reference `json:"-"`
}

func (s State) Of(name string) []Segment {
	var list []Segment
	for _, seg := range s.Segments {
		if seg.Feature == name {
			list = append(list, seg)
		}
	}
	return list
}

type Operation struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	Feature      string    `json:"feature,omitempty"`
	Before       string    `json:"before"`
	After        string    `json:"after"`
	Tier         string    `json:"tier"`
	Forced       bool      `json:"forced,omitempty"`
	Irreversible bool      `json:"irreversible,omitempty"`
	Resolution   string    `json:"resolution,omitempty"`
	Previous     []Feature `json:"previous,omitempty"`
	PlanID       string    `json:"plan_id,omitempty"`
	Parent       string    `json:"parent,omitempty"`
}

func (op Operation) Restorable() bool {
	return !op.Irreversible && (op.Kind == "undo" || op.Kind == "redo")
}

type Conflict struct {
	Code   Code   `json:"code"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type Result struct {
	Status string `json:"status"`
	Output string `json:"diagnostic,omitempty"`
}

type Check struct {
	Baseline  Result `json:"baseline"`
	Candidate Result `json:"candidate"`
	Outcome   string `json:"outcome"`
}

type Plan struct {
	ID         string     `json:"plan_id,omitempty"`
	Tier       string     `json:"tier"`
	Kind       string     `json:"operation,omitempty"`
	Target     string     `json:"target,omitempty"`
	Before     string     `json:"before,omitempty"`
	After      string     `json:"after,omitempty"`
	Paths      []string   `json:"paths,omitempty"`
	Conflicts  []Conflict `json:"conflicts,omitempty"`
	Notices    []string   `json:"notices,omitempty"`
	Edges      []Edge     `json:"dependencies,omitempty"`
	Cascade    []string   `json:"cascade,omitempty"`
	Cycles     [][]string `json:"cycles,omitempty"`
	Checks     []Check    `json:"verification,omitempty"`
	Checkpoint string     `json:"checkpoint,omitempty"`
	Resolution string     `json:"resolution,omitempty"`
	Forced     bool       `json:"forced,omitempty"`
}

func (p *Plan) Block(code Code, path, detail string) {
	p.Tier = Blocked
	p.Conflicts = append(p.Conflicts, Conflict{code, path, detail})
}

// Digest is used only on JSON domain records (no arbitrary user values).
func Digest(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
