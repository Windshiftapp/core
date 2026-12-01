package services

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"windshift/internal/models"
)

// DockerRunner runs a plain container and streams its output as events.
type DockerRunner struct {
	Image string

	// DockerBinary is the path to the docker CLI. Defaults to "docker"
	// from $PATH.
	DockerBinary string

	// Env provides defaults overridden by the run's environment.
	Env map[string]string

	// ExtraArgs are operator-supplied Docker options appended before the image.
	ExtraArgs []string

	// Sandbox tunables. Empty / zero values fall back to sandboxDefaults.
	Network   string // docker --network value
	PidsLimit int    // docker --pids-limit
	Memory    string // docker --memory + --memory-swap
	CPUs      string // docker --cpus

	// ShutdownGrace is the delay before the cancellation watchdog kills the CLI.
	ShutdownGrace time.Duration
}

func (r *DockerRunner) buildDockerArgs(input RunInput, envFilePath string) []string {
	args := []string{"run", "--rm"}
	args = append(args, baselineSandboxArgs(sandboxConfig{
		Network:   r.Network,
		PidsLimit: r.PidsLimit,
		Memory:    r.Memory,
		CPUs:      r.CPUs,
	})...)
	if envFilePath != "" {
		args = append(args, "--env-file", envFilePath)
	}
	if input.WorkspacePath != "" {
		args = append(args, "-v", workspaceMountSpec(input.WorkspacePath))
	}
	args = append(args, r.ExtraArgs...)
	args = append(args, r.Image)
	return args
}

// Run emits output as stdout and stderr events with JSON payloads.
func (r *DockerRunner) Run(ctx context.Context, input RunInput, emit EventSink) RunnerResult {
	if r.Image == "" {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: "docker runner: image is required"}
	}
	bin := r.DockerBinary
	if bin == "" {
		bin = "docker"
	}

	envFile, cleanup, err := writeDockerEnvFile(r.Env, input.Env, input.RunID)
	if err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("docker runner: env file: %v", err)}
	}
	defer cleanup()
	args := r.buildDockerArgs(input, envFile)

	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // G204: Docker binary is operator-configured; arguments are passed directly to Docker.
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("docker stdout pipe: %v", err)}
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("docker stderr pipe: %v", err)}
	}
	if err := cmd.Start(); err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("docker start: %v", err)}
	}

	var wg sync.WaitGroup
	var stdoutDrainErr, stderrDrainErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		stdoutDrainErr = drainPipe(stdout, "stdout", emit)
	}()
	go func() {
		defer wg.Done()
		stderrDrainErr = drainPipe(stderr, "stderr", emit)
	}()

	grace := r.ShutdownGrace
	if grace <= 0 {
		grace = defaultAgentShutdownGrace
	}
	watchdogDone := make(chan struct{})
	go func() {
		select {
		case <-watchdogDone:
			return
		case <-ctx.Done():
		}
		t := time.NewTimer(grace)
		defer t.Stop()
		select {
		case <-watchdogDone:
		case <-t.C:
			_ = cmd.Process.Kill()
		}
	}()
	wg.Wait()

	waitErr := cmd.Wait()
	close(watchdogDone)

	drainErr := errors.Join(stdoutDrainErr, stderrDrainErr)
	switch {
	case ctx.Err() != nil:
		return RunnerResult{Status: models.AgentRunStatusCanceled, Error: ctx.Err().Error()}
	case waitErr == nil && drainErr != nil:
		return RunnerResult{
			Status: models.AgentRunStatusFailed,
			Error:  fmt.Sprintf("docker run exited 0 but output drain failed (events truncated): %v", drainErr),
		}
	case waitErr == nil:
		return RunnerResult{Status: models.AgentRunStatusSucceeded}
	}

	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	return RunnerResult{
		Status: models.AgentRunStatusFailed,
		Error:  fmt.Sprintf("docker run exited with code %d: %v", exitCode, waitErr),
	}
}

func drainPipe(rd io.Reader, eventType string, emit EventSink) error {
	scanner := bufio.NewScanner(rd)
	const maxLine = 1 << 20
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		var payload string
		if json.Valid([]byte(line)) {
			payload = line
		} else {
			b, _ := json.Marshal(map[string]string{"line": line})
			payload = string(b)
		}
		_ = emit(eventType, payload)
	}
	if err := scanner.Err(); err != nil {
		return drainRest(rd, eventType, err, emit)
	}
	return nil
}

func drainRest(rd io.Reader, eventType string, scanErr error, emit EventSink) error {
	b, _ := json.Marshal(map[string]string{
		"line": fmt.Sprintf("[runner] %s scan aborted: %v — remaining output will be drained and discarded", eventType, scanErr),
	})
	_ = emit(eventType, string(b))
	discarded, _ := io.Copy(io.Discard, rd)
	return fmt.Errorf("%s scan: %w (%d trailing bytes discarded)", eventType, scanErr, discarded)
}
