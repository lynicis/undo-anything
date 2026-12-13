package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"undoanything/internal/domain"
)

// Keep shim overhead independent of snapshot size. Never kill or defer a
// boundary midway through pinning a tree: that can lose ownership or Git locks.
func hook(dir string, args []string, out io.Writer) int {
	if len(args) > 0 && slices.Contains([]string{"begin", "end", "switch"}, args[0]) {
		app{}.run(dir, args, strings.NewReader(""), out, io.Discard)
		return 0
	}
	v := response{}
	v.Kind = "hook"
	v.Block(domain.Unsupported, "", "hook accepts only begin, end or switch")
	if slices.Contains(args, "--json") {
		json.NewEncoder(out).Encode(v)
	} else {
		fmt.Fprintln(out, v.Tier, v.Conflicts[0].Detail)
	}
	return 0
}
