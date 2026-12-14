package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	json "github.com/bytedance/sonic"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
	"github.com/lynicis/undoanything/internal/sandbox"
	"github.com/lynicis/undoanything/internal/store"
	"github.com/lynicis/undoanything/internal/tx"
	"golang.org/x/sys/unix"
)

const usage = `undoanything — selective rollback for Git worktrees
  init | begin NAME [--label TEXT] | switch NAME | end | status
  list | show NAME | diff NAME | history | depend NAME --on NAME
  impact NAME | undo NAME | redo NAME | apply PLAN_ID
    [--dry-run] [--cascade] [--confirm-tainted] [--confirm-structural]
    [--export-conflict-bundle] [--force]
  undo NAME --destructive    No redo or completed recovery checkpoint
  redo NAME --destructive    Overwrite supported conflicting edits
  trust [--revoke] | recover [--status | --restore] | gc [--dry-run]
  hook begin NAME | hook switch NAME | hook end
  reattribute --to NAME [--from SEQ|NAME] [--path FILE] [--hunk N | --all | -p]
Use --json for machine-readable output.`

const (
	cmdApply       = "apply"
	cmdBegin       = "begin"
	cmdDepend      = "depend"
	cmdDiff        = "diff"
	cmdEnd         = "end"
	cmdHistory     = "history"
	cmdImpact      = "impact"
	cmdInit        = "init"
	cmdList        = "list"
	cmdReattribute = "reattribute"
	cmdRecover     = "recover"
	cmdRedo        = "redo"
	cmdShow        = "show"
	cmdStatus      = "status"
	cmdSwitch      = "switch"
	cmdTrust       = "trust"
	cmdUndo        = "undo"
	cmdVersion     = "version"

	executionInterrupted = "INTERRUPTED"
)

type options struct {
	force, export, restore, status, revoke, destructive bool
	json, all, pick                                     bool
	label, from, to, path, on                           string
	hunk                                                int
	dry, cascade, confirmTainted, confirmStructural     bool
}

