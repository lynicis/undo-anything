package sandbox

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/lynicis/undoanything/internal/gitx"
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
	cfg := Config{MaxBytes: 5 << 20, Timeout: 120, Context: 3, RetentionDays: 30}
	const path = ".undoanything/config.toml"
	root, err := os.OpenRoot(r.Root)
	if err != nil {
		return cfg, err
	}
	defer root.Close()
	info, err := gitx.FileInfo(root, path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if info.Size() > 1<<20 {
		return cfg, errors.New("oversized configuration")
	}
	data, err := root.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	meta, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return cfg, err
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return cfg, fmt.Errorf("unknown configuration key %s", unknown[0])
	}
	return cfg, cfg.validate()
}

func (cfg Config) validate() error {
	if !cfg.validLimits() {
		return errors.New("invalid size, timeout, context or retention setting")
	}
	for _, name := range cfg.Analyzers {
		switch name {
		case "go", "python", "typescript":
		default:
			return fmt.Errorf("unknown analyzer %q", name)
		}
	}
	for _, argv := range cfg.Verify {
		if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			return errors.New("verification commands must be nonempty argv arrays")
		}
		for _, arg := range argv {
			if strings.IndexByte(arg, 0) != -1 {
				return errors.New("NUL in command")
			}
		}
	}
	return nil
}

func (cfg Config) validLimits() bool {
	return cfg.MaxBytes >= 1 && cfg.Timeout >= 1 && cfg.Timeout <= 86400 &&
		cfg.Context >= 0 && cfg.Context <= 1000000 && cfg.RetentionDays >= 1 && cfg.RetentionDays <= 36500
}
