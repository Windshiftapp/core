package services

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"windshift/internal/llm"
	"windshift/internal/models"
)

// AgentRunner drives a coding-agent subprocess over JSONL.
type AgentRunner struct {
	Command string
	Args    []string

	// Env is merged with per-run environment at spawn time.
	Env map[string]string

	InitialPrompt string

	// IdleEventType triggers graceful shutdown; defaults to "session_idle".
	IdleEventType string

	// ShutdownGrace is the time allowed to exit after the abort attempt.
	ShutdownGrace time.Duration
}

const (
	defaultAgentIdleEventType = "session_idle"
	defaultAgentShutdownGrace = 10 * time.Second
	maxAgentLine              = 1 << 20
)

func (r *AgentRunner) Run(ctx context.Context, input RunInput, emit EventSink) RunnerResult {
	if r.Command == "" {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: "agent runner: Command is required"}
	}
	if r.InitialPrompt == "" {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: "agent runner: InitialPrompt is required"}
	}
	idleEvent := r.IdleEventType
	if idleEvent == "" {
		idleEvent = defaultAgentIdleEventType
	}
	grace := r.ShutdownGrace
	if grace <= 0 {
		grace = defaultAgentShutdownGrace
	}

	cmdCtx, cancelCmd := context.WithCancel(context.Background())
	defer cancelCmd()

	cmd := exec.CommandContext(cmdCtx, r.Command, r.Args...) //nolint:gosec // G204: the runner supplies the executable and passes arguments directly.
	cmd.Env = buildAgentEnv(r.Env, input.Env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("agent stdin pipe: %v", err)}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("agent stdout pipe: %v", err)}
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("agent stderr pipe: %v", err)}
	}
	if err := cmd.Start(); err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("agent start: %v", err)}
	}

	var wgStderr sync.WaitGroup
	var stderrDrainErr error
	wgStderr.Add(1)
	go func() {
		defer wgStderr.Done()
		stderrDrainErr = drainPipe(stderr, "stderr", emit)
	}()

	promptCmd := map[string]any{"type": "prompt", "message": r.InitialPrompt}
	if err := writeJSONLine(stdin, promptCmd); err != nil {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("agent write prompt: %v", err)}
	}

	sawIdle := make(chan struct{}, 1)
	streamDone := make(chan struct{})
	var sawContractEvent atomic.Bool
	var streamErr error
	var outcome agentOutcome
	go func() {
		defer close(streamDone)
		streamErr = drainAgentStdout(stdout, idleEvent, emit, sawIdle, &sawContractEvent, &outcome)
	}()

	var canceledByCtx bool
	select {
	case <-sawIdle:
	case <-ctx.Done():
		canceledByCtx = true
	case <-streamDone:
	}

	if canceledByCtx || !isClosed(streamDone) {
		_ = writeJSONLine(stdin, map[string]any{"type": "abort"})
	}
	_ = stdin.Close()

	graceTimer := time.NewTimer(grace)
	defer graceTimer.Stop()
	waitDone := make(chan struct{})
	go func() {
		select {
		case <-graceTimer.C:
			cancelCmd()
		case <-waitDone:
		}
	}()
	wgStderr.Wait()
	<-streamDone
	waitErr := cmd.Wait()
	close(waitDone)

	if verdict := llm.EvaluateReview(outcome.toolCalls, llm.DefaultReviewFlagConfig()); verdict.Flagged {
		classes := make([]string, len(verdict.UnrecoveredClasses))
		for i, c := range verdict.UnrecoveredClasses {
			classes[i] = string(c)
		}
		if payload, err := json.Marshal(map[string]any{
			"reasons":    verdict.Reasons,
			"classes":    classes,
			"tool_calls": len(outcome.toolCalls),
		}); err == nil {
			_ = emit("review_flagged", string(payload))
		}
	}

	switch {
	case canceledByCtx:
		return RunnerResult{Status: models.AgentRunStatusCanceled, Error: ctx.Err().Error()}
	case waitErr == nil && !sawContractEvent.Load():
		return RunnerResult{
			Status: models.AgentRunStatusFailed,
			Error:  "agent subprocess exited without emitting a single JSONL contract event — is the configured agent image actually the windshift-agent image?",
		}
	case waitErr == nil && (streamErr != nil || stderrDrainErr != nil):
		return RunnerResult{
			Status: models.AgentRunStatusFailed,
			Error:  fmt.Sprintf("agent event stream degraded — output drain failed mid-run, trailing events discarded: %v", errors.Join(streamErr, stderrDrainErr)),
		}
	case waitErr == nil && outcome.finishOutcome == "blocked":
		return RunnerResult{
			Status: models.AgentRunStatusFailed,
			Error:  "agent blocked: " + outcome.finishSummary,
		}
	case waitErr == nil && outcome.lastError != "" && outcome.finishOutcome == "":
		return RunnerResult{
			Status: models.AgentRunStatusFailed,
			Error:  "agent error: " + outcome.lastError,
		}
	case waitErr == nil:
		return RunnerResult{Status: models.AgentRunStatusSucceeded, Summary: outcome.finishSummary}
	}

	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	return RunnerResult{
		Status: models.AgentRunStatusFailed,
		Error:  fmt.Sprintf("agent subprocess exited with code %d: %v", exitCode, waitErr),
	}
}

