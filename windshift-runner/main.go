// Command windshift-runner is the standalone remote-runner agent for the
// Windshift coding-agent harness (Initiative WI-141).
//
// On start it self-registers with the orchestrator using a pool registration
// token, exchanges it for a per-instance credential, then runs the shared
// services.RunWorker loop against the HTTP transport with a DockerAgentRunner
// core: claim a queued run for its pool, execute it in a throwaway container,
// report the result. It heartbeats on an interval to keep its lease alive and
// shuts down gracefully on SIGINT/SIGTERM (finishing any in-flight job first).
//
// Configuration is environment-only (operators bake it into the deployment):
//
//	WS_API_URL                   orchestrator base URL incl. API prefix (required, https://)
//	WSRUNNER_REGISTRATION_TOKEN  pool registration token, wsrt_… (required only at first
//	                             bootstrap — when no injected/persisted credential exists)
//	WSRUNNER_CREDENTIAL          per-instance credential, wsrc_… (optional; injected directly
//	                             for immutable deploys, skips registration entirely)
//	WSRUNNER_CREDENTIAL_FILE     path to persist/reuse the per-instance credential (default: <cache>/credential)
//	WSRUNNER_ALLOW_INSECURE      set to 1 to permit a plaintext http:// WS_API_URL (dev only)
//	WSRUNNER_NAME                runner display name (default: hostname)
//	WSRUNNER_IMAGE               windshift-agent container image (required to run jobs)
//	WSRUNNER_ALLOWED_IMAGES      comma-separated additional agent images that jobs may override to
//	WSRUNNER_ALLOW_UNLABELED_IMAGE  set to 1 to accept an agent image without the
//	                             org.windshift.agent-contract label (pre-WI-312 images)
//	WSRUNNER_DOCKER              docker binary (default: docker)
//	WSRUNNER_POLL_INTERVAL       claim poll interval when idle (default: 10s)
//	WSRUNNER_HEARTBEAT_INTERVAL  lease heartbeat interval (default: 30s)
//	WSRUNNER_INITIAL_PROMPT      optional fallback only; normal runs use JobSpec.initial_prompt
//
// Claimed JobSpecs are enriched by the control plane with per-run env,
// brokered tokens, repo instructions, and the server-managed initial prompt.
package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"windshift/internal/services"
	"windshift/internal/utils"
)

func main() {
	logger := log.New(os.Stderr, "windshift-runner ", log.LstdFlags|log.LUTC)

	baseURL := mustEnv(logger, "WS_API_URL")
	requireHTTPS(logger, baseURL)
	name := envOr("WSRUNNER_NAME", hostnameOr("windshift-runner"))
	image := os.Getenv("WSRUNNER_IMAGE")
	dockerBin := envOr("WSRUNNER_DOCKER", "docker")
	triageBin := envOr("WSRUNNER_TRIAGE_BIN", "windshift-triage")
	cacheRoot := envOr("WSRUNNER_CACHE_ROOT", "/var/lib/windshift-runner/cache")
	credFile := envOr("WSRUNNER_CREDENTIAL_FILE", filepath.Join(cacheRoot, "credential"))
	pollInterval := configuredPollInterval(logger)
	heartbeatInterval := envDuration(logger, "WSRUNNER_HEARTBEAT_INTERVAL", 30*time.Second)
	initialPrompt := os.Getenv("WSRUNNER_INITIAL_PROMPT")

	if image == "" {
		logger.Println("warning: WSRUNNER_IMAGE is unset; claimed jobs will fail until it is configured")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	preflightAPIURL(ctx, logger, baseURL)

	services.EnsureAgentNetwork(ctx, logger.Printf, dockerBin, "")

	preflightAgentImage(ctx, logger, dockerBin, image)

	client := loadOrRegister(ctx, logger, baseURL, credFile, name)
	client.PollInterval = pollInterval
	client.Logger = logger

	go heartbeatLoop(ctx, client, heartbeatInterval, logger)

	kindRunner := &services.KindDispatchRunner{
		CodingAgent: &services.DockerAgentRunner{
			Image:               image,
			DockerBinary:        dockerBin,
			AllowedImages:       splitNonEmpty(os.Getenv("WSRUNNER_ALLOWED_IMAGES")),
			AllowUnlabeledImage: envOr("WSRUNNER_ALLOW_UNLABELED_IMAGE", "") == "1",
			InitialPrompt:       initialPrompt,
		},
		Container: &services.ContainerImageRunner{DockerBinary: dockerBin},
	}

	runner := &services.TriageRunner{
		Inner:     kindRunner,
		TriageBin: triageBin,
		CacheRoot: cacheRoot,
		APIBase:   baseURL,
		Logger:    logger,
	}

	logger.Printf("worker started (poll=%s heartbeat=%s image=%q triage=%q cache=%q)",
		pollInterval, heartbeatInterval, image, triageBin, cacheRoot)
	services.RunWorker(ctx, client, runner, logger)
	logger.Println("shut down")
}

func configuredPollInterval(logger *log.Logger) time.Duration {
	return envDuration(logger, "WSRUNNER_POLL_INTERVAL", services.DefaultRunnerPollInterval)
}

func heartbeatLoop(ctx context.Context, client *services.HTTPOrchestratorClient, interval time.Duration, logger *log.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := client.Heartbeat(ctx, 0); err != nil && ctx.Err() == nil {
				logger.Printf("heartbeat: %v", err)
			}
		}
	}
}

