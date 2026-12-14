package main

import (
	"reflect"
	"strings"
	"testing"

	json "github.com/bytedance/sonic"
)

func (c checkout) feature(name, p, s string) {
	c.t.Helper()
	c.ok("begin", name)
	c.put(p, s)
	c.ok("end")
}
func TestDryRun(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "0\n2\n3\n4\n5\n6\n7\n")
	c.commit()
	c.ok("init")
	c.feature("A", "x", "1\n2\n3\n4\n5\n6\n7\n")
	c.feature("B", "x", "1\n2\n3\n4\n5\n6\n8\n")
	c.feature("A", "new", "A")
	c.put("outside", "later")
	c.git("add", "outside")
	before := c.git("status", "--porcelain")
	p := c.ok("undo", "A", "--dry-run")
	id, _ := p["plan_id"].(string)
	if id == "" || !reflect.DeepEqual(p, c.ok("undo", "A", "--dry-run")) || !reflect.DeepEqual(p["paths"], []any{"new", "x"}) || c.git("show", p["after"].(string)+":x") != "0\n2\n3\n4\n5\n6\n8" || before != c.git("status", "--porcelain") || c.read("new") != "A" {
		t.Fatal(p)
	}
	c.git("add", "x")
	c.blocked("INDEX_CONFLICT", "undo", "A", "--dry-run")
}
func TestDependencyBlocks(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "0")
	c.commit()
	c.ok("init")
	c.feature("A", "x", "1")
	c.feature("B", "x", "2")
	c.feature("C", "other", "3")
	c.ok("depend", "C", "--on", "B")
	c.ok("depend", "B", "--on", "C")
	p := c.blocked("DEPENDENCY_BLOCK", "undo", "A", "--dry-run")
	if len(p["cycles"].([]any)) != 1 {
		t.Fatal(p)
	}
	v := c.ok("impact", "A")
	b, _ := json.Marshal(v)
	if !strings.Contains(string(b), "OVERLAP") || !strings.Contains(string(b), "DECLARED") {
		t.Fatal(v)
	}
	p = c.ok("undo", "A", "--cascade", "--dry-run")
	if !reflect.DeepEqual(p["cascade"], []any{"C", "B", "A"}) {
		t.Fatal(p)
	}
	c.put("x", "unowned")
	c.blocked("DEPENDENCY_BLOCK", "undo", "A", "--cascade", "--dry-run")
	c.blocked("UNSUPPORTED_STATE", "undo", "unowned", "--dry-run")
	if c.read("x") != "unowned" {
		t.Fatal("dry run wrote files")
	}
}
func TestTaintRoundTripHEAD(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "before")
	c.commit()
	c.git("switch", "-c", "other")
	c.put("other", "temporary")
	c.commit()
	c.git("switch", "main")
	c.ok("init")
	c.ok("begin", "A")
	c.git("switch", "other")
	c.git("switch", "main")
	c.put("x", "after")
	c.ok("end")
	c.blocked("UNSUPPORTED_STATE", "undo", "A", "--dry-run")
	c.ok("undo", "A", "--dry-run", "--confirm-tainted")
}

func TestRebaseAndStash(t *testing.T) {
	c := newCheckout(t)
	c.put("base", "0")
	c.commit()
	c.git("switch", "-c", "topic")
	c.put("topic", "1")
	c.commit()
	c.git("switch", "main")
	c.put("main", "2")
	c.commit()
	c.git("switch", "topic")
	c.ok("init")
	c.ok("begin", "A")
	c.git("rebase", "main")
	c.ok("end")
	c.blocked("UNSUPPORTED_STATE", "undo", "A", "--dry-run")
	c.ok("undo", "A", "--dry-run", "--confirm-tainted")
	c.feature("B", "base", "b")
	c.git("stash", "push", "-q")
	h := c.git("rev-parse", "refs/stash")
	c.blocked("DEPENDENCY_BLOCK", "undo", "B", "--dry-run")
	if h != c.git("rev-parse", "refs/stash") || c.read("base") != "0" {
		t.Fatal("changed stash or checkout")
	}
	c.git("stash", "pop", "-q")
	c.ok("undo", "B", "--dry-run")
}
