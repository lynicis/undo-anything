package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	json "github.com/bytedance/sonic"
)

func (a *app) assistantCommand(scan *bufio.Scanner) ([]string, error) {
	if raw := os.Getenv("UNDOANYTHING_AI_COMMAND"); raw != "" {
		var argv []string
		if err := json.Unmarshal([]byte(raw), &argv); err != nil || len(argv) == 0 || !filepath.IsAbs(argv[0]) {
			return nil, errors.New("set UNDOANYTHING_AI_COMMAND to a JSON argv array with an absolute executable path")
		}
		return argv, nil
	}
	return a.chooseHarness(scan, detectHarnesses(a.r.Root))
}

func (a *app) chooseHarness(scan *bufio.Scanner, choices [][]string) ([]string, error) {
	switch len(choices) {
	case 0:
		return nil, errors.New("no supported AI harness found on PATH; set UNDOANYTHING_AI_COMMAND or resolve manually")
	case 1:
		return choices[0], nil
	}
	for i, argv := range choices {
		fmt.Fprintf(a.prompt, "%d. %q\n", i+1, argv[0])
	}
	fmt.Fprint(a.prompt, "Choose a harness [cancel]: ")
	if !scan.Scan() {
		return nil, scan.Err()
	}
	choice, err := strconv.Atoi(strings.TrimSpace(scan.Text()))
	if err != nil || choice < 1 || choice > len(choices) {
		return nil, nil
	}
	return choices[choice-1], nil
}

func detectHarnesses(root string) [][]string {
	const toolsFlag = "--tools"
	// Oh My Pi also sets PI_SESSION_ID. Count that as one session, not two.
	omp := os.Getenv("OMP_BASH_SESSION") != ""
	profiles := []struct {
		active bool
		argv   []string
	}{
		{os.Getenv("CLAUDECODE") == "1", []string{"claude", "-p", "--no-session-persistence",
			toolsFlag, "Read,Edit", "--disallowedTools", "mcp__*", "--permission-mode", "acceptEdits"}},
		{os.Getenv("CODEX_THREAD_ID") != "", []string{"codex", "exec", "--ephemeral", "--skip-git-repo-check",
			"--sandbox", "workspace-write", "-"}},
		{os.Getenv("GEMINI_CLI") == "1", []string{"gemini", "--approval-mode", "auto_edit", "-p",
			"Follow the stdin task."}},
		{omp, []string{"omp", "-p", "--no-session", "--no-context-files", "--no-tools", toolsFlag, "read,edit"}},
		{os.Getenv("OPENCODE") == "1", []string{"opencode", "run"}},
		{!omp && os.Getenv("PI_SESSION_ID") != "", []string{"pi", "-p", "--no-session", "--no-context-files",
			"--no-extensions", "--no-mcp", toolsFlag, "read,edit"}},
	}
	var installed, active [][]string
	for _, profile := range profiles {
		path := harnessPath(root, profile.argv[0])
		if path == "" {
			continue
		}
		profile.argv[0] = path
		installed = append(installed, profile.argv)
		if profile.active {
			active = append(active, profile.argv)
		}
	}
	if len(active) == 1 {
		return active
	}
	return installed
}

// PATH may include project-local bin directories or symlinks into the checkout.
func harnessPath(root, name string) string {
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	for _, candidate := range []string{path, target} {
		rel, err := filepath.Rel(root, candidate)
		if err != nil || filepath.IsLocal(rel) {
			return ""
		}
	}
	return path
}
