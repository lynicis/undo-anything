package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	json "github.com/bytedance/sonic"
)

func TestDestructiveRedo(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "one\nold\nthree\nfour\nfive\nlast\n")
	c.commit()
	c.ok("init")
	c.feature("A", "x", "one\nfeature\nthree\nfour\nfive\nrestored\n")
	c.ok("undo", "A")
	const later = "prefix\none\nconflict\nadjacent\nfour\nfive\nlast\n"
	c.put("x", later)
	c.put("other", "staged")
	c.git("add", "other")
	c.put("other", "unstaged")
	head, index := c.git("rev-parse", "HEAD"), c.git("write-tree")
	check := func(want string) {
		t.Helper()
		if c.read("x") != want || c.read("other") != "unstaged" || c.git("write-tree") != index || c.git("rev-parse", "HEAD") != head {
			t.Fatal("wrong files, index or HEAD", c.read("x"))
		}
	}
	c.blocked("DEPENDENCY_BLOCK", "redo", "A")
	check(later)
	if prompt := c.interact(true, 2, "no\n", "redo", "A", "--destructive"); !strings.Contains(prompt, "Overwrite") {
		t.Fatal("missing interactive overwrite confirmation", prompt)
	}
	check(later)
	c.ok("redo", "A", "--destructive")
	check("prefix\none\nfeature\nadjacent\nfour\nfive\nrestored\n")
	c.ok("recover", "--restore")
	check(later)
	c.git("add", "x")
	c.blocked("INDEX_CONFLICT", "redo", "A", "--destructive")
	if c.read("x") != later {
		t.Fatal("overwrote staged conflict")
	}
}

func TestDestructiveRedoSavedPlan(t *testing.T) {
	c := newCheckout(t)
	c.ok("init")
	c.feature("A", "created", "feature")
	c.ok("undo", "A")
	c.put("created", "new file")
	c.blocked("RECREATED_DELETED_FILE", "redo", "A")
	p := c.ok("redo", "A", "--destructive", "--dry-run")
	if c.read("created") != "new file" {
		t.Fatal("dry run overwrote the file")
	}
	c.put("other", "drift")
	c.blocked("STALE_PLAN", "apply", p["plan_id"].(string))
	p = c.ok("redo", "A", "--destructive", "--dry-run")
	c.ok("apply", p["plan_id"].(string))
	if c.read("created") != "feature" || c.read("other") != "drift" {
		t.Fatal("saved destructive plan changed scope")
	}
}

func TestDestructiveUndoHasNoRedoOrCheckpoint(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "base")
	c.ok("init")
	c.feature("A", "x", "first")
	c.feature("B", "x", "second")
	normal := c.ok("undo", "A", "--cascade", "--dry-run")
	p := c.ok("undo", "A", "--cascade", "--destructive", "--dry-run")
	if normal["plan_id"] == p["plan_id"] || c.read("x") != "second" {
		t.Fatal("destructive preview aliased the reversible one or wrote files")
	}
	v := c.ok("apply", p["plan_id"].(string))
	if c.read("x") != "base" || v["checkpoint"] != nil || c.ok("recover", "--status")["checkpoint"] != nil || c.git("for-each-ref", "refs/undoanything/recovery/") != "" {
		t.Fatal("completed destructive undo retained a checkpoint", v)
	}
	c.blocked("UNSUPPORTED_STATE", "recover", "--restore")
	for _, name := range []string{"A", "B"} {
		f := c.ok("show", name)["feature"].(map[string]any)
		if f["undo_id"] != nil || f["state"] != "UNDONE" {
			t.Fatal(f)
		}
		c.blocked("UNSUPPORTED_STATE", "redo", name)
		c.blocked("UNSUPPORTED_STATE", "redo", name, "--destructive")
	}
	h := c.ok("history")["history"].([]any)
	last := h[len(h)-1].(map[string]any)
	if last["previous"] != nil || last["before"] == p["before"] {
		t.Fatal("history retained redo data", last)
	}
	c.ok("list")
	c.ok("gc")
	c.feature("C", "fresh", "keep")
	c.ok("undo", "C")
	c.ok("redo", "C")
	if c.read("fresh") != "keep" || c.read("x") != "base" {
		t.Fatal("other rollback history broken")
	}
}

