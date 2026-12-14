package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
)

func setup(t *testing.T) *gitx.Repo {
	t.Helper()
	d := t.TempDir()
	if err := exec.Command("git", "init", "-q", d).Run(); err != nil {
		t.Fatal(err)
	}
	r, err := gitx.Open(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(r.Data, 0700); err != nil {
		t.Fatal(err)
	}
	return r
}
func TestSandbox(t *testing.T) {
	r := setup(t)
	file := filepath.Join(r.Root, "x")
	if err := os.WriteFile(file, []byte("value\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	tree, _, err := r.Capture(1024)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, []byte("live"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Timeout: 2, Verify: [][]string{{"sh", "-c", `test "$1" = '$(touch injected)' && test -x x && test "$(wc -c < x | tr -d ' ')" = 7 && ! git symbolic-ref -q HEAD && test "$GOPROXY" = off && echo changed > x`, "test", "$(touch injected)"}, {"sh", "-c", "echo bad-check >&2; exit 3"}, {"does-not-exist-choose-inconclusive"}}}
	results, err := Run(r, tree, cfg)
	if err != nil || len(results) != 3 || results[0].Status != "PASS" || results[1].Status != "FAIL" || !strings.Contains(results[1].Output, "bad-check") || results[2].Status != "INCONCLUSIVE" {
		t.Fatal(results, err)
	}
	if b, _ := os.ReadFile(file); string(b) != "live" {
		t.Fatal("sandbox touched checkout")
	}
	if list, _ := r.Text("worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Fatal(list)
	}
	if dirs, _ := os.ReadDir(filepath.Join(r.Data, "sandbox")); len(dirs) != 0 {
		t.Fatal(dirs)
	}
}
func TestBounded(t *testing.T) {
	start := time.Now()
	got := execute(t.TempDir(), []string{"sh", "-c", "sleep 10 & wait"}, 50*time.Millisecond)
	if got.Status != "INCONCLUSIVE" || time.Since(start) > 3*time.Second {
		t.Fatal(got)
	}
	got = execute(t.TempDir(), []string{"sh", "-c", "yes message | head -c 100000; exit 1"}, time.Second)
	if len(got.Output) > 16384 || len(got.Output) < 100 {
		t.Fatal(len(got.Output))
	}
}
func TestComparison(t *testing.T) {
	for _, tc := range []struct{ base, after, tier string }{{"PASS", "FAIL", domain.Failed}, {"PASS", "PASS", domain.Verified}, {"FAIL", "FAIL", domain.Unverified}, {"FAIL", "PASS", domain.Verified}, {"INCONCLUSIVE", "PASS", domain.Unverified}, {"PASS", "INCONCLUSIVE", domain.Unverified}} {
		p := domain.Plan{Target: "A", Tier: domain.Unverified}
		Compare(&p, []domain.Result{{Status: tc.base}}, []domain.Result{{Status: tc.after}})
		if p.Tier != tc.tier {
			t.Errorf("%+v -> %+v", tc, p)
		}
	}
}
func TestDifferentFailures(t *testing.T) {
	p := domain.Plan{Target: "A"}
	Compare(&p, []domain.Result{{Status: "FAIL", Output: "one failed test"}}, []domain.Result{{Status: "FAIL", Output: "another failed test"}})
	if p.Tier != domain.Failed || p.Checks[0].Outcome != "CHANGED_FAILURE" || len(p.Edges) > 0 {
		t.Fatalf("misclassified distinct failures: %+v", p)
	}
}
func TestConfig(t *testing.T) {
	r := setup(t)
	cfg, err := Load(r)
	if err != nil || cfg.MaxBytes != 5242880 || cfg.Context != 3 || cfg.RetentionDays != 30 {
		t.Fatal(cfg, err)
	}
	d := filepath.Join(r.Root, ".undoanything")
	if err = os.Mkdir(d, 0755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(d, "config.toml")
	for _, bad := range []string{`verify="go test"`, `verify=[[]]`, `verify=[[""]]`, `timeout_seconds=0`, `max_file_bytes=-1`, `other=true`, `context_lines=-1`, `analyzers=["unknown"]`} {
		if err = os.WriteFile(f, []byte(bad), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(r); err == nil {
			t.Error("accepted ", bad)
		}
	}
	if err = os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("/dev/null", f); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(r); err == nil {
		t.Fatal("accepted symlink config")
	}
}
