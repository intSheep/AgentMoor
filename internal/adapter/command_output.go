package adapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrOutputLimit identifies a command stopped at a fixed output bound.
var ErrOutputLimit = errors.New("command output exceeds limit")

// CommandOutput records actual process observations, not model assertions.
// A failed start has ExitCode -1. Native commands may merge tool streams in
// their own event format; these are only this process's stdout and stderr.
type CommandOutput struct {
	Stdout, Stderr         []byte
	ExitCode               int
	StartedAt, CompletedAt time.Time
}

// RunCLIWithOutput runs a trusted executable with exactly the supplied env.
// It establishes no sandbox. Customer code must be invoked only inside the
// already verified guest; its environment must not include native model caps.
// Unlike RunCLIInput, this new path does not inherit any host variables.
func RunCLIWithOutput(ctx context.Context, exe, workspace string, env []string, input io.Reader, stdoutLimit, stderrLimit int64, args ...string) (CommandOutput, error) {
	return RunCLIWithOutputBudget(ctx, exe, workspace, env, input, stdoutLimit, stderrLimit, stdoutLimit+stderrLimit, args...)
}

// RunCLIWithOutputBudget additionally shares one byte budget across both
// streams. The returned prefixes stay within it even when both pipes fill.
func RunCLIWithOutputBudget(ctx context.Context, exe, workspace string, env []string, input io.Reader, stdoutLimit, stderrLimit, combinedLimit int64, args ...string) (CommandOutput, error) {
	result := CommandOutput{ExitCode: -1}
	if !filepath.IsAbs(exe) || !filepath.IsAbs(workspace) || stdoutLimit < 1 || stderrLimit < 1 || stdoutLimit > 64<<20 || stderrLimit > 64<<20 || combinedLimit < 1 || combinedLimit > stdoutLimit+stderrLimit {
		return result, fmt.Errorf("bounded command requires absolute paths and valid limits")
	}
	seen := map[string]bool{}
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" || seen[key] || strings.ContainsRune(entry, 0) {
			return result, fmt.Errorf("bounded command requires explicit unique environment names")
		}
		seen[key] = true
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, exe, args...)
	cmd.Dir, cmd.Stdin = workspace, input
	cmd.Env = append([]string{}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 3 * time.Second
	budget := &commandBudget{remaining: combinedLimit, cancel: cancel}
	out := &commandStream{remaining: stdoutLimit, budget: budget}
	errout := &commandStream{remaining: stderrLimit, budget: budget}
	cmd.Stdout, cmd.Stderr = out, errout
	result.StartedAt = time.Now().UTC()
	err := cmd.Start()
	if err == nil {
		err = cmd.Wait()
		// A command must not leave background members of its assigned group.
		// No host process lookup or caller-supplied PID participates here.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	result.CompletedAt = time.Now().UTC()
	result.Stdout, result.Stderr = out.buffer.Bytes(), errout.buffer.Bytes()
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if out.limited || errout.limited {
		return result, ErrOutputLimit
	}
	return result, err
}

type commandStream struct {
	buffer    bytes.Buffer
	remaining int64
	budget    *commandBudget
	limited   bool
}

type commandBudget struct {
	mu        sync.Mutex
	remaining int64
	cancel    context.CancelFunc
}

func (s *commandStream) Write(p []byte) (int, error) {
	s.budget.mu.Lock()
	defer s.budget.mu.Unlock()
	if s.limited {
		return 0, ErrOutputLimit
	}
	available := min(s.remaining, s.budget.remaining)
	if int64(len(p)) > available {
		n, _ := s.buffer.Write(p[:available])
		s.remaining -= int64(n)
		s.budget.remaining -= int64(n)
		s.limited = true
		s.budget.cancel()
		return n, ErrOutputLimit
	}
	n, err := s.buffer.Write(p)
	s.remaining -= int64(n)
	s.budget.remaining -= int64(n)
	return n, err
}
