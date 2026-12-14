package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lynicis/undoanything/internal/domain"
	"github.com/lynicis/undoanything/internal/gitx"
)

const (
	statusPass         = "PASS"
	statusFail         = "FAIL"
	statusInconclusive = "INCONCLUSIVE"

	outcomeRegression     = "REGRESSION"
	outcomeChangedFailure = "CHANGED_FAILURE"
)

type diagnostic struct{ b bytes.Buffer }

func (d *diagnostic) Write(b []byte) (int, error) {
	n := min(len(b), 16384-d.b.Len())
	d.b.Write(b[:n])
	return len(b), nil
}

func command(ctx context.Context, dir string, argv []string) *exec.Cmd {
	// #nosec G204 -- Locally approved literal argv; no shell interpolation.
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd
}

// Assist runs only a user-selected headless command, never a command from the repository.
func Assist(dir string, argv []string, prompt []byte, timeout int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	cmd := command(ctx, dir, argv)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GIT_TERMINAL_PROMPT=0",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir),
	}
	cmd.Stdin = bytes.NewReader(prompt)
	var explanation diagnostic
	cmd.Stdout = &explanation
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", errors.New("AI harness timed out")
		}
		return "", fmt.Errorf("AI harness: %w", err)
	}
	return strings.TrimSpace(explanation.b.String()), nil
}

func execute(dir string, argv []string, timeout time.Duration) domain.Result {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := command(ctx, dir, argv)
	for _, e := range cmd.Environ() {
		if !strings.HasPrefix(e, "GIT_") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env,
		"GOPROXY=off", "GONOPROXY=none", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOTELEMETRY=off", "GIT_TERMINAL_PROMPT=0",
	)
	var log diagnostic
	cmd.Stdout = &log
	cmd.Stderr = &log
	err := cmd.Run()
	if ctx.Err() != nil {
		return domain.Result{Status: statusInconclusive, Output: "verification timed out"}
	}
	if err == nil {
		return domain.Result{Status: statusPass}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return domain.Result{Status: statusInconclusive, Output: strings.ReplaceAll(err.Error(), dir, "<sandbox>")}
	}
	text := strings.TrimSpace(strings.ReplaceAll(log.b.String(), dir, "<sandbox>"))
	if text == "" {
		text = err.Error()
	}
	return domain.Result{Status: statusFail, Output: text}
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
func Compare(plan *domain.Plan, baseline, candidate []domain.Result) {
	if len(baseline) == 0 || len(candidate) != len(baseline) {
		plan.Tier = domain.Unverified
		return
	}
	plan.Tier = domain.Verified
	for index, before := range baseline {
		after := candidate[index]
		outcome := compareOutcome(before, after)
		switch outcome {
		case outcomeRegression:
			plan.Tier = domain.Failed
			plan.Edges = append(plan.Edges, domain.Edge{
				From: fmt.Sprintf("check:%d", index+1), To: plan.Target, Evidence: domain.Demonstrated,
				PlanID: plan.ID, Detail: after.Output,
			})
		case outcomeChangedFailure:
			plan.Tier = domain.Failed
		case statusPass:
		default:
			if plan.Tier != domain.Failed {
				plan.Tier = domain.Unverified
			}
		}
		plan.Checks = append(plan.Checks, domain.Check{Baseline: before, Candidate: after, Outcome: outcome})
	}
}

func compareOutcome(before, after domain.Result) string {
	switch {
	case before.Status == statusPass && after.Status == statusFail:
		return outcomeRegression
	case before.Status == statusInconclusive || after.Status == statusInconclusive:
		return statusInconclusive
	case before.Status == statusFail && after.Status == statusFail:
		if before.Output != after.Output {
			return outcomeChangedFailure
		}
		return "PREEXISTING_FAILURE"
	default:
		return statusPass
	}
}