func conflictCheckout(t *testing.T, kind string) checkout {
	t.Helper()
	c := newCheckout(t)
	c.put("x", "old\nkeep\n")
	c.put("unrelated", "PRIVATE_CONTENT")
	c.commit()
	c.ok("init")
	c.feature("A", "x", "feature\nkeep\n")
	if kind == "redo" {
		c.ok("undo", "A")
	}
	c.put("x", "later\nkeep\n")
	return c
}

func (c checkout) interact(terminal bool, code int, input string, args ...string) string {
	c.t.Helper()
	var out, prompt bytes.Buffer
	got := app{interactive: terminal}.run(c.dir, args, strings.NewReader(input), &out, &prompt)
	if got != code {
		c.t.Fatalf("%v exit %d want %d: %s %s", args, got, code, prompt.String(), out.String())
	}
	return prompt.String()
}

func fakeHarness(t *testing.T, script string) string {
	t.Helper()
	trace := filepath.Join(t.TempDir(), "prompt")
	argv, err := json.Marshal([]string{"/bin/sh", "-ec", `cat > "$1"; ` + script, "harness", trace})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("UNDOANYTHING_AI_COMMAND", string(argv))
	return trace
}

func isolatedHarnessPath(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"UNDOANYTHING_AI_COMMAND", "CODEX_THREAD_ID", "CLAUDECODE", "GEMINI_CLI", "OPENCODE", "OMP_BASH_SESSION", "PI_SESSION_ID"} {
		t.Setenv(key, "")
	}
	t.Setenv("PATH", bin)
	return bin
}

func installHarness(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	const script = `#!/bin/sh
printf '%s\n' "$@" > "$0.args"
/bin/cat > "$0.prompt"
printf 'resolved\nkeep\n' > x
`
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAutoDetectHarnessNeedsConsent(t *testing.T) {
	c := conflictCheckout(t, "redo")
	bin := isolatedHarnessPath(t)
	codex := installHarness(t, bin, "codex")
	prompt := c.interact(true, 2, "2\nno\n", "redo", "A")
	if !strings.Contains(prompt, codex) {
		t.Fatal("did not offer the only installed executable", prompt)
	}
	if _, err := os.Stat(codex + ".args"); !os.IsNotExist(err) {
		t.Fatal("detection executed the harness")
	}
	c.interact(true, 0, "2\nyes\nyes\n", "redo", "A")
	args, err := os.ReadFile(codex + ".args")
	if err != nil || !bytes.HasPrefix(args, []byte("exec\n")) || !bytes.Contains(args, []byte("--skip-git-repo-check")) || !bytes.Contains(args, []byte("workspace-write")) {
		t.Fatal("not a headless editing command for the isolated checkout", string(args), err)
	}
	data, err := os.ReadFile(codex + ".prompt")
	if err != nil || !bytes.HasPrefix(data, []byte("Resolve the following UndoAnything conflicts.")) || c.read("x") != "resolved\nkeep\n" {
		t.Fatal("missing prompt or approved result", err)
	}
}

func TestHarnessSelection(t *testing.T) {
	c := conflictCheckout(t, "undo")
	bin := isolatedHarnessPath(t)
	for _, name := range []string{"codex", "claude", "gemini", "opencode", "omp", "pi"} {
		installHarness(t, bin, name)
	}
	menu := c.interact(true, 2, "2\n\n", "undo", "A")
	if !strings.Contains(menu, filepath.Join(bin, "claude")) || !strings.Contains(menu, filepath.Join(bin, "codex")) || strings.Contains(menu, "Data may leave") {
		t.Fatal("ambiguous detection must allow cancellation before consent", menu)
	}
	choice := c.interact(true, 2, "2\n1\nyes\nno\n", "undo", "A")
	if !strings.Contains(choice, "+resolved") || c.read("x") != "later\nkeep\n" {
		t.Fatal("selection did not reach separate patch approval", choice)
	}
	for name, signal := range map[string]string{
		"claude": "CLAUDECODE", "codex": "CODEX_THREAD_ID", "gemini": "GEMINI_CLI",
		"omp": "OMP_BASH_SESSION", "pi": "PI_SESSION_ID", "opencode": "OPENCODE",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(signal, "1")
			if name == "omp" {
				t.Setenv("PI_SESSION_ID", "shared")
			}
			prompt := c.interact(true, 2, "2\nno\n", "undo", "A")
			if !strings.Contains(prompt, `Run "`+filepath.Join(bin, name)+`"`) {
				t.Fatal("did not prefer the active session", prompt)
			}
		})
	}
	t.Setenv("UNDOANYTHING_AI_COMMAND", `["/bin/sh","-c","exit 1"]`)
	if prompt := c.interact(true, 2, "2\nno\n", "undo", "A"); !strings.Contains(prompt, `Run "/bin/sh"`) {
		t.Fatal("ignored user override", prompt)
	}
	t.Setenv("UNDOANYTHING_AI_COMMAND", `["relative"]`)
	if prompt := c.interact(true, 2, "2\n1\nyes\nyes\n", "undo", "A"); strings.Contains(prompt, bin) {
		t.Fatal("invalid override fell back to detection", prompt)
	}
}