func requireHTTPS(logger *log.Logger, baseURL string) {
	if strings.HasPrefix(strings.ToLower(baseURL), "https://") {
		return
	}
	if envOr("WSRUNNER_ALLOW_INSECURE", "") == "1" {
		logger.Printf("warning: WS_API_URL is not https; allowed only because WSRUNNER_ALLOW_INSECURE=1")
		return
	}
	logger.Fatalf("WS_API_URL must be https:// (got %q); set WSRUNNER_ALLOW_INSECURE=1 to override in development", baseURL)
}

func loadOrRegister(ctx context.Context, logger *log.Logger, baseURL, credFile, name string) *services.HTTPOrchestratorClient {
	if injected := strings.TrimSpace(os.Getenv("WSRUNNER_CREDENTIAL")); injected != "" {
		if client, ok := useCredential(ctx, logger, baseURL, injected, "WSRUNNER_CREDENTIAL"); ok {
			return client
		}
	}
	if stored := readCredential(credFile); stored != "" {
		if client, ok := useCredential(ctx, logger, baseURL, stored, credFile); ok {
			return client
		}
	}

	if err := probeCredentialPath(credFile); err != nil {
		logger.Fatalf("credential path %s is not writable (%v); refusing to register so the single-use "+
			"registration token is not consumed and lost. Fix the path and restart. On Fedora/RHEL this is "+
			"typically an SELinux denial on the mounted volume — run the container with "+
			"--security-opt label=disable or mount the volume with :Z; for a systemd install check the "+
			"directory exists and is owned by the runner user.", credFile, err)
	}
	regToken := mustEnv(logger, "WSRUNNER_REGISTRATION_TOKEN")
	reg, err := services.RegisterRunner(ctx, baseURL, regToken, name, nil)
	if err != nil {
		logger.Fatalf("register with %s: %v", baseURL, err)
	}
	logger.Printf("registered as instance %d in pool %d (name %q)", reg.InstanceID, reg.PoolID, name)
	if err := writeCredential(credFile, reg.Credential); err != nil {
		logger.Printf("ERROR: could not persist credential to %s: %v — the registration token is now consumed; "+
			"this runner works until restarted, then needs a NEW token. Fix the path before restarting.", credFile, err)
	}
	return services.NewHTTPOrchestratorClient(baseURL, reg.Credential, nil)
}

func useCredential(ctx context.Context, logger *log.Logger, baseURL, credential, source string) (*services.HTTPOrchestratorClient, bool) {
	client := services.NewHTTPOrchestratorClient(baseURL, credential, nil)
	err := client.Heartbeat(ctx, 0)
	switch {
	case err == nil:
		logger.Printf("using runner credential from %s", source)
		return client, true
	case services.IsAuthRejection(err):
		logger.Printf("runner credential from %s was rejected (%v); re-registering", source, err)
		return nil, false
	default:
		logger.Printf("runner credential from %s: control plane unreachable (%v); proceeding, worker will retry", source, err)
		return client, true
	}
}

func probeCredentialPath(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	probe := path + ".probe"
	if err := os.WriteFile(probe, []byte("probe\n"), 0o600); err != nil {
		return err
	}
	return os.Remove(probe)
}

