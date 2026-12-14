// Package gitx is the only Git subprocess boundary in the application.
package gitx

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Repo struct{ Root, GitDir, Data string }

func Open(dir string) (*Repo, error) {
	repo := &Repo{Root: dir}
	version, err := repo.Text("--version")
	if err != nil {
		return nil, err
	}
	var major, minor int
	if _, err := fmt.Sscanf(version, "git version %d.%d", &major, &minor); err != nil ||
		major < 2 || major == 2 && minor < 38 {
		return nil, fmt.Errorf("Git >= 2.38 required; got %q", version)
	}
	root, err := repo.Text("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	repo.Root = root
	repo.GitDir, err = repo.Text("rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	repo.Data = filepath.Join(repo.GitDir, "undoanything")
	return repo, nil
}

func (r *Repo) cmd(args ...string) *exec.Cmd {
	// #nosec G204 -- Callers build Git argv explicitly; no shell interprets it.
	command := exec.Command("git", append([]string{
		"--no-replace-objects", "--literal-pathspecs",
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "gc.auto=0",
		"-c", "commit.gpgSign=false", "-c", "merge.renormalize=false", "-c", "submodule.recurse=false",
	}, args...)...)
	command.Dir = r.Root
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "GIT_") {
			command.Env = append(command.Env, env)
		}
	}
	command.Env = append(command.Env, "LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0",
		"GIT_AUTHOR_NAME=UndoAnything", "GIT_COMMITTER_NAME=UndoAnything",
		"GIT_AUTHOR_EMAIL=local@invalid", "GIT_COMMITTER_EMAIL=local@invalid",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
	return command
}

func run(c *exec.Cmd, input []byte) ([]byte, error) {
	c.Stdin = bytes.NewReader(input)
	out, err := c.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("git: %w: %s", err, bytes.TrimSpace(exit.Stderr))
	}
	return out, err
}
func (r *Repo) Run(input []byte, args ...string) ([]byte, error) { return run(r.cmd(args...), input) }
func (r *Repo) Text(args ...string) (string, error) {
	out, err := r.Run(nil, args...)
	return strings.TrimSuffix(string(out), "\n"), err
}
func exited(err error, n int) bool {
	var e *exec.ExitError
	return errors.As(err, &e) && e.ExitCode() == n
}

// Commit creates an unreachable plumbing object, never advancing a branch.
func (r *Repo) Commit(tree, parent string) (string, error) {
	args := []string{"commit-tree", tree, "-m", "UndoAnything"}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return r.Text(args...)
}

// Merge returns an empty tree ID on conflicts. Synthetic siblings supply an
// explicit base even on Git 2.38, which lacks --merge-base.
func (r *Repo) Merge(base, ours, theirs string) (string, error) {
	if ours == base {
		return theirs, nil
	}
	if theirs == base || ours == theirs {
		return ours, nil
	}
	baseCommit, err := r.Commit(base, "")
	if err != nil {
		return "", err
	}
	oursCommit, err := r.Commit(ours, baseCommit)
	if err != nil {
		return "", err
	}
	z, err := r.Commit(theirs, baseCommit)
	if err != nil {
		return "", err
	}
	out, err := r.Text("-c", "merge.renames=false", "merge-tree", "--write-tree", oursCommit, z)
	if exited(err, 1) {
		return "", nil
	}
	return out, err
}
