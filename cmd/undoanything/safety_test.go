package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWrongFlagsFailClosed(t *testing.T) {
	c := newCheckout(t)
	c.put("f", "old")
	c.commit()
	c.ok("init")
	c.feature("A", "f", "new")
	c.blocked("UNSUPPORTED_STATE", "undo", "A", "--status")
	c.blocked("UNSUPPORTED_STATE", "begin", "B", "--dry-run")
	c.blocked("UNSUPPORTED_STATE", "recover", "--restore", "--status")
	if c.read("f") != "new" {
		t.Fatal("bad flags caused a write")
	}
	if !strings.Contains(c.ok("--version")["message"].(string), "0.1") {
		t.Fatal("missing alpha version")
	}
}
func TestConflictTaxonomy(t *testing.T) {
	for _, tc := range []struct{ action, code string }{{"create", "MODIFIED_CREATED_FILE"}, {"delete", "RECREATED_DELETED_FILE"}, {"rename", "MODIFIED_CREATED_FILE"}, {"symlink", "TYPE_MISMATCH"}, {"ignored", "PATH_COLLISION"}} {
		t.Run(tc.action, func(t *testing.T) {
			c := newCheckout(t)
			c.put("base", "unchanged")
			if tc.action != "create" {
				c.put("a", "initial\n")
			}
			if tc.action == "ignored" {
				c.put(".gitignore", "a\n")
				c.git("add", "-f", "a")
			}
			c.commit()
			c.ok("init")
			c.ok("begin", "A")
			p := "a"
			switch tc.action {
			case "rename":
				p = "b"
				if err := os.Rename(filepath.Join(c.dir, "a"), filepath.Join(c.dir, p)); err != nil {
					t.Fatal(err)
				}
			case "delete", "ignored":
				if err := os.Remove(filepath.Join(c.dir, p)); err != nil {
					t.Fatal(err)
				}
			default:
				c.put(p, "feature")
			}
			c.ok("end")
			if tc.action == "ignored" {
				c.commit()
			}
			if tc.action == "symlink" {
				f := filepath.Join(c.dir, p)
				if err := os.Remove(f); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("base", f); err != nil {
					t.Fatal(err)
				}
			} else {
				c.put(p, "external")
			}
			c.blocked(tc.code, "undo", "A", "--cascade", "--force")
			if c.read("base") != "unchanged" || tc.action != "symlink" && c.read(p) != "external" {
				t.Fatal("unsafe write")
			}
		})
	}
}
func TestIgnoredOversizedAndFilters(t *testing.T) {
	c := newCheckout(t)
	c.put(configPath, "max_file_bytes=8\n")
	c.put(".undoanythingignore", "secret\n")
	c.put("secret", "key")
	c.put("big", "too large")
	c.ok("init")
	c.feature("A", "a", "x")
	v := c.ok("undo", "A", "--dry-run")
	if paths := c.git("ls-tree", "-r", "--name-only", v["before"].(string)); paths != ".undoanythingignore\na" {
		t.Fatal(paths)
	}
	c.put(".gitattributes", "a filter=lfs\n")
	c.blocked("UNSUPPORTED_STATE", "undo", "A")
}
func TestExcludedPreimageNeverBecomesCreation(t *testing.T) {
	for _, kind := range []string{"size", ".gitignore", ".undoanythingignore"} {
		t.Run(kind, func(t *testing.T) {
			c := newCheckout(t)
			if kind == "size" {
				c.put(configPath, "max_file_bytes=8\n")
				c.put("hidden", "oversized file")
			} else {
				c.put(kind, "hidden\n")
				c.put("hidden", "existing")
			}
			c.ok("init")
			c.ok("begin", "A")
			if kind == "size" {
				c.put("hidden", "short")
			} else {
				c.put(kind, "# now visible\n")
			}
			c.ok("end")
			before := c.read("hidden")
			c.blocked("UNSUPPORTED_STATE", "undo", "A", "--force")
			if c.read("hidden") != before {
				t.Fatal("preexisting file was treated as a creation")
			}
		})
	}
}

