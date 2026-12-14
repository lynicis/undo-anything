package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	json "github.com/bytedance/sonic"
)

func TestHistoricalRedo(t *testing.T) {
	c := newCheckout(t)
	orig := "old\n2\n3\n4\n5\n6\n7\n8\n"
	added := strings.Replace(orig, "old", "feature", 1)
	later := strings.Replace(orig, "8", "later", 1)
	c.put("x", orig)
	c.commit()
	c.ok("init")
	c.feature("A", "x", added)
	c.ok("undo", "A")
	c.put("x", later)
	c.ok("redo", "A")
	if c.read("x") != strings.Replace(added, "8", "later", 1) {
		t.Fatal(c.read("x"))
	}
	c.ok("undo", "A")
	c.put("x", strings.Replace(later, "old", "intervening", 1))
	if f := c.ok("show", "A")["feature"].(map[string]any); f["state"] != "UNDONE_STALE" {
		t.Fatal(f)
	}
	c.blocked("DEPENDENCY_BLOCK", "redo", "A")
	if !strings.HasPrefix(c.read("x"), "intervening") {
		t.Fatal("stale redo clobbered edits")
	}
}
func TestRedoNeedsPrerequisites(t *testing.T) {
	c := newCheckout(t)
	c.ok("init")
	c.feature("api", "api", "api")
	c.feature("client", "client", "client")
	c.ok("depend", "client", "--on", "api")
	c.ok("undo", "client")
	c.ok("undo", "api")
	v := c.blocked("DEPENDENCY_BLOCK", "redo", "client", "--force")
	c.blocked("DEPENDENCY_BLOCK", "redo", "client", "--destructive")
	if _, err := os.Stat(filepath.Join(c.dir, "client")); !os.IsNotExist(err) {
		t.Fatal("introduced a missing prerequisite", v)
	}
	c.ok("redo", "api")
	c.ok("redo", "client")
	c.ok("undo", "api", "--cascade")
	c.ok("redo", "client")
	if c.read("api") != "api" || c.read("client") != "client" {
		t.Fatal("prerequisites restored in one transaction must be allowed")
	}
}

func TestDependencyPositionsAcrossUndoRedo(t *testing.T) {
	c := newCheckout(t)
	var lines []string
	for i := range 32 {
		lines = append(lines, fmt.Sprintf("line %02d\n", i))
	}
	initial := strings.Join(lines, "")
	prefix := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	c.put("x", initial)
	c.ok("init")
	c.feature("A", "x", prefix+initial)
	edited := strings.Replace(initial, "line 11", "B", 1)
	c.feature("B", "x", prefix+edited)
	c.ok("undo", "A")
	if c.read("x") != edited {
		t.Fatal("incorrect shift")
	}
	c.put("x", strings.Replace(edited, "line 19", "far", 1))
	c.ok("undo", "B", "--dry-run")
	near := strings.Replace(edited, "line 12", "near", 1)
	c.put("x", near)
	c.blocked("DEPENDENCY_BLOCK", "undo", "B", "--dry-run")
	c.ok("redo", "A")
	c.blocked("DEPENDENCY_BLOCK", "undo", "B", "--dry-run")
	if c.read("x") != prefix+near {
		t.Fatal("lost gap")
	}
}

func TestReopenedProvider(t *testing.T) {
	c := newCheckout(t)
	c.put(configPath, `analyzers=["python"]`)
	c.ok("init")
	c.ok("trust")
	c.feature("api", "api.py", "def calculate(): return 1\n")
	c.feature("client", "client.py", "from api import calculate\n")
	c.feature("api", "api.py", "def calculate(): return 2\n")
	c.blocked("DEPENDENCY_BLOCK", "undo", "api", "--dry-run")
}

