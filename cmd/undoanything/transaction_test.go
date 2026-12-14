package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	json "github.com/bytedance/sonic"
)

const configPath = ".undoanything/config.toml"

func TestVerifiedCascadeRoundTrip(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "initial\r\n")
	c.put("independent", "untouched")
	c.commit()
	index := c.git("write-tree")
	head := c.git("rev-parse", "HEAD")
	c.ok("init")
	c.feature("A", "x", "first\r\n")
	c.feature("B", "x", "second\r\n")
	c.feature("C", "x", "third\r\n")
	c.put("later", "preserve")
	c.put(configPath, `verify=[["sh", "-c", "test -f independent && test -f later && test -f .git"]]`)
	c.ok("trust")
	c.blocked("DEPENDENCY_BLOCK", "undo", "A")
	p := c.run("CLEAN_VERIFIED", "undo", "A", "--cascade", "--dry-run")
	if c.read("x") != "third\r\n" {
		t.Fatal("mutated in dry run")
	}
	applied := c.run("CLEAN_VERIFIED", "apply", p["plan_id"].(string))
	if applied["checkpoint"] == nil || c.read("x") != "initial\r\n" {
		t.Fatal(applied)
	}
	if got := c.git("rev-parse", "refs/undoanything/recovery/"+applied["checkpoint"].(string)); got != p["before"] {
		t.Fatal("wrong checkpoint", got)
	}
	for _, f := range []string{"A", "B", "C"} {
		if c.ok("show", f)["feature"].(map[string]any)["state"] != "UNDONE" {
			t.Fatal(f)
		}
	}
	dry := c.run("CLEAN_VERIFIED", "redo", "A", "--dry-run")
	if dry["after"] != p["before"] || c.read("x") != "initial\r\n" {
		t.Fatal(dry)
	}
	c.run("CLEAN_VERIFIED", "redo", "A")
	if c.read("x") != "third\r\n" || c.read("later") != "preserve" || c.git("write-tree") != index || c.git("rev-parse", "HEAD") != head {
		t.Fatal("round trip not exact")
	}
	c.ok("recover", "--restore")
	if c.read("x") != "initial\r\n" || c.ok("recover", "--status")["pending"] != false {
		t.Fatal("recovery failed")
	}
	c.run("CLEAN_VERIFIED", "redo", "A")
}
func TestNetZeroCascade(t *testing.T) {
	c := newCheckout(t)
	c.ok("init")
	c.feature("A", "x", "value")
	c.ok("begin", "B")
	if err := os.Remove(filepath.Join(c.dir, "x")); err != nil {
		t.Fatal(err)
	}
	c.ok("end")
	c.ok("undo", "A", "--cascade")
	for _, n := range []string{"A", "B"} {
		if c.ok("show", n)["feature"].(map[string]any)["state"] != "UNDONE" {
			t.Fatal("missing metadata transition", n)
		}
	}
	h := c.ok("history")["history"].([]any)
	c.ok("undo", "A")
	if !reflect.DeepEqual(h, c.ok("history")["history"]) {
		t.Fatal("repeated undo not idempotent")
	}
	c.ok("redo", "A")
	if c.ok("show", "B")["feature"].(map[string]any)["state"] != "CLOSED" {
		t.Fatal("lost redo")
	}
	if _, err := os.Stat(filepath.Join(c.dir, "x")); !os.IsNotExist(err) {
		t.Fatal("nonempty result")
	}
}
func TestStaleAndRecoveryRefusal(t *testing.T) {
	c := newCheckout(t)
	c.put("f", "old")
	c.commit()
	c.ok("init")
	c.feature("feature", "f", "new")
	p := c.ok("undo", "feature", "--dry-run")
	c.put("other", "changed")
	c.blocked("STALE_PLAN", "apply", p["plan_id"].(string))
	if c.read("f") != "new" {
		t.Fatal("stale write")
	}
	c.ok("undo", "feature")
	c.put("other", "external")
	c.blocked("CONCURRENT_WRITE", "recover", "--restore")
	if c.read("other") != "external" || c.read("f") != "old" {
		t.Fatal("recover clobbered edits")
	}
}
func TestCrashedCandidateIsRegression(t *testing.T) {
	c := newCheckout(t)
	c.ok("init")
	c.feature("A", "x", "new")
	c.put(configPath, `verify=[["sh","-c","test -f x || kill -TERM $$"]]`)
	c.ok("trust")
	v := c.run("FAILED_VERIFY", "undo", "A")
	if c.read("x") != "new" || v["verification"].([]any)[0].(map[string]any)["outcome"] != "REGRESSION" {
		t.Fatal(v)
	}
}
func TestTransientFailedBaseline(t *testing.T) {
	c := newCheckout(t)
	c.ok("init")
	c.feature("A", "x", "new")
	ready := filepath.Join(t.TempDir(), "dependency")
	c.put(configPath, `verify=[["sh","-c","test -f \"$1\" && test -f x","check","`+ready+`"]]`)
	c.ok("trust")
	c.ok("undo", "A", "--dry-run")
	if err := os.WriteFile(ready, nil, 0600); err != nil {
		t.Fatal(err)
	}
	c.run("FAILED_VERIFY", "undo", "A")
	if c.read("x") != "new" {
		t.Fatal("applied a real regression")
	}
}
func TestVerifyPristineInputs(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "old")
	c.ok("init")
	c.feature("A", "x", "new")
	c.put(configPath, `verify=[["sh","-c","echo new > x"],["grep","-qx","new","x"]]`)
	c.ok("trust")
	c.run("FAILED_VERIFY", "undo", "A")
	if c.read("x") != "new" {
		t.Fatal("verified modified bytes instead of candidate")
	}
}
func TestTrustVerifyAndForce(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "old")
	c.put("private", "NEVER_EXPORT_THIS")
	c.commit()
	c.ok("init")
	c.feature("A", "x", "new")
	counter := filepath.Join(t.TempDir(), "runs")
	cfg := `verify=[["sh","-c","echo check >> $1; grep -qx new x || { echo regression; exit 1; }","check","` + counter + `"]]`
	c.put(configPath, cfg)
	c.ok("undo", "A", "--dry-run")
	if _, e := os.Stat(counter); !os.IsNotExist(e) {
		t.Fatal("untrusted command executed")
	}
	c.ok("trust")
	p := c.run("FAILED_VERIFY", "undo", "A", "--export-conflict-bundle")
	if c.read("x") != "new" {
		t.Fatal("regression applied")
	}
	data, err := os.ReadFile(p["bundle"].(string))
	if err != nil || !json.Valid(data) || !strings.Contains(string(data), "regression") || strings.Contains(string(data), "NEVER_EXPORT_THIS") {
		t.Fatal(string(data), err)
	}
	p2 := c.run("FAILED_VERIFY", "undo", "A", "--dry-run")
	if p2["plan_id"] != p["plan_id"] {
		t.Fatal(p, p2)
	}
	if b, _ := os.ReadFile(counter); strings.Count(string(b), "check") != 3 {
		t.Fatalf("baseline not cached: %q", b)
	}
	if b, _ := json.Marshal(c.ok("impact", "A")); !strings.Contains(string(b), "DEMONSTRATED") {
		t.Fatal(string(b))
	}
	v := c.run("FAILED_VERIFY", "undo", "A", "--force")
	if v["forced"] != true || c.read("x") != "old" {
		t.Fatal(v)
	}
	h := c.ok("history")["history"].([]any)
	if h[len(h)-1].(map[string]any)["forced"] != true {
		t.Fatal(h)
	}
	c.put(configPath, `verify=[["false"]]`)
	c.ok("redo", "A", "--dry-run")
	c.ok("trust")
	v = c.ok("redo", "A", "--dry-run")
	if v["verification"].([]any)[0].(map[string]any)["outcome"] != "PREEXISTING_FAILURE" {
		t.Fatal(v)
	}
}
func TestBundleAndUnowned(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "old\nSECRET_OTHER_LINE\n")
	c.commit()
	c.ok("init")
	c.feature("A", "x", "new\nSECRET_OTHER_LINE\n")
	c.put("x", "external\nSECRET_OTHER_LINE\n")
	p := c.blocked("TEXT_OVERLAP", "undo", "A", "--export-conflict-bundle", "--force")
	b, err := os.ReadFile(p["bundle"].(string))
	if err != nil || !json.Valid(b) || strings.Contains(string(b), "SECRET_OTHER_LINE") || !strings.Contains(string(b), "new") {
		t.Fatal(err, string(b))
	}
	if !reflect.DeepEqual(c.read("x"), "external\nSECRET_OTHER_LINE\n") {
		t.Fatal("forced unresolved text conflict")
	}
}
func TestBundleOmitsDistantEdits(t *testing.T) {
	c := newCheckout(t)
	gap := "\n2\n3\n4\n5\n6\n7\n8\n"
	c.put("x", "initial"+gap+"baseline\n")
	c.ok("init")
	c.feature("A", "x", "selected"+gap+"UNRELATED_SECRET\n")
	c.feature("B", "x", "conflicting"+gap+"UNRELATED_SECRET\n")
	p := c.blocked("TEXT_OVERLAP", "undo", "A", "--export-conflict-bundle")
	data, err := os.ReadFile(p["bundle"].(string))
	if err != nil || !strings.Contains(string(data), "selected") || !strings.Contains(string(data), "conflicting") || strings.Contains(string(data), "UNRELATED_SECRET") {
		t.Fatalf("%s, %v", data, err)
	}
}
func TestImportHotspot(t *testing.T) {
	c := newCheckout(t)
	c.put("go.mod", "module example.local/imports\n\ngo 1.25.0\n")
	original := "package imports\n\nimport (\n\t_ \"strings\"\n)\n"
	first := strings.Replace(original, "import (\n", "import (\n\t_ \"fmt\"\n", 1)
	second := strings.Replace(first, "import (\n", "import (\n\t_ \"bytes\"\n", 1)
	c.put("example.go", original)
	c.put(configPath, `verify=[["go","test","-buildvcs=false","-mod=readonly","./..."]]`)
	c.ok("init")
	c.ok("trust")
	c.feature("A", "example.go", first)
	c.feature("B", "example.go", second)
	c.blocked("DEPENDENCY_BLOCK", "undo", "A", "--force")
	if c.read("example.go") != second {
		t.Fatal("modified an overlapping import block")
	}
	c.run("CLEAN_VERIFIED", "undo", "A", "--cascade")
	if c.read("example.go") != original {
		t.Fatal("wrong import reconstruction")
	}
	c.run("CLEAN_VERIFIED", "redo", "A")
	if c.read("example.go") != second {
		t.Fatal("lost import on redo")
	}
}

func TestArtifactAndMode(t *testing.T) {
	c := newCheckout(t)
	c.put("go.mod", "module example\n")
	c.put("bin", "a\x00")
	c.put("script", "echo hello")
	c.commit()
	c.ok("init")
	c.ok("begin", "A")
	c.put("bin", "b\x00")
	c.put("go.mod", "module example\n\ngo 1.25\n")
	if err := os.Chmod(filepath.Join(c.dir, "script"), 0755); err != nil {
		t.Fatal(err)
	}
	c.ok("end")
	c.put("bin", "c\x00")
	c.blocked("BINARY_DIVERGENCE", "undo", "A")
	c.put("bin", "b\x00")
	c.put("go.mod", "module example\n\ngo 1.26\n")
	c.blocked("ARTIFACT_NON_COMMUTATIVE", "undo", "A")
	c.put("go.mod", "module example\n\ngo 1.25\n")
	c.ok("undo", "A")
	fi, e := os.Stat(filepath.Join(c.dir, "script"))
	if e != nil || fi.Mode()&0100 != 0 || c.read("bin") != "a\x00" {
		t.Fatal(fi, e)
	}
	c.ok("redo", "A")
	if c.read("bin") != "b\x00" {
		t.Fatal("lost binary")
	}
}
