package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	json "github.com/bytedance/sonic"

	"github.com/lynicis/undoanything/internal/domain"
)

// Keep shim overhead independent of snapshot size. Never kill or defer a
// boundary midway through pinning a tree: that can lose ownership or Git locks.
func hook(dir string, args []string, out io.Writer) int {
	if len(args) > 0 && slices.Contains([]string{cmdBegin, cmdEnd, cmdSwitch}, args[0]) {
		app{}.run(dir, args, strings.NewReader(""), out, io.Discard)
		return 0
	}
	result := response{}
	result.Kind = "hook"
	result.Block(domain.Unsupported, "", "hook accepts only begin, end or switch")
	if slices.Contains(args, "--json") {
		_ = json.ConfigFastest.NewEncoder(out).Encode(result) // A broken output stream must not fail the hook.
	} else {
		fmt.Fprintln(out, result.Tier, result.Conflicts[0].Detail)
	}
	return 0
}