func TestDemonstrationPerCandidate(t *testing.T) {
	c := newCheckout(t)
	c.put(configPath, `analyzers=["python"]
verify=[["sh","-c","test -f api.py || test ! -f client.py"]]`)
	c.ok("init")
	c.ok("trust")
	c.feature("api", "api.py", "def calculate(): return 1\n")
	c.feature("client", "client.py", "from api import calculate\n")
	failed := c.run("FAILED_VERIFY", "undo", "api", "--dry-run", "--confirm-structural")
	c.run("CLEAN_VERIFIED", "undo", "api", "--dry-run", "--cascade")
	v := c.ok("impact", "api")
	for _, value := range v["dependencies"].([]any) {
		e := value.(map[string]any)
		if e["evidence"] == "DEMONSTRATED" && e["plan_id"] == failed["plan_id"] {
			return
		}
	}
	t.Fatal("lost failing target-only candidate", v)
}
func TestStructuralRecall(t *testing.T) {
	for _, tc := range []struct{ lang, file, src, use, client string }{
		{"go", "api.go", "package example\ntype Service struct{}\nfunc (Service) Call() int { return 42 }\n", "client.go", "package example\nvar value = Service{}.Call()\n"},
		{"typescript", "api.ts", "export function calculate() {return 42}\n", "client.ts", "import { calculate as run } from './api';\nrun()\n"},
		{"python", "api.py", "def calculate():\n    return 42\n", "client.py", "from api import calculate as run\nrun()\n"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			c := newCheckout(t)
			c.put("go.mod", "module example.local/test\n\ngo 1.25\n")
			c.commit()
			c.ok("init")
			c.feature("api", tc.file, tc.src)
			c.feature("client", tc.use, tc.client)
			c.put(configPath, `analyzers=["`+tc.lang+`"]`)
			if c.ok("impact", "api")["dependencies"] != nil {
				t.Fatal("analysis without trust or prior text overlap")
			}
			c.ok("trust")
			p := c.ok("impact", "api")
			b, _ := json.Marshal(p["dependencies"])
			if !strings.Contains(string(b), `"evidence":"STRUCTURAL"`) || !strings.Contains(string(b), `"from":"client"`) || !reflect.DeepEqual(p, c.ok("impact", "api")) {
				t.Fatalf("lost reference or order changed: %s", b)
			}
			c.blocked("DEPENDENCY_BLOCK", "undo", "api", "--dry-run")
			c.ok("undo", "api", "--dry-run", "--confirm-structural")
			if files := c.ok("undo", "api", "--cascade", "--dry-run")["paths"].([]any); len(files) != 2 {
				t.Fatal(files)
			}
		})
	}
}
func TestConfirmOnlyStructuralBranch(t *testing.T) {
	c := newCheckout(t)
	c.put(configPath, `analyzers=["python"]`)
	c.ok("init")
	c.ok("trust")
	c.feature("A", "api.py", "def value(): return 3\n")
	c.feature("B", "use.py", "from api import value\n")
	c.feature("C", "other", "owned")
	c.ok("depend", "C", "--on", "B")
	v := c.ok("undo", "A", "--confirm-structural", "--dry-run")
	if !reflect.DeepEqual(v["paths"], []any{"api.py"}) {
		t.Fatal(v)
	}
	c.put("more.py", "from api import value\n")
	c.blocked("DEPENDENCY_BLOCK", "undo", "A", "--confirm-structural", "--cascade")
}
func TestRuntimeRisk(t *testing.T) {
	c := newCheckout(t)
	c.ok("init")
	c.feature("env", "env.go", "package main\nimport \"os\"\nfunc init() { _ = os.Getenv(\"USER\") }\n")
	p := c.ok("undo", "env", "--dry-run")
	b, _ := json.Marshal(p["dependencies"])
	if !strings.Contains(string(b), "RUNTIME_RISK") {
		t.Fatal(p)
	}
}
func TestRemovedRuntimeRisk(t *testing.T) {
	c := newCheckout(t)
	c.put("config.py", "import os\nx = os.getenv('API_URL')\n")
	c.ok("init")
	c.feature("defaults", "config.py", "x = 'default'\n")
	v := c.ok("impact", "defaults")
	b, _ := json.Marshal(v["dependencies"])
	if !strings.Contains(string(b), "RUNTIME_RISK") {
		t.Fatal(v)
	}
}

func TestHookFailOpen(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ua")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	c := newCheckout(t)
	start := time.Now()
	cmd := exec.Command(bin, "hook", "begin", "agent", "--json")
	cmd.Dir = c.dir
	b, err := cmd.CombinedOutput()
	if err != nil || !json.Valid(b) || time.Since(start) > 2*time.Second {
		t.Fatal(string(b), err)
	}
	c.ok("init")
	for _, event := range [][]string{{"begin", "agent"}, {"switch", "second"}, {"end"}} {
		cmd = exec.Command(bin, append([]string{"hook"}, event...)...)
		cmd.Dir = c.dir
		if b, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(b), "CLEAN_UNVERIFIED") {
			t.Fatalf("hook %v lost boundary: %v %s", event, err, b)
		}
		if event[0] == "begin" {
			c.put("agent.txt", "agent change")
		}
	}
	if got := c.ok("show", "agent")["segments"].([]any); len(got) != 1 {
		t.Fatal(got)
	}
	c.feature("target", "x", "keep")
	cmd = exec.Command(bin, "hook", "undo", "target")
	cmd.Dir = c.dir
	if err := cmd.Run(); err != nil || c.read("x") != "keep" {
		t.Fatal("hook dispatched an unsafe operation", err)
	}
}
