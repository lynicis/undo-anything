package eval

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	json "github.com/bytedance/sonic"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/engine"
	"github.com/lynicis/undoanything/internal/gitx"
)

func BenchmarkRepository(b *testing.B) {
	bin := filepath.Join(b.TempDir(), "undoanything")
	if out, err := exec.Command("go", "build", "-o", bin, "../cmd/undoanything").CombinedOutput(); err != nil {
		b.Fatal(err, string(out))
	}
	d := b.TempDir()
	run := func(name string, args ...string) string {
		b.Helper()
		c := exec.Command(name, args...)
		c.Dir = d
		out, err := c.CombinedOutput()
		if err != nil {
			b.Fatal(err, string(out))
		}
		return string(out)
	}
	run("git", "init", "-q")
	write := func(n int, tag byte) {
		for i := range n {
			path := filepath.Join(d, fmt.Sprintf("file-%05d", i))
			text := fmt.Sprintf("%05d:%c\n", i, tag) + strings.Repeat("value\n", 1665) + "x\n"
			if err := os.WriteFile(path, []byte(text), 0644); err != nil {
				b.Fatal(err)
			}
		}
	}
	write(10000, 'A')
	run("git", "add", ".")
	run("git", "-c", "user.name=test", "-c", "user.email=test@invalid", "commit", "-qm", "fixture")
	run(bin, "init")
	run(bin, "begin", "feature")
	write(100, 'B')
	run(bin, "end")
	r, err := gitx.Open(d)
	if err != nil {
		b.Fatal(err)
	}
	// Force the three-way path rather than the immediate-undo shortcut.
	var feature struct {
		Segments []domain.Segment `json:"segments"`
	}
	if err := json.Unmarshal([]byte(run(bin, "show", "feature", "--json")), &feature); err != nil || len(feature.Segments) != 1 {
		b.Fatal(err)
	}
	seg := feature.Segments[0]
	blob, err := r.Store([]byte("independent edit"))
	if err != nil {
		b.Fatal(err)
	}
	add := map[string]domain.Entry{"independent": {OID: blob, Mode: "100644"}}
	current, err := r.Tree(seg.Post, add)
	if err != nil {
		b.Fatal(err)
	}
	expected, err := r.Tree(seg.Pre, add)
	if err != nil {
		b.Fatal(err)
	}
	merge := func(b *testing.B) {
		p, err := engine.Inverse(r, current, feature.Segments)
		if err != nil || p.After != expected || len(p.Paths) != 100 {
			b.Fatalf("incorrect three-way result: %+v %v", p, err)
		}
	}
	merge(b)
	objects := run("git", "count-objects")
	b.Run("Startup", func(b *testing.B) {
		for b.Loop() {
			run(bin, "--version")
		}
	})
	b.Run("Snapshot", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := r.Capture(5 << 20); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ThreeWayInverse", func(b *testing.B) {
		for b.Loop() {
			merge(b)
		}
	})
	b.Run("DryRunIncludingStartupAndSnapshot", func(b *testing.B) {
		for b.Loop() {
			run(bin, "undo", "feature", "--dry-run", "--json")
		}
	})
	if got := run("git", "count-objects"); got != objects {
		b.Fatalf("same-content replay changed loose object count: %s -> %s", objects, got)
	}
}
