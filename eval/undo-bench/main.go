// undo-bench replays pinned upstream revisions in disposable detached worktrees.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	json "github.com/bytedance/sonic"

	"github.com/lynicis/undoanything/internal/gitx"
)

type result struct {
	Repo, Rev                                                                                string
	Baseline, Revert, CommittedRevert, Clean, Verified, Oracle, FalseClean, UnnecessaryBlock bool
}

type summary struct {
	Repos, N, Clean, Verified, Checked, FalseClean, Revert, CommittedRevert, UnnecessaryBlock int
}

func (s summary) pass() bool {
	return s.Repos >= 20 && s.Repos <= 25 && (s.Clean-s.Revert)*5 >= s.N &&
		s.Verified > 0 && s.Checked == s.Verified && s.FalseClean == 0
}

type replayCase struct {
	repo             *gitx.Repo
	base, rev, check string
}

func replay(dir, rev, check string) (result, error) {
	row := result{Rev: rev}
	repo, err := gitx.Open(dir)
	if err != nil {
		return row, err
	}
	base, err := os.MkdirTemp("", "undo-bench-")
	if err != nil {
		return row, err
	}
	defer os.RemoveAll(base)
	// P -> A -> B. Undo A while preserving the second patch, initially unstaged.
	ids, err := repo.Text("rev-parse", rev+"~2^{tree}", rev+"~1^{tree}", rev+"^{tree}", rev+"~1")
	if err != nil {
		return row, err
	}
	oids := strings.Fields(ids)
	parentTree, firstTree, headTree, first := oids[0], oids[1], oids[2], oids[3]
	patch, err := repo.Run(nil, "diff", "--no-ext-diff", "--binary", firstTree, headTree)
	if err != nil {
		return row, err
	}
	trial := replayCase{repo: repo, base: base, rev: rev, check: check}
	row.Baseline, err = trial.test(headTree)
	if err != nil || !row.Baseline {
		return row, err
	}
	row.Revert, err = trial.revert(first, patch, true)
	if err != nil {
		return row, err
	}
	row.CommittedRevert, err = trial.revert(first, patch, false)
	if err != nil {
		return row, err
	}
	err = trial.compare(&row, parentTree, firstTree, headTree, patch)
	return row, err
}

func (trial replayCase) work(name, commit string, run func(*gitx.Repo) error) error {
	dir := filepath.Join(trial.base, name)
	if _, err := trial.repo.Text("worktree", "add", "--quiet", "--detach", dir, commit); err != nil {
		return err
	}
	worktree, err := gitx.Open(dir)
	if err == nil {
		err = run(worktree)
	}
	_, cleanup := trial.repo.Text("worktree", "remove", "--force", dir)
	return errors.Join(err, cleanup)
}

func (trial replayCase) test(tree string) (bool, error) {
	oid, err := trial.repo.Commit(tree, "")
	if err != nil {
		return false, err
	}
	passed := false
	err = trial.work("test", oid, func(worktree *gitx.Repo) error {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		// #nosec G204 -- Operator-supplied absolute path to a trusted check.
		cmd := exec.CommandContext(ctx, trial.check)
		cmd.Dir = worktree.Root
		out, err := cmd.CombinedOutput()
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || ctx.Err() != nil {
				return err
			}
			log.Printf("%s %s: %s", trial.rev, tree, out)
		}
		passed = err == nil
		return nil
	})
	return passed, err
}

func (trial replayCase) revert(first string, patch []byte, dirty bool) (bool, error) {
	start := trial.rev
	if dirty {
		start = first
	}
	passed := false
	err := trial.work("revert", start, func(worktree *gitx.Repo) error {
		if dirty {
			if _, err := worktree.Run(patch, "apply", "--binary"); err != nil {
				return err
			}
		}
		_, err := worktree.Text("revert", "--no-commit", first)
		if err != nil {
			message := err.Error()
			if !strings.Contains(message, "conflict") && !strings.Contains(message, "overwritten") &&
				!strings.Contains(message, "local changes") && !strings.Contains(message, "not uptodate") {
				return err
			}
		}
		passed = err == nil
		return nil
	})
	return passed, err
}

func (trial replayCase) oracle(parentTree string, patch []byte) (string, error) {
	var expected string
	err := trial.work("oracle", trial.rev+"~2", func(worktree *gitx.Repo) error {
		if _, err := worktree.Run(patch, "apply", "--cached", "-C1"); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 {
				// The retained change may itself undo part of A.
				if _, err := worktree.Run(patch, "apply", "--cached", "--check", "--reverse"); err == nil {
					expected = parentTree
				}
				return nil
			}
			return err
		}
		var err error
		expected, err = worktree.Text("write-tree")
		return err
	})
	return expected, err
}

func (trial replayCase) compare(row *result, parentTree, firstTree, headTree string, patch []byte) error {
	expected, err := trial.oracle(parentTree, patch)
	if err != nil {
		return err
	}
	row.Oracle = expected != ""
	candidate, err := trial.repo.Merge(firstTree, headTree, parentTree)
	if err != nil {
		return err
	}
	row.Clean = candidate != ""
	if row.Clean {
		row.Verified, err = trial.test(candidate)
		row.FalseClean = row.Verified && row.Oracle && candidate != expected
	} else if row.Oracle {
		row.UnnecessaryBlock, err = trial.test(expected)
	}
	return err
}

func main() {
	dir := flag.String("repos", "", "directory of local clones, named by repository basename")
	check := flag.String("check", "", "absolute path of trusted verification executable (REQUIRED; runs third-party code)")
	flag.Parse()
	if *dir == "" || !filepath.IsAbs(*check) || flag.NArg() != 1 {
		log.Fatal("usage: undo-bench -repos DIR -check /trusted/check corpus.txt")
	}
	totals, err := runCorpus(*dir, *check, flag.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(os.Stderr, "%+v gate=%t\n", totals, totals.pass())
	if !totals.pass() {
		os.Exit(1)
	}
}

func runCorpus(dir, check, corpus string) (summary, error) {
	var totals summary
	file, err := os.Open(corpus) // #nosec G304 -- The corpus is a local input file explicitly selected by the operator.
	if err != nil {
		return totals, err
	}
	defer file.Close()
	scan := bufio.NewScanner(file)
	repos := map[string]bool{}
	enc := json.ConfigFastest.NewEncoder(os.Stdout)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) != 2 || len(fields[1]) != 40 ||
			strings.Trim(fields[1], "0123456789abcdef") != "" || !filepath.IsLocal(fields[0]) {
			return totals, errors.New("invalid corpus row")
		}
		row, err := replay(filepath.Join(dir, filepath.Base(fields[0])), fields[1], check)
		if err != nil {
			return totals, fmt.Errorf("%s: %w", fields[0], err)
		}
		row.Repo = fields[0]
		if err := enc.Encode(row); err != nil {
			return totals, err
		}
		if row.Baseline {
			repos[row.Repo] = true
			totals.add(row)
		}
	}
	totals.Repos = len(repos)
	return totals, scan.Err()
}

func (s *summary) add(row result) {
	s.N++
	if row.Clean {
		s.Clean++
	}
	if row.Verified {
		s.Verified++
		if row.Oracle {
			s.Checked++
		}
	}
	if row.FalseClean {
		s.FalseClean++
	}
	if row.Revert {
		s.Revert++
	}
	if row.CommittedRevert {
		s.CommittedRevert++
	}
	if row.UnnecessaryBlock {
		s.UnnecessaryBlock++
	}
}