func TestHarnessDiscoveryRejectsCheckoutExecutables(t *testing.T) {
	c := conflictCheckout(t, "undo")
	bin := isolatedHarnessPath(t)
	local := installHarness(t, c.dir, "claude")
	if err := os.Symlink(local, filepath.Join(bin, "codex")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", c.dir+":"+bin)
	prompt := c.interact(true, 2, "2\nyes\nyes\n", "undo", "A")
	if strings.Contains(prompt, c.dir) || strings.Contains(prompt, bin) || c.read("x") != "later\nkeep\n" {
		t.Fatal("trusted a checkout executable or a symlink to one", prompt)
	}
}

func TestConflictChoicesAndAutomation(t *testing.T) {
	c := conflictCheckout(t, "undo")
	trace := fakeHarness(t, `exit 1`)
	for _, flags := range [][]string{{"--json"}, {"--dry-run"}, nil} {
		if prompt := c.interact(flags != nil, 2, "2\nyes\nyes\n", append([]string{"undo", "A"}, flags...)...); prompt != "" {
			t.Fatal("prompted automation", prompt)
		}
	}
	for _, input := range []string{"1\n", "4\n", "", "2\nno\n", "3\nno\n"} {
		prompt := c.interact(true, 2, input, "undo", "A")
		if !strings.Contains(prompt, "Manual") || !strings.Contains(prompt, "AI-assisted") || !strings.Contains(prompt, "Destructive") || !strings.Contains(prompt, "Cancel") || !strings.Contains(prompt, `"x"`) {
			t.Fatal("missing conflict choices or file", prompt)
		}
		if input == "1\n" && !strings.Contains(prompt, "--dry-run") {
			t.Fatal("missing manual instructions", prompt)
		}
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) || c.read("x") != "later\nkeep\n" {
		t.Fatal("invoked harness or wrote without consent")
	}
	c.interact(true, 0, "3\nyes\n", "undo", "A")
	if c.read("x") != "old\nkeep\n" {
		t.Fatal("confirmed destructive resolution not applied")
	}
	c.ok("redo", "A")
	if c.read("x") != "later\nkeep\n" {
		t.Fatal("menu resolution discarded undo history")
	}
}

func TestAIResolutionReviewedAndRecoverable(t *testing.T) {
	for _, kind := range []string{"undo", "redo"} {
		t.Run(kind, func(t *testing.T) {
			c := conflictCheckout(t, kind)
			c.put("pending", "staged")
			c.git("add", "pending")
			head, index := c.git("rev-parse", "HEAD"), c.git("write-tree")
			t.Setenv("PRIVATE_DATA", "PRIVATE_CONTENT")
			trace := fakeHarness(t, `test ! -e .git && test ! -e unrelated && test ! -e pending && test -z "$PRIVATE_DATA" || exit 1; printf 'resolved\nkeep\n' > x; echo explanation`)
			prompt := c.interact(true, 2, "2\nyes\nno\n", kind, "A")
			data, err := os.ReadFile(trace)
			if err != nil || !bytes.HasPrefix(data, []byte("Resolve the following UndoAnything conflicts.")) || bytes.Contains(data, []byte("PRIVATE_CONTENT")) || !bytes.Contains(data, []byte("later")) || !bytes.Contains(data, []byte("feature")) || !bytes.Contains(data, []byte(`"A"`)) || !bytes.Contains(data, []byte(kind)) {
				t.Fatalf("incomplete or unsafe input: %v %s", err, data)
			}
			if !strings.Contains(prompt, "+resolved") || !strings.Contains(prompt, "-later") || c.read("x") != "later\nkeep\n" {
				t.Fatal("no trustworthy preview or applied before approval", prompt)
			}
			c.interact(true, 0, "2\nyes\nyes\n", kind, "A")
			if c.read("x") != "resolved\nkeep\n" || c.git("write-tree") != index || c.git("rev-parse", "HEAD") != head {
				t.Fatal("incorrect applied resolution")
			}
			c.ok("recover", "--restore")
			if c.read("x") != "later\nkeep\n" {
				t.Fatal("resolution bypassed the journal")
			}
		})
	}
}

func TestPolicyConflictsNeverLaunchAI(t *testing.T) {
	c := newCheckout(t)
	c.put(".gitattributes", "*.txt text\n")
	c.ok("init")
	c.feature("A", ".gitattributes", "*.txt -text\n")
	c.put(".gitattributes", "*.txt diff\n")
	trace := fakeHarness(t, `exit 1`)
	if prompt := c.interact(true, 2, "2\nyes\nyes\n", "undo", "A"); prompt != "" {
		t.Fatal("policy changes must not be offered to AI", prompt)
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Fatal("ran harness for an unsupported change", err)
	}
}

func TestAIResolutionFailsClosed(t *testing.T) {
	c := conflictCheckout(t, "redo")
	for _, script := range []string{
		`printf 'resolved\nchanged\n' > x`,
		`printf 'resolved\nkeep\n' > x; echo unexpected > other`,
		`rm x; ln -s /dev/null x`,
		`printf 'resolved\nkeep\n' > x; git init -q`,
		`printf 'resolved\nkeep\n' > x; chmod +x x`,
		`exit 1`, `:`,
	} {
		trace := fakeHarness(t, script)
		c.interact(true, 2, "2\nyes\nyes\n", "redo", "A")
		if _, err := os.Stat(trace); err != nil || c.read("x") != "later\nkeep\n" {
			t.Fatal("did not reject proposal from running harness", script, err)
		}
	}
	c.put(configPath, `verify=[["grep", "-q", "later", "x"]]`)
	c.ok("trust")
	fakeHarness(t, `printf 'resolved\nkeep\n' > x`)
	c.interact(true, 2, "2\nyes\nyes\n", "redo", "A", "--force")
	if c.read("x") != "later\nkeep\n" {
		t.Fatal("AI bypassed trusted verification")
	}
	c.git("add", "x")
	if prompt := c.interact(true, 2, "2\nyes\nyes\n", "redo", "A"); prompt != "" {
		t.Fatal("offered resolution for staged path", prompt)
	}
}
