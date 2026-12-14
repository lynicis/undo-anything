package gitx

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lynicis/undoanything/internal/domain"
)

var hunkRE = regexp.MustCompile(`(?m)^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

func interval(start, count []byte) domain.Range {
	line, _ := strconv.Atoi(string(start))
	length := 1
	if len(count) > 0 {
		length, _ = strconv.Atoi(string(count))
	}
	if length != 0 {
		line--
	}
	return domain.Range{Start: line, Count: length}
}
func entry(mode, oid string) domain.Entry {
	if mode == "000000" {
		return domain.Entry{}
	}
	return domain.Entry{Mode: mode, OID: oid}
}

func (r *Repo) Diff(pre, post string) ([]domain.Change, error) {
	if pre == post {
		return nil, nil
	}
	data, err := r.Run(nil, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames",
		"--raw", "--no-abbrev", "-z", "-p", "-U0", "--inter-hunk-context=0", "--diff-algorithm=myers",
		"--no-indent-heuristic", pre, post, "--")
	if err != nil || len(data) == 0 {
		return nil, err
	}
	changes, created, deleted, err := parseDiff(data)
	if err != nil {
		return nil, err
	}
	if created && deleted {
		if err := r.addRenames(pre, post, changes); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(changes, func(a, b domain.Change) int { return strings.Compare(a.Path, b.Path) })
	return changes, nil
}

func parseDiff(data []byte) ([]domain.Change, bool, bool, error) {
	raw, patch, ok := bytes.Cut(data, []byte{0, 0})
	if !ok {
		return nil, false, false, errors.New("missing Git patch data")
	}
	parts := nul(raw)
	blocks := bytes.Split(patch, []byte("\ndiff --git "))
	if len(blocks)*2 != len(parts) {
		return nil, false, false, errors.New("Git diff record count mismatch")
	}
	var changes []domain.Change
	created, deleted := false, false
	for i, block := range blocks {
		v := strings.Fields(strings.TrimPrefix(parts[i*2], ":"))
		path := parts[i*2+1]
		if len(v) != 5 || !ValidPath(path) {
			return nil, false, false, fmt.Errorf("invalid Git change %q", path)
		}
		change := domain.Change{Path: path, Old: entry(v[0], v[2]), New: entry(v[1], v[3])}
		for _, m := range hunkRE.FindAllSubmatch(block, -1) {
			change.Hunks = append(change.Hunks, domain.Hunk{Old: interval(m[1], m[2]), New: interval(m[3], m[4])})
		}
		change.Binary = bytes.Contains(block, []byte("\nBinary files "))
		change.Risk = domain.Risk(path, block)
		created = created || change.Old.OID == ""
		deleted = deleted || change.New.OID == ""
		changes = append(changes, change)
	}
	return changes, created, deleted, nil
}

func (r *Repo) addRenames(pre, post string, changes []domain.Change) error {
	out, err := r.Run(nil, "diff", "--no-ext-diff", "--no-textconv",
		"-M", "--name-status", "-z", "--diff-filter=R", pre, post, "--")
	if err != nil {
		return err
	}
	names := nul(out)
	pairs := map[string]string{}
	for len(names) >= 3 {
		pairs[names[1]] = names[2]
		pairs[names[2]] = names[1]
		names = names[3:]
	}
	for i := range changes {
		changes[i].Rename = pairs[changes[i].Path]
	}
	return nil
}
