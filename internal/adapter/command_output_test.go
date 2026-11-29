package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBoundedCommandCapturesActualStreamsAndExitWithCleanEnvironment(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	python, err = filepath.Abs(python)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "parent-must-not-be-inherited")
	t.Setenv("AGENTMOOR_TOKEN", "parent-platform-secret")
	result, err := RunCLIWithOutput(t.Context(), python, t.TempDir(), []string{"ONLY_ASSIGNED=yes"}, strings.NewReader("input-中文"), 4096, 4096,
		"-I", "-c", `import json,os,sys; print(json.dumps({"model": "OPENAI_API_KEY" in os.environ, "platform": "AGENTMOOR_TOKEN" in os.environ, "assigned":os.environ.get("ONLY_ASSIGNED"), "input":sys.stdin.read()})); print("actual stderr",file=sys.stderr); sys.exit(7)`)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || result.ExitCode != 7 || result.CompletedAt.Before(result.StartedAt) || result.StartedAt.IsZero() || string(result.Stderr) != "actual stderr\n" {
		t.Fatal(result, err)
	}
	var value struct {
		Model, Platform bool
		Assigned, Input string
	}
	if err := json.Unmarshal(result.Stdout, &value); err != nil || value.Model || value.Platform || value.Assigned != "yes" || value.Input != "input-中文" {
		t.Fatal(value, err)
	}
}

func TestBoundedCommandStopsOnEitherStreamOverflowAndCancellation(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			script := "while :; do printf '0123456789'; done"
			if stream == "stderr" {
				script += " >&2"
			}
			start := time.Now()
			result, err := RunCLIWithOutput(ctx, "/bin/sh", t.TempDir(), nil, nil, 64, 64, "-c", script)
			if !errors.Is(err, ErrOutputLimit) || len(result.Stdout) > 64 || len(result.Stderr) > 64 || time.Since(start) > 4*time.Second {
				t.Fatal(result.ExitCode, len(result.Stdout), len(result.Stderr), err)
			}
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := RunCLIWithOutput(ctx, "/bin/sh", t.TempDir(), []string{"PATH=/usr/bin:/bin"}, nil, 64, 64, "-c", "sleep 30 & wait")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 4*time.Second {
		t.Fatal(err, time.Since(start))
	}
}

func TestBoundedCommandSharesCombinedBudgetAcrossBothStreams(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := RunCLIWithOutputBudget(ctx, "/bin/sh", t.TempDir(), nil, nil, 64, 64, 64, "-c",
		"printf '0123456789012345678901234567890123456789'; printf '0123456789012345678901234567890123456789' >&2")
	if !errors.Is(err, ErrOutputLimit) || len(result.Stdout)+len(result.Stderr) != 64 {
		t.Fatal("individually bounded streams exceeded the shared budget", len(result.Stdout), len(result.Stderr), err)
	}
}
