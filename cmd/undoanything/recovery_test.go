package main

import (
	"bytes"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	json "github.com/bytedance/sonic"
)

func TestInterruptedExecution(t *testing.T) {
	c := newCheckout(t)
	c.put("a", "old")
	c.put("b", "old")
	c.ok("init")
	c.ok("begin", "A")
	c.put("a", "new")
	c.put("b", "new")
	c.ok("end")
	var cli app
	cli.writer.Observe = func(point string) {
		if point == "sync:a" {
			c.put("b", "external")
		}
	}
	var buf bytes.Buffer
	code := cli.run(c.dir, []string{"undo", "A", "--json"}, nil, &buf, &buf)
	var result map[string]any
	if json.Unmarshal(buf.Bytes(), &result) != nil || code != 3 || result["execution"] != "INTERRUPTED" || result["tier"] == "BLOCKED" || result["pending"] != true || result["checkpoint"] == nil {
		t.Fatalf("partial write reported as zero-write block: %d %s", code, buf.String())
	}
	if c.read("a") != "old" || c.read("b") != "external" {
		t.Fatal("unexpected live images")
	}
	c.blocked("CONCURRENT_WRITE", "recover", "--restore")
	c.put("b", "new")
	c.ok("recover", "--restore")
	if c.read("a") != "new" {
		t.Fatal("partial write not restored")
	}
}

func crashUndo(t *testing.T, point string) checkout {
	t.Helper()
	c := newCheckout(t)
	c.put("x", "old")
	c.ok("init")
	c.feature("A", "x", "new")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCLICrash$")
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), "UA_TEST_CLI_CRASH="+point)
	if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 67 {
		t.Fatalf("missed crash point %q: %v: %s", point, err, out)
	}
	return c
}

func TestCLICrash(t *testing.T) {
	if point := os.Getenv("UA_TEST_CLI_CRASH"); point != "" {
		var cli app
		args := []string{"undo", "A", "--json"}
		if point == "destructive" {
			args = append(args, "--destructive")
			point = "metadata"
		}
		cli.writer.Observe = func(event string) {
			if event == point {
				os.Exit(67)
			}
		}
		os.Exit(cli.run(".", args, os.Stdin, os.Stdout, os.Stderr))
	}
	for _, point := range []string{"pinned", "committed", "metadata", "cleared"} {
		t.Run(point, func(t *testing.T) {
			c := crashUndo(t, point)
			status := c.ok("recover", "--status")
			pending := point == "committed" || point == "metadata"
			if status["pending"] != pending {
				t.Fatal(status)
			}
			if pending {
				c.blocked("UNSUPPORTED_STATE", "gc")
			}
			if point != "pinned" {
				if c.read("x") != "old" {
					t.Fatal("missed file commit")
				}
				c.ok("recover", "--restore")
			}
			if c.read("x") != "new" || c.ok("show", "A")["feature"].(map[string]any)["state"] != "CLOSED" {
				t.Fatal("not restored")
			}
			ops := c.ok("history")["history"].([]any)
			undos, restores := 0, 0
			for _, raw := range ops {
				op := raw.(map[string]any)
				switch op["kind"] {
				case "undo":
					undos++
				case "recover":
					restores++
					if op["parent"] != status["checkpoint"] {
						t.Fatal(op, status)
					}
				}
			}
			if (undos == 1) != (point == "metadata" || point == "cleared") || (restores == 1) != (point != "pinned") {
				t.Fatal(ops)
			}
			c.blocked("UNSUPPORTED_STATE", "redo", "A")
			c.ok("undo", "A")
			c.ok("redo", "A")
			if c.read("x") != "new" {
				t.Fatal("round trip after recovery")
			}
		})
	}
}

func TestInterruptedDestructiveUndo(t *testing.T) {
	c := crashUndo(t, "destructive")
	if c.ok("recover", "--status")["pending"] != true || c.read("x") != "old" {
		t.Fatal("lost in-flight undo")
	}
	c.ok("recover", "--restore")
	if c.read("x") != "new" || c.ok("show", "A")["feature"].(map[string]any)["state"] != "CLOSED" {
		t.Fatal("lost file or feature state during interrupted destructive undo")
	}
}

func TestExpireAbandonedPins(t *testing.T) {
	for _, point := range []string{"pinned", "committed"} {
		t.Run(point, func(t *testing.T) {
			c := crashUndo(t, point)
			if point == "committed" {
				c.ok("recover", "--restore")
			}
			refs := func() string { return c.git("for-each-ref", "--format=%(refname)", "refs/undoanything/recovery/") }
			if refs() == "" {
				t.Fatal("missing pre-operation pin")
			}
			db, err := sql.Open("sqlite", filepath.Join(c.dir, ".git/undoanything/metadata.db"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec("UPDATE operations SET created=0; UPDATE cache SET created=0"); err != nil {
				t.Fatal(err)
			}
			db.Close()
			c.ok("gc")
			if refs() != "" {
				t.Fatalf("unaccounted pin: %s", refs())
			}
		})
	}
}
