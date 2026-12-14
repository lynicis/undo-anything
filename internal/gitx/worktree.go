package gitx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/lynicis/undoanything/internal/domain"
)

func (r *Repo) Detached(tree string, callback func(string) error) (err error) {
	parent := filepath.Join(r.Data, "sandbox")
	if err := os.Mkdir(parent, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if info, err := os.Lstat(parent); err != nil || !info.IsDir() {
		return errors.New("invalid sandbox directory")
	}
	dir, err := os.MkdirTemp(parent, "check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	oid, err := r.Commit(tree, "")
	if err != nil {
		return err
	}
	if _, err = r.Text("worktree", "add", "--detach", "--no-checkout", "--quiet", dir, oid); err != nil {
		return err
	}
	defer func() { _, cleanup := r.Text("worktree", "remove", "--force", dir); err = errors.Join(err, cleanup) }()
	w := Repo{Root: dir}
	if _, err = w.Text("read-tree", tree); err != nil {
		return err
	}
	entries, err := r.Entries(tree)
	if err != nil {
		return err
	}
	if err = r.materializeEntries(dir, entries); err != nil {
		return err
	}
	return callback(dir)
}

// Proposal checks out only authorized files, without a shared Git directory, refs or index.
func (r *Repo) Proposal(
	tree string, paths []string, limit int64, run func(string) error,
) (string, error) {
	all, err := r.Entries(tree)
	if err != nil {
		return "", err
	}
	entries := make(map[string]domain.Entry, len(paths))
	for _, p := range paths {
		if all[p].OID == "" {
			return "", fmt.Errorf("missing proposal input %q", p)
		}
		entries[p] = all[p]
	}
	dir, err := os.MkdirTemp("", "undoanything-proposal-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := r.materializeEntries(dir, entries); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := run(dir); err != nil {
		return "", err
	}
	return r.captureProposal(root, tree, paths, entries, limit)
}

func (r *Repo) captureProposal(
	root *os.Root, tree string, paths []string, entries map[string]domain.Entry, limit int64,
) (string, error) {
	err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (entries[path].OID == "" || !d.Type().IsRegular()) {
			return fmt.Errorf("unexpected proposal path %q", path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	subset, skipped, err := r.capturePaths(root, paths, nil, limit)
	if err != nil {
		return "", err
	}
	updated, err := r.Entries(subset)
	if err != nil {
		return "", err
	}
	if len(skipped) != 0 || len(updated) != len(entries) {
		return "", errors.New("missing or oversized proposal file")
	}
	return r.Tree(tree, updated)
}

// Avoid checkout's smudge drivers, EOL conversion and post-checkout hooks.
func (r *Repo) materializeEntries(dir string, entries map[string]domain.Entry) error {
	var paths []string
	for p := range entries {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var input bytes.Buffer
	for _, p := range paths {
		fmt.Fprintln(&input, entries[p].OID)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	cmd := r.cmd("cat-file", "--batch")
	cmd.Stdin = &input
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() {
		if cmd.ProcessState == nil {
			// Preserve the materialization error while stopping and reaping Git.
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	stream := bufio.NewReader(pipe)
	for _, path := range paths {
		if err := writeBatchBlob(root, stream, path, entries[path]); err != nil {
			return err
		}
	}
	return cmd.Wait()
}

func writeBatchBlob(root *os.Root, stream *bufio.Reader, path string, entry domain.Entry) error {
	header, err := stream.ReadString('\n')
	if err != nil {
		return err
	}
	var oid string
	var size int64
	if _, err := fmt.Sscanf(header, "%s blob %d", &oid, &size); err != nil || oid != entry.OID || size < 0 {
		return fmt.Errorf("bad Git blob for %q", path)
	}
	if err := root.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if entry.Mode == "100755" {
		mode = 0755
	}
	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.CopyN(f, stream, size)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if eol, err := stream.ReadByte(); err != nil || eol != '\n' {
		return errors.New("invalid Git batch separator")
	}
	return nil
}
