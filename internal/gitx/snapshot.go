package gitx

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"undoanything/internal/domain"
)

var ErrType = errors.New("unsupported file type or symlink")

func ValidPath(p string) bool {
	if !utf8.ValidString(p) || !filepath.IsLocal(p) || p == "." || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
		return false
	}
	for _, s := range strings.Split(p, "/") {
		if strings.EqualFold(s, ".git") {
			return false
		}
	}
	return true
}

func (r *Repo) Preflight() error {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer", "index.lock"} {
		_, err := os.Lstat(filepath.Join(r.GitDir, name))
		if err == nil {
			return fmt.Errorf("active Git state: %s", name)
		}
		if !os.IsNotExist(err) {
			return err
		}
	}
	cfg, err := r.Text("config", "--get-regexp", `^(core\.sparsecheckout|merge\..*\.driver|merge\.default|extensions\.partialclone|remote\..*\.promisor)$`)
	if err != nil && !exited(err, 1) {
		return err
	}
	for _, s := range strings.Split(cfg, "\n") {
		if s != "" && s != "core.sparsecheckout false" {
			return fmt.Errorf("unsupported Git configuration: %s", strings.SplitN(s, " ", 2)[0])
		}
	}
	stages, err := r.Run(nil, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	for _, line := range nul(stages) {
		meta, _, _ := strings.Cut(line, "\t")
		if !strings.HasSuffix(meta, " 0") {
			return errors.New("unmerged index")
		}
		if strings.HasPrefix(meta, "160000 ") {
			return errors.New("submodules are unsupported")
		}
	}
	return nil
}