// DockerAgentRunner prepares a container for the JSONL subprocess driver.
type DockerAgentRunner struct {
	Image               string
	DockerBinary        string
	AllowedImages       []string
	AllowUnlabeledImage bool
	Env                 map[string]string
	ExtraArgs           []string
	InitialPrompt       string
	IdleEventType       string
	ShutdownGrace       time.Duration

	// Sandbox tunables. Empty / zero values fall back to the safe
	// defaults declared by sandboxDefaults below.
	Network   string // docker --network value
	PidsLimit int    // docker --pids-limit
	Memory    string // docker --memory + --memory-swap
	CPUs      string // docker --cpus
}

const (
	// AgentContractLabel identifies images that implement the coding-agent JSONL contract.
	AgentContractLabel = "org.windshift.agent-contract"
	// AgentContractVersion is the contract version spoken by this runner.
	AgentContractVersion = "v1"
)

// ValidateAgentContractImage verifies the selected coding-agent image before
// execution. It pulls an image that is not yet present locally, then inspects
// the label again.
func ValidateAgentContractImage(ctx context.Context, dockerBin, image string, allowUnlabeled bool) error {
	inspect := func() (string, error) {
		out, err := exec.CommandContext(ctx, dockerBin, "image", "inspect", //nolint:gosec // argv execution does not invoke a shell
			"--format", `{{index .Config.Labels "`+AgentContractLabel+`"}}`, image).Output()
		return strings.TrimSpace(string(out)), err
	}

	label, err := inspect()
	if err != nil {
		if out, pullErr := exec.CommandContext(ctx, dockerBin, "pull", image).CombinedOutput(); pullErr != nil { //nolint:gosec // argv execution does not invoke a shell
			return fmt.Errorf("pull image %s for agent-contract validation: %w: %s", image, pullErr, strings.TrimSpace(string(out)))
		}
		label, err = inspect()
		if err != nil {
			return fmt.Errorf("inspect image %s after pull for agent-contract validation: %w", image, err)
		}
	}

	switch {
	case label == AgentContractVersion:
		return nil
	case label == "" && allowUnlabeled:
		return nil
	case label == "":
		return fmt.Errorf("image %s does not carry the %s label", image, AgentContractLabel)
	default:
		return fmt.Errorf("image %s carries %s=%q, but the runner requires %q", image, AgentContractLabel, label, AgentContractVersion)
	}
}

var sandboxDefaults = struct {
	Network   string
	PidsLimit int
	Memory    string
	CPUs      string
}{
	Network:   "coding-agent-egress",
	PidsLimit: 512,
	Memory:    "4g",
	CPUs:      "2",
}

type sandboxConfig struct {
	Network   string
	PidsLimit int
	Memory    string
	CPUs      string
}

func baselineSandboxArgs(cfg sandboxConfig) []string {
	args := make([]string, 0, 10)
	args = append(args,
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--user=1000:1000",
		"--read-only",
		"--tmpfs=/tmp:rw,nosuid,nodev,size=256m,mode=1777",
	)

	network := cfg.Network
	if network == "" {
		network = sandboxDefaults.Network
	}
	args = append(args, "--network="+network)

	pids := cfg.PidsLimit
	if pids <= 0 {
		pids = sandboxDefaults.PidsLimit
	}
	args = append(args, fmt.Sprintf("--pids-limit=%d", pids))

	memory := cfg.Memory
	if memory == "" {
		memory = sandboxDefaults.Memory
	}
	args = append(args, "--memory="+memory, "--memory-swap="+memory)

	cpus := cfg.CPUs
	if cpus == "" {
		cpus = sandboxDefaults.CPUs
	}
	args = append(args, "--cpus="+cpus)

	return args
}

func (r *DockerAgentRunner) buildDockerArgs(input RunInput, envFilePath string) []string {
	args := []string{"run", "-i", "--rm"}
	args = append(args, baselineSandboxArgs(sandboxConfig{
		Network:   r.Network,
		PidsLimit: r.PidsLimit,
		Memory:    r.Memory,
		CPUs:      r.CPUs,
	})...)
	args = append(args, "--tmpfs=/home/agent:rw,nosuid,nodev,size=512m,mode=1777")

	if envFilePath != "" {
		args = append(args, "--env-file", envFilePath)
	}
	if input.WorkspacePath != "" {
		args = append(args, "-v", workspaceMountSpec(input.WorkspacePath))
	}
	args = append(args, r.ExtraArgs...)
	args = append(args, r.agentImage(input))
	return args
}