func preflightAPIURL(ctx context.Context, logger *log.Logger, baseURL string) {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" {
		logger.Fatalf("WS_API_URL %q is not a valid URL: %v", baseURL, err)
	}
	if !strings.HasSuffix(strings.TrimRight(parsed.Path, "/"), "/api") {
		logger.Printf("warning: WS_API_URL %q does not end in /api — the runner control plane is mounted "+
			"under /api (e.g. https://windshift.example.com/api)", baseURL)
	}

	versionURL := strings.TrimRight(baseURL, "/") + "/version"
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, versionURL, http.NoBody)
	if err != nil {
		logger.Fatalf("WS_API_URL preflight: %v", err)
	}
	resp, err := utils.NewHTTPClient(10 * time.Second).Do(req)
	if err != nil {
		logger.Printf("warning: WS_API_URL preflight: %s unreachable (%v); continuing — the worker retries, "+
			"but verify the URL and network if this persists", versionURL, err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response body
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var doc struct {
		Version string `json:"version"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &doc) != nil || doc.Version == "" {
		logger.Fatalf("WS_API_URL preflight: GET %s returned %q, not the Windshift version document. "+
			"WS_API_URL must be the orchestrator base URL INCLUDING the /api suffix "+
			"(e.g. https://windshift.example.com/api) — not the bare host and not the /rest/api/v1 REST base. Got %q.",
			versionURL, resp.Status, baseURL)
	}
	logger.Printf("control plane ok: %s (server version %s)", baseURL, doc.Version)
}

const (
	agentContractLabel   = services.AgentContractLabel
	agentContractVersion = services.AgentContractVersion
)

func preflightAgentImage(ctx context.Context, logger *log.Logger, dockerBin, image string) {
	if image == "" {
		return
	}
	inspect := func() (string, error) {
		out, err := exec.CommandContext(ctx, dockerBin, "image", "inspect", //nolint:gosec // G204: operator-controlled argv
			"--format", `{{index .Config.Labels "`+agentContractLabel+`"}}`, image).Output()
		return strings.TrimSpace(string(out)), err
	}
	label, err := inspect()
	if err != nil {
		logger.Printf("agent image %s not present locally; pulling for the contract-label check...", image)
		if out, pullErr := exec.CommandContext(ctx, dockerBin, "pull", image).CombinedOutput(); pullErr != nil { //nolint:gosec // G204: operator-controlled argv
			logger.Printf("warning: could not pull %s (%v: %s); skipping the agent-contract check — the first claim will retry the pull",
				image, pullErr, strings.TrimSpace(string(out)))
			return
		}
		if label, err = inspect(); err != nil {
			logger.Printf("warning: could not inspect %s after pull (%v); skipping the agent-contract check", image, err)
			return
		}
	}
	switch {
	case label == agentContractVersion:
		logger.Printf("agent image ok: %s (contract %s)", image, label)
	case label == "" && envOr("WSRUNNER_ALLOW_UNLABELED_IMAGE", "") == "1":
		logger.Printf("warning: agent image %s does not carry the %s label; accepted because WSRUNNER_ALLOW_UNLABELED_IMAGE=1", image, agentContractLabel)
	case label == "":
		logger.Fatalf("agent image %s does not carry the %s label — is WSRUNNER_IMAGE pointing at the right image? "+
			"It must be the windshift-agent image (NOT the ws-carrier CLI image). For an agent image built before "+
			"the label existed, set WSRUNNER_ALLOW_UNLABELED_IMAGE=1.", image, agentContractLabel)
	default:
		logger.Fatalf("agent image %s carries %s=%q, but this runner speaks contract %q — upgrade the runner or pin a matching image",
			image, agentContractLabel, label, agentContractVersion)
	}
}

func readCredential(path string) string {
	b, err := os.ReadFile(path) //nolint:gosec // G304: operator-controlled path

	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeCredential(path, credential string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(credential+"\n"), 0o600)
}

func mustEnv(logger *log.Logger, key string) string {
	v := os.Getenv(key)
	if v == "" {
		logger.Fatalf("required environment variable %s is not set", key)
	}
	return v
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func splitNonEmpty(value string) []string {
	var values []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			values = append(values, part)
		}
	}
	return values
}

func envDuration(logger *log.Logger, key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		logger.Fatalf("invalid %s=%q: %v", key, v, err)
	}
	return d
}

func hostnameOr(fallback string) string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return fallback
}
