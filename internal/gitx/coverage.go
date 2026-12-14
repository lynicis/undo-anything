package gitx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lynicis/undoanything/internal/domain"
)

// A file entering coverage is not necessarily newly created. Remember names
// only as digests, collapsing ignored directories, never storing their bytes.
func (r *Repo) Exclusions(skipped []string) (map[string]bool, error) {
	out, err := r.Run(nil, "ls-files", "--others", "--ignored", "--directory", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	excluded := map[string]bool{}
	for _, p := range skipped {
		excluded[domain.Digest(p)] = true
	}
	for _, p := range nul(out) {
		excluded[domain.Digest(p)] = true
	}
	if _, err := os.Lstat(filepath.Join(r.Root, ".undoanythingignore")); err == nil {
		out, err = r.Run(nil, "ls-files", "--cached", "--others", "--ignored", "--directory",
			"--exclude-from=.undoanythingignore", "-z")
		if err != nil {
			return nil, err
		}
		for _, p := range nul(out) {
			excluded[domain.Digest(p)] = true
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return excluded, nil
}

func Excluded(excluded map[string]bool, path string) bool {
	if len(excluded) == 0 {
		return false
	}
	for i := range path {
		if path[i] == '/' && excluded[domain.Digest(path[:i+1])] {
			return true
		}
	}
	return excluded[domain.Digest(path)]
}

func (r *Repo) checkAttributes(files []string) error {
	if len(files) == 0 {
		return nil
	}
	attrs, err := r.Run([]byte(strings.Join(files, "\x00")+"\x00"), "check-attr", "-z", "--stdin", "filter", "merge")
	if err != nil {
		return err
	}
	fields := nul(attrs)
	if len(fields) != 6*len(files) {
		return errors.New("invalid Git attribute response")
	}
	for i := 0; i < len(fields); i += 3 {
		if fields[i+1] == "filter" && fields[i+2] == "lfs" || fields[i+1] == "merge" && fields[i+2] == "union" {
			return fmt.Errorf("unsupported Git attribute %s=%s: %q", fields[i+1], fields[i+2], fields[i])
		}
	}
	return nil
}

// CheckCoverage rejects an output that a subsequent capture could not see.
func (r *Repo) CheckCoverage(changes []domain.Change, limit int64) error {
	var ids strings.Builder
	var paths []string
	created := map[string]domain.Entry{}
	count := 0
	for _, change := range changes {
		// A policy change can make a partially applied journal impossible to capture.
		if filepath.Base(change.Path) == ".gitattributes" {
			return errors.New("restore Git attribute policy manually")
		}
		if change.New.OID == "" {
			continue
		}
		count++
		ids.WriteString(change.New.OID + "\n")
		if change.Old.OID == "" {
			created[change.Path] = change.New
			paths = append(paths, change.Path)
		}
	}
	if count == 0 {
		return nil
	}
	out, err := r.Run([]byte(ids.String()), "cat-file", "--batch-check=%(objectsize)")
	if err != nil {
		return err
	}
	sizes := strings.Fields(string(out))
	if len(sizes) != count {
		return errors.New("invalid candidate blob sizes")
	}
	for _, size := range sizes {
		n, err := strconv.ParseInt(size, 10, 64)
		if err != nil || n > limit {
			return errors.New("candidate file exceeds size cap")
		}
	}
	return r.checkCreatedCoverage(paths, created)
}

func (r *Repo) checkCreatedCoverage(paths []string, created map[string]domain.Entry) error {
	if len(created) == 0 {
		return nil
	}
	if err := r.checkAttributes(paths); err != nil {
		return err
	}
	// check-ignore rejects literal pathspec magic. The ./ prefix protects leading colons.
	input := []byte("./" + strings.Join(paths, "\x00./") + "\x00")
	out, err := r.Run(input, "--no-literal-pathspecs", "check-ignore", "-z", "--stdin")
	if err != nil && !exited(err, 1) {
		return err
	}
	if len(out) > 0 {
		return fmt.Errorf("candidate path ignored: %q", nul(out)[0])
	}
	if _, err := os.Lstat(filepath.Join(r.Root, ".undoanythingignore")); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	ignored, err := r.shadow("", created, "ls-files", "--cached", "--ignored", "--exclude-from=.undoanythingignore", "-z")
	if err != nil {
		return err
	}
	if ignored != "" {
		return errors.New("candidate path excluded by .undoanythingignore")
	}
	return nil
}