func (r *DockerAgentRunner) agentImage(input RunInput) string {
	if input.Image != "" {
		return input.Image
	}
	return r.Image
}

func (r *DockerAgentRunner) imageAllowed(image string) bool {
	if image == r.Image {
		return true
	}
	for _, allowed := range r.AllowedImages {
		if image == allowed {
			return true
		}
	}
	return false
}

func workspaceMountSpec(hostPath string) string {
	return fmt.Sprintf("%s:/workspace:Z", hostPath)
}

func (r *DockerAgentRunner) Run(ctx context.Context, input RunInput, emit EventSink) RunnerResult {
	image := r.agentImage(input)
	if image == "" {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: "docker agent runner: Image is required"}
	}
	if !r.imageAllowed(image) {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("docker agent runner: image %s is not in the runner image allowlist", image)}
	}
	bin := r.DockerBinary
	if bin == "" {
		bin = "docker"
	}
	if err := ValidateAgentContractImage(ctx, bin, image, r.AllowUnlabeledImage); err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: "docker agent runner: " + err.Error()}
	}

	envFile, cleanup, err := writeDockerEnvFile(r.Env, input.Env, input.RunID)
	if err != nil {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: fmt.Sprintf("docker agent runner: env file: %v", err)}
	}
	defer cleanup()

	initialPrompt := input.InitialPrompt
	if initialPrompt == "" {
		initialPrompt = r.InitialPrompt
	}
	inner := &AgentRunner{
		Command:       bin,
		Args:          r.buildDockerArgs(input, envFile),
		InitialPrompt: initialPrompt,
		IdleEventType: r.IdleEventType,
		ShutdownGrace: r.ShutdownGrace,
	}
	return inner.Run(ctx, RunInput{RunID: input.RunID}, emit)
}

func writeDockerEnvFile(static, perRun map[string]string, runID int) (path string, cleanup func(), err error) {
	merged := make(map[string]string, len(static)+len(perRun)+1)
	for k, v := range static {
		merged[k] = v
	}
	for k, v := range perRun {
		merged[k] = v
	}
	merged["AGENT_RUN_ID"] = fmt.Sprintf("%d", runID)

	f, ferr := os.CreateTemp("", "windshift-agent-env-*.env")
	if ferr != nil {
		return "", func() {}, ferr
	}
	path = f.Name()
	cleanup = func() { _ = os.Remove(path) }
	if err = f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, err
	}
	for k, v := range merged {
		line := k + "=" + v + "\n"
		if _, err = f.WriteString(line); err != nil {
			_ = f.Close()
			cleanup()
			return "", func() {}, err
		}
	}
	if err = f.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return path, cleanup, nil
}

func buildAgentEnv(static, perRun map[string]string) []string {
	merged := make(map[string]string, len(static)+len(perRun))
	for k, v := range static {
		merged[k] = v
	}
	for k, v := range perRun {
		merged[k] = v
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	return out
}

func writeJSONLine(w io.Writer, obj any) error {
	b, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

type agentOutcome struct {
	lastError     string
	finishOutcome string
	finishSummary string
	toolCalls     []llm.ToolCallOutcome
}

func (o *agentOutcome) observe(t string, parsed map[string]any) {
	switch t {
	case "error":
		if msg, ok := parsed["message"].(string); ok && msg != "" {
			o.lastError = msg
		} else {
			o.lastError = "agent reported an unspecified error"
		}
	case "finish":
		o.finishOutcome, _ = parsed["outcome"].(string)
		o.finishSummary, _ = parsed["summary"].(string)
	case "tool_done":
		tool, _ := parsed["tool"].(string)
		output, _ := parsed["output"].(string)
		o.toolCalls = append(o.toolCalls, llm.ToolCallOutcome{
			Tool:  tool,
			Class: llm.Classify(tool, output),
		})
	}
}

func drainAgentStdout(rd io.Reader, idleEvent string, emit EventSink, sawIdle chan<- struct{}, sawContractEvent *atomic.Bool, outcome *agentOutcome) error {
	scanner := bufio.NewScanner(rd)
	scanner.Buffer(make([]byte, 64*1024), maxAgentLine)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		var payload string
		var parsed map[string]any
		if json.Valid([]byte(line)) {
			payload = line
			_ = json.Unmarshal([]byte(line), &parsed)
		} else {
			b, _ := json.Marshal(map[string]string{"line": line})
			payload = string(b)
		}
		_ = emit("stdout", payload)
		t, _ := parsed["type"].(string)
		if t != "" {
			sawContractEvent.Store(true)
		}
		outcome.observe(t, parsed)
		if t == idleEvent {
			select {
			case sawIdle <- struct{}{}:
			default:
			}
		}
	}
	if err := scanner.Err(); err != nil {
		select {
		case sawIdle <- struct{}{}:
		default:
		}
		return drainRest(rd, "stdout", err, emit)
	}
	return nil
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
