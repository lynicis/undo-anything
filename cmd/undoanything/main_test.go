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

type checkout struct {
	t   *testing.T
	dir string
}

func (c checkout) git(args ...string) string {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	b, e := cmd.CombinedOutput()
	if e != nil {
		c.t.Fatalf("git %v %v: %s", args, e, b)
	}
	return strings.TrimSpace(string(b))
}
func (c checkout) put(p, s string) {
	c.t.Helper()
	p = filepath.Join(c.dir, p)
	if e := os.MkdirAll(filepath.Dir(p), 0755); e != nil {
		c.t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(s), 0644); e != nil {
		c.t.Fatal(e)
	}
}
func (c checkout) read(p string) string {
	c.t.Helper()
	b, e := os.ReadFile(filepath.Join(c.dir, p))
	if e != nil {
		c.t.Fatal(e)
	}
	return string(b)
}
func (c checkout) run(want string, args ...string) map[string]any {
	c.t.Helper()
	var out bytes.Buffer
	code := app{}.run(c.dir, append(args, "--json"), strings.NewReader(""), &out, &out)
	var v map[string]any
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		c.t.Fatalf("%v: invalid response: %s", args, out.Bytes())
	}
	wantCode := 0
	if want == "BLOCKED" || want == "FAILED_VERIFY" && v["forced"] != true {
		wantCode = 2
	}
	if v["tier"] != want || code != wantCode {
		c.t.Fatalf("%v: code %d, want %s, got %s", args, code, want, out.Bytes())
	}
	return v
}
func (c checkout) ok(args ...string) map[string]any {
	c.t.Helper()
	return c.run("CLEAN_UNVERIFIED", args...)
}
func (c checkout) blocked(code string, args ...string) map[string]any {
	c.t.Helper()
	v := c.run("BLOCKED", args...)
	b, _ := json.Marshal(v["conflicts"])
	if !strings.Contains(string(b), `"code":"`+code+`"`) {
		c.t.Fatalf("%v missing %s: %v", args, code, v)
	}
	return v
}
func newCheckout(t *testing.T) checkout {
	t.Helper()
	c := checkout{t, t.TempDir()}
	c.git("init", "-q", "-b", "main")
	c.git("config", "user.name", "test")
	c.git("config", "user.email", "test@invalid")
	c.git("config", "commit.gpgSign", "false")
	return c
}
func (c checkout) commit() { c.t.Helper(); c.git("add", "-A"); c.git("commit", "-qm", "fixture") }
func TestAttribution(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "a\nb\nc\nd\ne\nf\n")
	c.commit()
	head := c.git("rev-parse", "HEAD")
	idx := c.git("write-tree")
	c.ok("init")
	c.put("gap", "before")
	c.ok("begin", "A", "--label", "author")
	c.blocked("UNSUPPORTED_STATE", "begin", "B")
	c.put("one", "A")
	c.ok("switch", "B")
	if got := c.ok("status")["active"]; got != "B" {
		t.Fatal(got)
	}
	c.put("two", "B")
	c.ok("end")
	c.blocked("UNSUPPORTED_STATE", "end")
	c.put("x", "X\nb\nc\nd\ne\nY\n")
	if len(c.ok("status")["unowned"].([]any)) != 1 {
		t.Fatal("missing pending gap")
	}
	c.ok("reattribute", "--to", "B", "--path", "x", "--hunk", "2")
	c.ok("begin", "A")
	c.put("again", "A")
	c.ok("end")
	a := c.ok("show", "A")
	if len(a["segments"].([]any)) != 2 || a["feature"].(map[string]any)["label"] != "author" {
		t.Fatal(a)
	}
	v := c.ok("diff", "B")
	if !strings.Contains(v["diff"].(string), "+Y") || strings.Contains(v["diff"].(string), "+X") {
		t.Fatal(v)
	}
	if len(c.ok("show", "unowned")["segments"].([]any)) != 2 {
		t.Fatal("lost gap")
	}
	c.ok("depend", "B", "--on", "A")
	c.blocked("UNSUPPORTED_STATE", "depend", "A", "--on", "missing")
	if len(c.ok("list")["features"].([]any)) != 2 {
		t.Fatal("expected two features")
	}
	if len(c.ok("history")["history"].([]any)) < 7 {
		t.Fatal("incomplete history")
	}
	if c.git("rev-parse", "HEAD") != head || c.git("write-tree") != idx || c.read("x") != "X\nb\nc\nd\ne\nY\n" {
		t.Fatal("attribution mutated checkout")
	}
	if c.git("for-each-ref", "refs/undoanything/snap") == "" {
		t.Fatal("snapshots not pinned")
	}
}
func TestBoundaryAndWorktreeIsolation(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "0")
	c.commit()
	c.ok("init")
	c.ok("begin", "A")
	c.put("x", "1")
	c.commit()
	c.ok("end")
	if got := c.ok("show", "A")["feature"].(map[string]any)["state"]; got != "TAINTED" {
		t.Fatal(got)
	}
	other := checkout{t, filepath.Join(t.TempDir(), "linked")}
	c.git("worktree", "add", "--detach", other.dir, "HEAD")
	other.ok("init")
	other.ok("begin", "linked")
	c.ok("begin", "here")
	if other.ok("status")["active"] != "linked" || c.ok("status")["active"] != "here" {
		t.Fatal("shared ownership between worktrees")
	}
	c.put(".git/MERGE_HEAD", "bad")
	c.blocked("UNSUPPORTED_STATE", "end")
}