func (r *Repo) Head() (string, int64, error) {
	h, err := r.Text("rev-parse", "--verify", "--quiet", "HEAD")
	if exited(err, 1) {
		h, err = "", nil
	}
	if err != nil {
		return "", 0, err
	}
	// Detect a checkout away and back when Git maintains a file-based HEAD reflog.
	fi, err := os.Lstat(filepath.Join(r.GitDir, "logs", "HEAD"))
	if os.IsNotExist(err) {
		return h, 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	return h, fi.Size(), nil
}
func (r *Repo) Staged() ([]string, error) {
	out, err := r.Run(nil, "diff", "--cached", "--no-renames", "--no-ext-diff", "--no-textconv", "--name-only", "-z", "--")
	return nul(out), err
}
func nul(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

// FileInfo rejects symlinks in every component, not only the final name.
func FileInfo(root *os.Root, p string) (os.FileInfo, error) {
	if !ValidPath(p) {
		return nil, fmt.Errorf("invalid path %q", p)
	}
	for i := range p {
		if p[i] == '/' {
			fi, err := root.Lstat(p[:i])
			if err != nil {
				return nil, err
			}
			if !fi.IsDir() {
				return nil, fmt.Errorf("%w: %q", ErrType, p[:i])
			}
		}
	}
	fi, err := root.Lstat(p)
	if err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q", ErrType, p)
	}
	return fi, err
}
func Mode(info os.FileInfo) string {
	if info.Mode()&0100 != 0 {
		return "100755"
	}
	return "100644"
}

func (r *Repo) Capture(limit int64) (string, []string, error) {
	root, err := os.OpenRoot(r.Root)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	args := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard"}
	exclude := map[string]bool{".undoanything/config.toml": true}
	const ignore = ".undoanythingignore"
	if _, err := FileInfo(root, ignore); err == nil {
		args = append(args, "--exclude-from="+ignore)
		out, err := r.Run(nil, "ls-files", "--cached", "--ignored", "-z", "--exclude-from="+ignore)
		if err != nil {
			return "", nil, err
		}
		for _, p := range nul(out) {
			exclude[p] = true
		}
	} else if !os.IsNotExist(err) {
		return "", nil, err
	}
	out, err := r.Run(nil, args...)
	if err != nil {
		return "", nil, err
	}
	paths := nul(out)
	slices.Sort(paths)
	entries := map[string]domain.Entry{}
	var skipped, files []string
	var infos []os.FileInfo
	for _, p := range slices.Compact(paths) {
		if exclude[p] {
			continue
		}
		info, err := FileInfo(root, p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if info.Size() > limit {
			skipped = append(skipped, p)
			continue
		}
		files = append(files, p)
		infos = append(infos, info)
		entries[p] = domain.Entry{Mode: Mode(info)}
	}
	if err := r.checkAttributes(files); err != nil {
		return "", nil, err
	}
	for len(files) > 0 {
		n := min(192, len(files))
		oids, err := r.hashBatch(root, files[:n], infos[:n])
		if err != nil {
			return "", nil, err
		}
		if len(oids) != n {
			return "", nil, errors.New("Git hash count mismatch")
		}
		for i, oid := range oids {
			p := files[i]
			e := entries[p]
			e.OID = oid
			entries[p] = e
		}
		files = files[n:]
		infos = infos[n:]
	}
	tree, err := r.Tree("", entries)
	return tree, skipped, err
}

// An editor can replace a path after Lstat. Pass checked descriptors rather
// than asking Git to reopen worktree names; never invoke clean filters.
func (r *Repo) hashBatch(root *os.Root, paths []string, infos []os.FileInfo) ([]string, error) {
	cmd := r.cmd("hash-object", "-w", "--no-filters", "--")
	defer func() {
		for _, f := range cmd.ExtraFiles {
			f.Close()
		}
	}()
	for i, p := range paths {
		f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return nil, err
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || !os.SameFile(info, infos[i]) || info.Size() != infos[i].Size() || info.Mode() != infos[i].Mode() {
			return nil, fmt.Errorf("file changed during capture: %q", p)
		}
		cmd.Args = append(cmd.Args, fmt.Sprintf("/dev/fd/%d", 3+i))
	}
	data, err := run(cmd, nil)
	return strings.Fields(string(data)), err
}

func (r *Repo) Tree(base string, entries map[string]domain.Entry) (string, error) {
	return r.shadow(base, entries, "write-tree")
}

func (r *Repo) shadow(base string, entries map[string]domain.Entry, query ...string) (string, error) {
	dir, err := os.MkdirTemp(r.GitDir, "undo-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	index := func(input []byte, args ...string) (string, error) {
		c := r.cmd(args...)
		c.Env = append(c.Env, "GIT_INDEX_FILE="+filepath.Join(dir, "index"))
		out, err := run(c, input)
		return strings.TrimSpace(string(out)), err
	}
	if base != "" {
		if _, err := index(nil, "read-tree", base); err != nil {
			return "", err
		}
	}
	var buf bytes.Buffer
	var paths []string
	for p := range entries {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		if !ValidPath(p) {
			return "", fmt.Errorf("invalid path %q", p)
		}
		e := entries[p]
		if e.OID == "" {
			e = domain.Entry{Mode: "0", OID: strings.Repeat("0", len(base))}
		}
		fmt.Fprintf(&buf, "%s %s\t%s\x00", e.Mode, e.OID, p)
	}
	if _, err := index(buf.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	return index(nil, query...)
}

func (r *Repo) Entries(tree string) (map[string]domain.Entry, error) {
	out, err := r.Run(nil, "ls-tree", "-rz", tree)
	if err != nil {
		return nil, err
	}
	m := map[string]domain.Entry{}
	for _, line := range nul(out) {
		header, p, _ := strings.Cut(line, "\t")
		v := strings.Fields(header)
		if !ValidPath(p) || len(v) != 3 || v[1] != "blob" || v[0] != "100644" && v[0] != "100755" {
			return nil, fmt.Errorf("unsupported Git entry %q", line)
		}
		m[p] = domain.Entry{Mode: v[0], OID: v[2]}
	}
	return m, nil
}
func (r *Repo) Blob(id string) ([]byte, error) { return r.Run(nil, "cat-file", "blob", id) }
func (r *Repo) Store(data []byte) (string, error) {
	out, err := r.Run(data, "hash-object", "-w", "--stdin")
	return strings.TrimSpace(string(out)), err
}
func (r *Repo) Scope() string {
	if filepath.Base(filepath.Dir(r.GitDir)) == "worktrees" {
		return domain.Digest(filepath.Base(r.GitDir))[:12] + "-"
	}
	return ""
}
func (r *Repo) Ref(kind, id string) string {
	if kind == "snap" {
		id = r.Scope() + id
	}
	return "refs/undoanything/" + kind + "/" + id
}
func (r *Repo) Pin(kind, id, tree string) error {
	_, err := r.Text("update-ref", "--no-deref", r.Ref(kind, id), tree)
	return err
}
