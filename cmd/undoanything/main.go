package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"undoanything/internal/domain"
	"undoanything/internal/gitx"
	"undoanything/internal/sandbox"
	"undoanything/internal/store"
	"undoanything/internal/tx"
)

const usage = `undoanything — selective rollback for Git worktrees
  init | begin NAME [--label TEXT] | switch NAME | end | status
  list | show NAME | diff NAME | history | depend NAME --on NAME
  impact NAME | undo NAME | redo NAME | apply PLAN_ID
    [--dry-run] [--cascade] [--confirm-tainted] [--confirm-structural]
    [--export-conflict-bundle] [--force]
  trust [--revoke] | recover [--status | --restore] | gc [--dry-run]
  hook begin NAME | hook switch NAME | hook end
  reattribute --to NAME [--from SEQ|NAME] [--path FILE] [--hunk N | --all | -p]
Use --json for machine-readable output.`

type options struct {
	force, export, restore, status, revoke          bool
	json, all, pick                                 bool
	label, from, to, path, on                       string
	hunk                                            int
	dry, cascade, confirmTainted, confirmStructural bool
}

func parse(args []string) (options, []string, error) {
	var o options
	var pos []string
	fs := flag.NewFlagSet("undoanything", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&o.json, "json", false, "")
	fs.BoolVar(&o.all, "all", false, "")
	fs.BoolVar(&o.pick, "p", false, "")
	fs.BoolVar(&o.dry, "dry-run", false, "")
	fs.BoolVar(&o.force, "force", false, "")
	fs.BoolVar(&o.export, "export-conflict-bundle", false, "")
	fs.BoolVar(&o.restore, "restore", false, "")
	fs.BoolVar(&o.status, "status", false, "")
	fs.BoolVar(&o.revoke, "revoke", false, "")
	fs.BoolVar(&o.cascade, "cascade", false, "")
	fs.BoolVar(&o.confirmTainted, "confirm-tainted", false, "")
	fs.BoolVar(&o.confirmStructural, "confirm-structural", false, "")
	fs.IntVar(&o.hunk, "hunk", 0, "")
	fs.StringVar(&o.from, "from", domain.Unowned, "")
	fs.StringVar(&o.to, "to", "", "")
	fs.StringVar(&o.on, "on", "", "")
	fs.StringVar(&o.path, "path", "", "")
	fs.StringVar(&o.label, "label", "", "")
	for len(args) > 0 {
		if strings.HasPrefix(args[0], "-") && args[0] != "-" {
			if err := fs.Parse(args); err != nil {
				return o, nil, err
			}
			args = fs.Args()
		} else {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	if len(pos) > 0 {
		allowed := map[string]string{
			"begin": "label", "switch": "label", "depend": "on", "reattribute": "to from path all p hunk",
			"trust": "revoke", "recover": "status restore", "gc": "dry-run",
			"undo": "dry-run force cascade confirm-tainted confirm-structural export-conflict-bundle",
			"redo": "dry-run force export-conflict-bundle", "apply": "dry-run force export-conflict-bundle",
		}
		var err error
		fs.Visit(func(f *flag.Flag) {
			if f.Name != "json" && !slices.Contains(strings.Fields(allowed[pos[0]]), f.Name) {
				err = fmt.Errorf("--%s is not valid for %s", f.Name, pos[0])
			}
		})
		if err != nil {
			return o, nil, err
		}
	}
	return o, pos, nil
}

type response struct {
	domain.Plan
	Message   string             `json:"message,omitempty"`
	Active    string             `json:"active,omitempty"`
	Unowned   []domain.Change    `json:"unowned,omitempty"`
	Pending   bool               `json:"pending"`
	Execution string             `json:"execution,omitempty"`
	Skipped   []string           `json:"skipped,omitempty"`
	Features  []domain.Feature   `json:"features,omitempty"`
	Feature   *domain.Feature    `json:"feature,omitempty"`
	Segments  []domain.Segment   `json:"segments,omitempty"`
	Diff      string             `json:"diff,omitempty"`
	History   []domain.Operation `json:"history,omitempty"`
	Bundle    string             `json:"bundle,omitempty"`
}
type app struct {
	r          *gitx.Repo
	db         *store.Store
	state      domain.State
	o          options
	out        *response
	in         io.Reader
	prompt     io.Writer
	cfg        sandbox.Config
	trusted    bool
	writer     tx.Writer
	tree, head string
	headLog    int64
}

func main() { os.Exit(app{}.run(".", os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
func (a app) run(dir string, args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "hook" {
		return hook(dir, args[1:], out)
	}
	if len(args) == 0 || slices.Contains(args, "--help") || args[0] == "help" {
		fmt.Fprintln(out, usage)
		return 0
	}
	if args[0] == "--version" {
		args[0] = "version"
	}
	o, pos, err := parse(args)
	v := response{Plan: domain.Plan{Tier: domain.Unverified}}
	a.o, a.out, a.in, a.prompt = o, &v, in, stderr
	if err == nil {
		err = a.execute(dir, pos)
	}
	if err != nil {
		code := domain.Unsupported
		switch {
		case errors.Is(err, gitx.ErrType):
			code = domain.TypeMismatch
		case errors.Is(err, tx.ErrChanged):
			code = domain.ConcurrentWrite
		case errors.Is(err, tx.ErrIndex):
			code = domain.IndexConflict
		}
		if errors.Is(err, tx.ErrInterrupted) {
			v.Execution = "INTERRUPTED"
			v.Message = "Files may have changed. Stop and inspect recover --status before continuing."
			v.Conflicts = append(v.Conflicts, domain.Conflict{Code: code, Detail: err.Error()})
		} else {
			v.Block(code, "", err.Error())
		}
	}
	if o.json || slices.Contains(args, "--json") {
		err = json.NewEncoder(out).Encode(v)
	} else {
		v.print(out)
		err = nil
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if v.Execution == "INTERRUPTED" {
		return 3
	}
	if v.Tier == domain.Blocked || v.Tier == domain.Failed && !v.Forced {
		return 2
	}
	return 0
}
func (v response) print(out io.Writer) {
	line := func(f string, args ...any) { fmt.Fprintf(out, f+"\n", args...) }
	if v.Execution == "INTERRUPTED" {
		line("INTERRUPTED %s %s (plan tier: %s)", v.Kind, v.Target, v.Tier)
	} else {
		line("%s %s %s", v.Tier, v.Kind, v.Target)
	}
	if v.Message != "" {
		line("%s", v.Message)
	}
	if v.Kind == "status" || v.Kind == "recover" {
		line("active: %q; pending journal: %t", v.Active, v.Pending)
		for _, c := range v.Unowned {
			line("unowned: %q", c.Path)
		}
	}
	for _, p := range v.Skipped {
		line("skipped (size limit): %q", p)
	}
	for _, f := range v.Features {
		line("%s\t%s\t%q", f.Name, f.State, f.Label)
	}
	if v.Feature != nil {
		line("%s\t%s\t%q", v.Feature.Name, v.Feature.State, v.Feature.Label)
	}
	for _, s := range v.Segments {
		line("#%d %s -> %s", s.Seq, s.Pre, s.Post)
		for _, c := range s.Changes {
			line("  %q (%d hunks)", c.Path, len(c.Hunks))
		}
	}
	if v.Diff != "" {
		fmt.Fprint(out, v.Diff)
	}
	for _, op := range v.History {
		line("%s %s %s %s %s -> %s forced=%t", op.ID, op.Kind, op.Feature, op.Tier, op.Before, op.After, op.Forced)
	}
	for _, e := range v.Edges {
		line("%s: %s -> %s %q %q", e.Evidence, e.From, e.To, e.Path, e.Detail)
		if e.PlanID != "" {
			line("  observed in plan: %s", e.PlanID)
		}
	}
	if len(v.Cascade) > 1 {
		line("cascade: %s", strings.Join(v.Cascade, ", "))
	}
	for _, group := range v.Cycles {
		line("cycle: %s", strings.Join(group, ", "))
	}
	for i, c := range v.Checks {
		line("check %d: baseline %s, candidate %s (%s)", i+1, c.Baseline.Status, c.Candidate.Status, c.Outcome)
		if c.Candidate.Output != "" {
			line("  %q", c.Candidate.Output)
		}
	}
	if v.Forced {
		line("FORCED: regression overridden")
	}
	if v.Bundle != "" {
		line("bundle: %s", v.Bundle)
	}
	for _, n := range v.Notices {
		line("%s", n)
	}
	for _, c := range v.Conflicts {
		line("%s %q %s", c.Code, c.Path, c.Detail)
	}
	if v.ID != "" {
		line("plan: %s", v.ID)
	}
	for _, p := range v.Paths {
		line("  %q", p)
	}
	if v.Checkpoint != "" {
		line("checkpoint: %s", v.Checkpoint)
	}
}
func (a *app) execute(dir string, pos []string) error {
	if len(pos) == 0 {
		return errors.New(usage)
	}
	cmd := pos[0]
	a.out.Kind = cmd
	want, ok := map[string]int{
		"init": 0, "begin": 1, "switch": 1, "end": 0, "list": 0, "show": 1, "diff": 1,
		"status": 0, "history": 0, "depend": 1, "reattribute": 0, "undo": 1, "impact": 1,
		"trust": 0, "redo": 1, "apply": 1, "recover": 0, "gc": 0, "version": 0,
	}[cmd]
	if !ok || len(pos) != want+1 {
		return errors.New(usage)
	}
	if cmd == "version" {
		a.out.Message = "undoanything v0.1.0-alpha.1"
		return nil
	}
	name := ""
	if want == 1 {
		name = pos[1]
		a.out.Target = name
	}
	var err error
	a.r, err = gitx.Open(dir)
	if err != nil {
		return err
	}
	a.db, err = store.Open(a.r.Data, cmd == "init")
	if err != nil {
		return err
	}
	defer a.db.Close()
	a.state, err = a.db.State()
	if err != nil {
		return err
	}
	if a.state.Revision == 0 && cmd != "init" {
		return errors.New("run undoanything init first")
	}
	a.writer.Repo = a.r
	a.writer.RegisterPin = func(kind, id, tree string) error { return a.db.Put(kind, id, tree) }
	journal, err := a.writer.Pending()
	if err != nil {
		return err
	}
	a.out.Pending = journal != nil
	if journal != nil {
		a.out.Checkpoint = journal.Operation.ID
		a.out.Message = "Incomplete transaction: " + journal.Phase + "; use recover --restore."
		if cmd == "status" {
			a.out.Active = a.state.Active
			return nil
		}
		if cmd != "recover" {
			return errors.New("incomplete recovery journal")
		}
	}
	switch cmd {
	case "history", "diff":
		return a.inspect(cmd, name)
	case "list", "show":
		needsSnapshot := false
		for _, f := range a.state.Features {
			if f.Removed() && (cmd == "list" || f.Name == name) {
				needsSnapshot = true
				break
			}
		}
		if !needsSnapshot {
			return a.inspect(cmd, name)
		}
	case "depend":
		return a.depend(name)
	}
	if err := a.r.Preflight(); err != nil {
		return err
	}
	a.cfg, err = sandbox.Load(a.r)
	if err != nil {
		return err
	}
	a.writer.Limit = a.cfg.MaxBytes
	if cmd == "trust" {
		digest := domain.Digest(a.cfg)
		a.out.Message = "Approved this configuration locally. Only run checks on trusted code."
		if a.o.revoke {
			digest = ""
			a.out.Message = "Local approval revoked."
		}
		return a.db.Put("trust", "config", digest)
	}
	var approval string
	if _, err := a.db.Get("trust", "config", &approval); err != nil {
		return err
	}
	a.trusted = approval == domain.Digest(a.cfg)
	if cmd == "recover" {
		return a.recover(journal)
	}
	if cmd == "gc" {
		return a.gc()
	}
	a.head, a.headLog, err = a.r.Head()
	if err != nil {
		return err
	}
	a.tree, a.out.Skipped, err = a.r.Capture(a.cfg.MaxBytes)
	if err != nil {
		return err
	}
	if err := a.refreshStale(); err != nil {
		return err
	}
	switch cmd {
	case "list", "show":
		return a.inspect(cmd, name)
	case "init":
		if a.state.Revision != 0 {
			return errors.New("already initialized")
		}
		a.state.Excluded, err = a.r.Exclusions(a.out.Skipped)
		if err != nil {
			return err
		}
		a.out.Message = "Initialized. Non-ignored untracked files enter local Git objects."
		return a.record(cmd, "", a.tree)
	case "status":
		a.out.Active = a.state.Active
		if a.state.Active == "" {
			a.out.Unowned, err = a.r.Diff(a.state.Last, a.tree)
		}
		return err
	case "reattribute":
		return a.reattribute()
	case "undo", "redo", "impact", "apply":
		return a.rollback(cmd, name)
	default:
		return a.boundary(cmd, name)
	}
}
