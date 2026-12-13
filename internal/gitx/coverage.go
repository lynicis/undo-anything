package gitx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"undoanything/internal/domain"
)

// A file entering coverage is not necessarily newly created. Remember names
// only as digests, collapsing ignored directories, never storing their bytes.
func (r *Repo) Exclusions(skipped []string) (map[string]bool, error) {
	out, err := r.Run(nil, "ls-files", "--others", "--ignored", "--directory", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, p := range skipped {
		m[domain.Digest(p)] = true
	}
	for _, p := range nul(out) {
		m[domain.Digest(p)] = true
	}
	if _, err := os.Lstat(filepath.Join(r.Root, ".undoanythingignore")); err == nil {
		out, err = r.Run(nil, "ls-files", "--cached", "--others", "--ignored", "--directory", "--exclude-from=.undoanythingignore", "-z")
		if err != nil {
			return nil, err
		}
		for _, p := range nul(out) {
			m[domain.Digest(p)] = true
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return m, nil
}

func Excluded(m map[string]bool, p string) bool {
	if len(m) == 0 {
		return false
	}
	for i := range p {
		if p[i] == '/' && m[domain.Digest(p[:i+1])] {
			return true
		}
	}
	return m[domain.Digest(p)]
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
	for _, c := range changes {
		// A policy change can make a partially applied journal impossible to capture.
		if filepath.Base(c.Path) == ".gitattributes" {
			return errors.New("restore Git attribute policy manually")
		}
		if c.New.OID == "" {
			continue
		}
		count++
		ids.WriteString(c.New.OID + "\n")
		if c.Old.OID == "" {
			created[c.Path] = c.New
			paths = append(paths, c.Path)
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
	if len(created) == 0 {
		return nil
	}
	if err := r.checkAttributes(paths); err != nil {
		return err
	}
	// check-ignore rejects literal pathspec magic. The ./ prefix protects leading colons.
	out, err = r.Run([]byte("./"+strings.Join(paths, "\x00./")+"\x00"), "--no-literal-pathspecs", "check-ignore", "-z", "--stdin")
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