func TestCandidateAttributesBeforeWrite(t *testing.T) {
	for _, attr := range []string{"filter=lfs", "merge=union"} {
		t.Run(attr, func(t *testing.T) {
			c := newCheckout(t)
			c.put("asset", "original")
			c.ok("init")
			c.ok("begin", "A")
			if err := os.Remove(filepath.Join(c.dir, "asset")); err != nil {
				t.Fatal(err)
			}
			c.ok("end")
			c.put(".gitattributes", "asset "+attr+"\n")
			c.blocked("UNSUPPORTED_STATE", "undo", "A", "--dry-run")
			c.blocked("UNSUPPORTED_STATE", "undo", "A", "--force")
			if _, err := os.Stat(filepath.Join(c.dir, "asset")); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if c.ok("recover", "--status")["pending"] != false {
				t.Fatal("stranded journal")
			}
		})
	}
	c := newCheckout(t)
	c.put(".gitattributes", "asset filter=lfs\n")
	c.ok("init")
	c.feature("A", ".gitattributes", "asset text\n")
	c.put("asset", "new file")
	c.blocked("UNSUPPORTED_STATE", "undo", "A", "--dry-run")
}
func TestCandidateMustStillBeObservable(t *testing.T) {
	for _, policy := range []string{"size", ".gitignore", ".undoanythingignore"} {
		t.Run(policy, func(t *testing.T) {
			c := newCheckout(t)
			c.put("x", "original bytes")
			c.ok("init")
			if policy == "size" {
				c.feature("A", "x", "small")
				c.put(configPath, "max_file_bytes=6\n")
			} else {
				c.ok("begin", "A")
				if err := os.Remove(filepath.Join(c.dir, "x")); err != nil {
					t.Fatal(err)
				}
				c.ok("end")
				c.put(policy, "x\n")
			}
			c.blocked("UNSUPPORTED_STATE", "undo", "A", "--dry-run")
			if c.ok("recover", "--status")["pending"] != false {
				t.Fatal("journaled an unobservable rollback")
			}
		})
	}
}
func TestExternalExclusionCannotTurnIntoCreation(t *testing.T) {
	c := newCheckout(t)
	c.put(".git/info/exclude", "cache/\n")
	c.put("cache/token", "old")
	c.ok("init")
	c.ok("begin", "A")
	c.put(".git/info/exclude", "")
	c.put("cache/token", "new")
	c.ok("end")
	c.blocked("UNSUPPORTED_STATE", "undo", "A")
	if c.read("cache/token") != "new" {
		t.Fatal("lost existing data")
	}
}

func TestGC(t *testing.T) {
	c := newCheckout(t)
	c.put("x", "0")
	c.commit()
	c.ok("init")
	c.feature("A", "x", "1")
	p := c.ok("undo", "A", "--dry-run")
	op := c.ok("apply", p["plan_id"].(string))
	c.ok("redo", "A")
	ref := "refs/undoanything/recovery/" + op["checkpoint"].(string)
	c.ok("gc")
	if c.git("rev-parse", ref) != p["before"] {
		t.Fatal("recent checkpoint expired")
	}
	db, err := sql.Open("sqlite", filepath.Join(c.dir, ".git/undoanything/metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE operations SET created=0; UPDATE cache SET created=0"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	c.ok("gc", "--dry-run")
	if c.git("rev-parse", ref) != p["before"] {
		t.Fatal("gc dry run deleted checkpoint")
	}
	c.ok("gc")
	if c.git("for-each-ref", "--format=%(refname)", ref) != "" {
		t.Fatal("expired checkpoint retained")
	}
	c.blocked("STALE_PLAN", "apply", p["plan_id"].(string))
	c.ok("undo", "A")
	if c.read("x") != "0" {
		t.Fatal("gc collected active history")
	}
}
