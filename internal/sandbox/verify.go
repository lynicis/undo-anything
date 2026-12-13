package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"undoanything/internal/domain"
	"undoanything/internal/gitx"
)

type diagnostic struct{ b bytes.Buffer }

func (d *diagnostic) Write(b []byte) (int, error) {
	n := min(len(b), 16384-d.b.Len())
	d.b.Write(b[:n])
	return len(b), nil
}

func execute(dir string, argv []string, timeout time.Duration) domain.Result {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	for _, e := range cmd.Environ() {
		if !strings.HasPrefix(e, "GIT_") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "GOPROXY=off", "GONOPROXY=none", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOTELEMETRY=off", "GIT_TERMINAL_PROMPT=0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var log diagnostic
	cmd.Stdout = &log
	cmd.Stderr = &log
	err := cmd.Run()
	if ctx.Err() != nil {
		return domain.Result{Status: "INCONCLUSIVE", Output: "verification timed out"}
	}
	if err == nil {
		return domain.Result{Status: "PASS"}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return domain.Result{Status: "INCONCLUSIVE", Output: strings.ReplaceAll(err.Error(), dir, "<sandbox>")}
	}
	text := strings.TrimSpace(strings.ReplaceAll(log.b.String(), dir, "<sandbox>"))
	if text == "" {
		text = err.Error()
	}
	return domain.Result{Status: "FAIL", Output: text}
}
func Run(r *gitx.Repo, tree string, cfg Config) ([]domain.Result, error) {
	var results []domain.Result
	// A generator or formatter must not change what a subsequent check tests.
	for _, argv := range cfg.Verify {
		err := r.Detached(tree, func(dir string) error {
			results = append(results, execute(dir, argv, time.Duration(cfg.Timeout)*time.Second))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}
func Compare(p *domain.Plan, baseline, candidate []domain.Result) {
	if len(baseline) == 0 || len(candidate) != len(baseline) {
		p.Tier = domain.Unverified
		return
	}
	p.Tier = domain.Verified
	for i, b := range baseline {
		c := candidate[i]
		check := domain.Check{Baseline: b, Candidate: c, Outcome: "PASS"}
		switch {
		case b.Status == "PASS" && c.Status == "FAIL":
			check.Outcome = "REGRESSION"
			p.Tier = domain.Failed
			p.Edges = append(p.Edges, domain.Edge{From: fmt.Sprintf("check:%d", i+1), To: p.Target, Evidence: domain.Demonstrated, PlanID: p.ID, Detail: c.Output})
		case b.Status == "INCONCLUSIVE" || c.Status == "INCONCLUSIVE":
			check.Outcome = "INCONCLUSIVE"
		case b.Status == "FAIL" && c.Status == "FAIL":
			check.Outcome = "PREEXISTING_FAILURE"
			if b.Output != c.Output {
				check.Outcome = "CHANGED_FAILURE"
				p.Tier = domain.Failed
			}
		}
		if check.Outcome != "PASS" && p.Tier != domain.Failed {
			p.Tier = domain.Unverified
		}
		p.Checks = append(p.Checks, check)
	}
}
