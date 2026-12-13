package sandbox

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
	"undoanything/internal/gitx"
)

type Config struct {
	Verify        [][]string `toml:"verify"`
	Timeout       int        `toml:"timeout_seconds"`
	MaxBytes      int64      `toml:"max_file_bytes"`
	Context       int        `toml:"context_lines"`
	RetentionDays int        `toml:"retention_days"`
	Analyzers     []string   `toml:"analyzers"`
}

func Load(r *gitx.Repo) (Config, error) {
	c := Config{MaxBytes: 5 << 20, Timeout: 120, Context: 3, RetentionDays: 30}
	const path = ".undoanything/config.toml"
	root, err := os.OpenRoot(r.Root)
	if err != nil {
		return c, err
	}
	defer root.Close()
	fi, err := gitx.FileInfo(root, path)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if fi.Size() > 1<<20 {
		return c, errors.New("oversized configuration")
	}
	data, err := root.ReadFile(path)
	if err != nil {
		return c, err
	}
	meta, err := toml.Decode(string(data), &c)
	if err != nil {
		return c, err
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return c, fmt.Errorf("unknown configuration key %s", unknown[0])
	}
	if c.MaxBytes < 1 || c.Timeout < 1 || c.Timeout > 86400 || c.Context < 0 || c.Context > 1000000 || c.RetentionDays < 1 || c.RetentionDays > 36500 {
		return c, errors.New("invalid size, timeout, context or retention setting")
	}
	for _, name := range c.Analyzers {
		if name != "go" && name != "python" && name != "typescript" {
			return c, fmt.Errorf("unknown analyzer %q", name)
		}
	}
	for _, argv := range c.Verify {
		if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			return c, errors.New("verification commands must be nonempty argv arrays")
		}
		for _, arg := range argv {
			if strings.IndexByte(arg, 0) != -1 {
				return c, errors.New("NUL in command")
			}
		}
	}
	return c, nil
}