func parse(args []string) (options, []string, error) {
	var opts options
	var pos []string
	flags := flag.NewFlagSet("undoanything", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&opts.json, "json", false, "")
	flags.BoolVar(&opts.all, "all", false, "")
	flags.BoolVar(&opts.pick, "p", false, "")
	flags.BoolVar(&opts.dry, "dry-run", false, "")
	flags.BoolVar(&opts.force, "force", false, "")
	flags.BoolVar(&opts.destructive, "destructive", false, "")
	flags.BoolVar(&opts.export, "export-conflict-bundle", false, "")
	flags.BoolVar(&opts.restore, "restore", false, "")
	flags.BoolVar(&opts.status, "status", false, "")
	flags.BoolVar(&opts.revoke, "revoke", false, "")
	flags.BoolVar(&opts.cascade, "cascade", false, "")
	flags.BoolVar(&opts.confirmTainted, "confirm-tainted", false, "")
	flags.BoolVar(&opts.confirmStructural, "confirm-structural", false, "")
	flags.IntVar(&opts.hunk, "hunk", 0, "")
	flags.StringVar(&opts.from, "from", domain.Unowned, "")
	flags.StringVar(&opts.to, "to", "", "")
	flags.StringVar(&opts.on, "on", "", "")
	flags.StringVar(&opts.path, "path", "", "")
	flags.StringVar(&opts.label, "label", "", "")
	for len(args) > 0 {
		if strings.HasPrefix(args[0], "-") && args[0] != "-" {
			if err := flags.Parse(args); err != nil {
				return opts, nil, err
			}
			args = flags.Args()
		} else {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	if len(pos) > 0 {
		allowed := map[string]string{
			cmdBegin: "label", cmdSwitch: "label", cmdDepend: "on", cmdReattribute: "to from path all p hunk",
			cmdTrust: "revoke", cmdRecover: "status restore", "gc": "dry-run",
			cmdUndo:  "dry-run force destructive cascade confirm-tainted confirm-structural export-conflict-bundle",
			cmdRedo:  "dry-run force destructive export-conflict-bundle",
			cmdApply: "dry-run force export-conflict-bundle",
		}
		var err error
		flags.Visit(func(f *flag.Flag) {
			if f.Name != "json" && !slices.Contains(strings.Fields(allowed[pos[0]]), f.Name) {
				err = fmt.Errorf("--%s is not valid for %s", f.Name, pos[0])
			}
		})
		if err != nil {
			return opts, nil, err
		}
	}
	return opts, pos, nil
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
	r           *gitx.Repo
	db          *store.Store
	state       domain.State
	o           options
	out         *response
	in          io.Reader
	prompt      io.Writer
	interactive bool
	cfg         sandbox.Config
	trusted     bool
	writer      tx.Writer
	tree, head  string
	headLog     int64
}

func terminal(f *os.File) bool {
	_, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	return err == nil
}

func main() {
	cli := app{interactive: terminal(os.Stdin) && terminal(os.Stdout) && terminal(os.Stderr)}
	os.Exit(cli.run(".", os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
func (a app) run(dir string, args []string, input io.Reader, out, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "hook" {
		return hook(dir, args[1:], out)
	}
	if len(args) == 0 || slices.Contains(args, "--help") || args[0] == "help" {
		fmt.Fprintln(out, usage)
		return 0
	}
	if args[0] == "--version" {
		args[0] = cmdVersion
	}
	opts, pos, err := parse(args)
	opts.json = opts.json || slices.Contains(args, "--json")
	result := response{Plan: domain.Plan{Tier: domain.Unverified}}
	a.o, a.out, a.in, a.prompt = opts, &result, input, stderr
	if err == nil {
		err = a.execute(dir, pos)
	}
	if err != nil {
		result.setError(err)
	}
	return result.write(out, stderr, opts.json)
}
func (v *response) setError(err error) {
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
		v.Execution = executionInterrupted
		v.Message = "Files may have changed. Stop and inspect recover --status before continuing."
		v.Conflicts = append(v.Conflicts, domain.Conflict{Code: code, Detail: err.Error()})
	} else {
		v.Block(code, "", err.Error())
	}
}
func (v response) write(out, stderr io.Writer, jsonOutput bool) int {
	if jsonOutput {
		if err := json.ConfigFastest.NewEncoder(out).Encode(v); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	} else {
		v.print(out)
	}
	if v.Execution == executionInterrupted {
		return 3
	}
	if v.Tier == domain.Blocked || v.Tier == domain.Failed && !v.Forced {
		return 2
	}
	return 0
}
func (v response) printSummary(line func(string, ...any)) {
	if v.Execution == executionInterrupted {
		line("INTERRUPTED %s %s (plan tier: %s)", v.Kind, v.Target, v.Tier)
	} else {
		line("%s %s %s", v.Tier, v.Kind, v.Target)
	}
	if v.Message != "" {
		line("%s", v.Message)
	}
	if v.Kind == cmdStatus || v.Kind == cmdRecover {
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
}
func (v response) print(out io.Writer) {
	line := func(f string, args ...any) { fmt.Fprintf(out, f+"\n", args...) }
	v.printSummary(line)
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
		before := op.Before
		if op.Irreversible {
			before = "(irreversible)"
		}
		line("%s %s %s %s %s -> %s forced=%t", op.ID, op.Kind, op.Feature, op.Tier, before, op.After, op.Forced)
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
	v.printPlanDetails(line)
}
func (v response) printPlanDetails(line func(string, ...any)) {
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
		cmdInit: 0, cmdBegin: 1, cmdSwitch: 1, cmdEnd: 0, cmdList: 0, cmdShow: 1, cmdDiff: 1,
		cmdStatus: 0, cmdHistory: 0, cmdDepend: 1, cmdReattribute: 0, cmdUndo: 1, cmdImpact: 1,
		cmdTrust: 0, cmdRedo: 1, cmdApply: 1, cmdRecover: 0, "gc": 0, cmdVersion: 0,
	}[cmd]
	if !ok || len(pos) != want+1 {
		return errors.New(usage)
	}
	if cmd == cmdVersion {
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
	a.db, err = store.Open(a.r.Data, cmd == cmdInit)
	if err != nil {
		return err
	}
	defer func() {
		if err := a.db.Close(); err != nil {
			a.out.Notices = append(a.out.Notices, fmt.Sprintf("closing repository metadata: %v", err))
		}
	}()
	return a.executeRepo(cmd, name)
}

func (a *app) executeRepo(cmd, name string) error {
	var err error
	a.state, err = a.db.State()
	if err != nil {
		return err
	}
	if a.state.Revision == 0 && cmd != cmdInit {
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
		if cmd == cmdStatus {
			a.out.Active = a.state.Active
			return nil
		}
		if cmd != cmdRecover {
			return errors.New("incomplete recovery journal")
		}
	}
	return a.executeAfterJournal(cmd, name, journal)
}

func (a *app) executeAfterJournal(cmd, name string, journal *tx.Journal) error {
	switch cmd {
	case cmdHistory, cmdDiff:
		return a.inspect(cmd, name)
	case cmdList, cmdShow:
		needsSnapshot := false
		for _, f := range a.state.Features {
			if f.HasUndo() && (cmd == cmdList || f.Name == name) {
				needsSnapshot = true
				break
			}
		}
		if !needsSnapshot {
			return a.inspect(cmd, name)
		}
	case cmdDepend:
		return a.depend(name)
	}
	if err := a.r.Preflight(); err != nil {
		return err
	}
	var err error
	a.cfg, err = sandbox.Load(a.r)
	if err != nil {
		return err
	}
	a.writer.Limit = a.cfg.MaxBytes
	return a.executeConfigured(cmd, name, journal)
}

func (a *app) executeConfigured(cmd, name string, journal *tx.Journal) error {
	if cmd == cmdTrust {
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
	if cmd == cmdRecover {
		return a.recover(journal)
	}
	if cmd == "gc" {
		return a.gc()
	}
	var err error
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
	return a.executeCaptured(cmd, name)
}

func (a *app) executeCaptured(cmd, name string) error {
	var err error
	switch cmd {
	case cmdList, cmdShow:
		return a.inspect(cmd, name)
	case cmdInit:
		if a.state.Revision != 0 {
			return errors.New("already initialized")
		}
		a.state.Excluded, err = a.r.Exclusions(a.out.Skipped)
		if err != nil {
			return err
		}
		a.out.Message = "Initialized. Non-ignored untracked files enter local Git objects."
		return a.record(cmd, "", a.tree)
	case cmdStatus:
		a.out.Active = a.state.Active
		if a.state.Active == "" {
			a.out.Unowned, err = a.r.Diff(a.state.Last, a.tree)
		}
		return err
	case cmdReattribute:
		return a.reattribute()
	case cmdUndo, cmdRedo, cmdImpact, cmdApply:
		return a.rollback(cmd, name)
	default:
		return a.boundary(cmd, name)
	}
}
