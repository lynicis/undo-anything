// undo-bench replays pinned upstream revisions in disposable detached worktrees.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"undoanything/internal/gitx"
)

type result struct {
	Repo, Rev                                                                                string
	Baseline, Revert, CommittedRevert, Clean, Verified, Oracle, FalseClean, UnnecessaryBlock bool
}

type summary struct {
	Repos, N, Clean, Verified, Checked, FalseClean, Revert, CommittedRevert, UnnecessaryBlock int
}

func (s summary) pass() bool {
	return s.Repos >= 20 && s.Repos <= 25 && (s.Clean-s.Revert)*5 >= s.N && s.Verified > 0 && s.Checked == s.Verified && s.FalseClean == 0
}

func replay(dir, rev, check string) (result, error) {
	row := result{Rev: rev}
	r, err := gitx.Open(dir)
	if err != nil {
		return row, err
	}
	base, err := os.MkdirTemp("", "undo-bench-")
	if err != nil {
		return row, err
	}
	defer os.RemoveAll(base)
	// P -> A -> B. Undo A while preserving the second patch, initially unstaged.
	ids, err := r.Text("rev-parse", rev+"~2^{tree}", rev+"~1^{tree}", rev+"^{tree}", rev+"~1")
	if err != nil {
		return row, err
	}
	oids := strings.Fields(ids)
	p, a, b, first := oids[0], oids[1], oids[2], oids[3]
	patch, err := r.Run(nil, "diff", "--no-ext-diff", "--binary", a, b)
	if err != nil {
		return row, err
	}
	work := func(name, commit string, fn func(*gitx.Repo) error) error {
		d := filepath.Join(base, name)
		if _, err := r.Text("worktree", "add", "--quiet", "--detach", d, commit); err != nil {
			return err
		}
		w, err := gitx.Open(d)
		if err == nil {
			err = fn(w)
		}
		_, cleanup := r.Text("worktree", "remove", "--force", d)
		return errors.Join(err, cleanup)
	}
	test := func(tree string) (bool, error) {
		oid, err := r.Commit(tree, "")
		if err != nil {
			return false, err
		}
		passed := false
		err = work("test", oid, func(w *gitx.Repo) error {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, check)
			cmd.Dir = w.Root
			out, err := cmd.CombinedOutput()
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || ctx.Err() != nil {
					return err
				}
				log.Printf("%s %s: %s", rev, tree, out)
			}
			passed = err == nil
			return nil
		})
		return passed, err
	}
	row.Baseline, err = test(b)
	if err != nil || !row.Baseline {
		return row, err
	}
	for _, dirty := range []bool{true, false} {
		start := rev
		if dirty {
			start = first
		}
		err = work("revert", start, func(w *gitx.Repo) error {
			if dirty {
				if _, err := w.Run(patch, "apply", "--binary"); err != nil {
					return err
				}
			}
			_, err := w.Text("revert", "--no-commit", first)
			if err != nil && !strings.Contains(err.Error(), "conflict") && !strings.Contains(err.Error(), "overwritten") && !strings.Contains(err.Error(), "local changes") && !strings.Contains(err.Error(), "not uptodate") {
				return err
			}
			if dirty {
				row.Revert = err == nil
			} else {
				row.CommittedRevert = err == nil
			}
			return nil
		})
		if err != nil {
			return row, err
		}
	}
	var expected string
	err = work("oracle", rev+"~2", func(w *gitx.Repo) error {
		if _, err := w.Run(patch, "apply", "--cached", "-C1"); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 {
				// The retained change may itself undo part of A.
				if _, err := w.Run(patch, "apply", "--cached", "--check", "--reverse"); err == nil {
					expected = p
				}
				return nil
			}
			return err
		}
		var err error
		expected, err = w.Text("write-tree")
		return err
	})
	if err != nil {
		return row, err
	}
	row.Oracle = expected != ""
	candidate, err := r.Merge(a, b, p)
	if err != nil {
		return row, err
	}
	row.Clean = candidate != ""
	if row.Clean {
		row.Verified, err = test(candidate)
		row.FalseClean = row.Verified && row.Oracle && candidate != expected
	} else if row.Oracle {
		row.UnnecessaryBlock, err = test(expected)
	}
	return row, err
}

func main() {
	dir := flag.String("repos", "", "directory of local clones, named by repository basename")
	check := flag.String("check", "", "absolute path of trusted verification executable (REQUIRED; runs third-party code)")
	flag.Parse()
	if *dir == "" || !filepath.IsAbs(*check) || flag.NArg() != 1 {
		log.Fatal("usage: undo-bench -repos DIR -check /trusted/check corpus.txt")
	}
	f, err := os.Open(flag.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	repos := map[string]bool{}
	var s summary
	enc := json.NewEncoder(os.Stdout)
	for scan.Scan() {
		v := strings.Fields(scan.Text())
		if len(v) != 2 || len(v[1]) != 40 || strings.Trim(v[1], "0123456789abcdef") != "" || !filepath.IsLocal(v[0]) {
			log.Fatal("invalid corpus row")
		}
		r, err := replay(filepath.Join(*dir, filepath.Base(v[0])), v[1], *check)
		if err != nil {
			log.Fatalf("%s: %v", v[0], err)
		}
		r.Repo = v[0]
		if err := enc.Encode(r); err != nil {
			log.Fatal(err)
		}
		if !r.Baseline {
			continue
		}
		repos[r.Repo] = true
		s.N++
		if r.Clean {
			s.Clean++
		}
		if r.Verified {
			s.Verified++
			if r.Oracle {
				s.Checked++
			}
		}
		if r.FalseClean {
			s.FalseClean++
		}
		if r.Revert {
			s.Revert++
		}
		if r.CommittedRevert {
			s.CommittedRevert++
		}
		if r.UnnecessaryBlock {
			s.UnnecessaryBlock++
		}
	}
	if err := scan.Err(); err != nil {
		log.Fatal(err)
	}
	s.Repos = len(repos)
	fmt.Fprintf(os.Stderr, "%+v gate=%t\n", s, s.pass())
	if !s.pass() {
		os.Exit(1)
	}
}
