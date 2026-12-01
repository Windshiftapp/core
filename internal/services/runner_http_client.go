package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"windshift/internal/utils"
)

// HTTPStatusError carries the status and a bounded response body for a failed
// control-plane request.
type HTTPStatusError struct {
	StatusCode int
	URL        string
	Body       string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("POST %s: status %d: %s", e.URL, e.StatusCode, e.Body)
}

// IsAuthRejection recognizes HTTP 401 and 403 responses.
func IsAuthRejection(err error) bool {
	var se *HTTPStatusError
	if errors.As(err, &se) {
		return se.StatusCode == http.StatusUnauthorized || se.StatusCode == http.StatusForbidden
	}
	return false
}

// RegisterRequest is the body of POST /runner/register.
type RegisterRequest struct {
	RegistrationToken string `json:"registration_token"`
	Name              string `json:"name,omitempty"`
}

// RegisterResponse is returned from POST /runner/register. Credential is the
// per-instance runner credential, shown exactly once.
type RegisterResponse struct {
	Credential string `json:"credential"`
	InstanceID int    `json:"instance_id"`
	PoolID     int    `json:"pool_id"`
}

// ClaimResponse is returned from POST /runner/claim. Job is nil when no work
// is available for the runner's pool.
type ClaimResponse struct {
	Job *JobSpec `json:"job"`
}

// EmitRequest is the body of POST /runner/runs/{id}/events.
type EmitRequest struct {
	Type        string `json:"type"`
	PayloadJSON string `json:"payload_json"`
}

// ReportRequest is the body of POST /runner/runs/{id}/result.
type ReportRequest struct {
	Status      string `json:"status"`
	Error       string `json:"error,omitempty"`
	ContainerID string `json:"container_id,omitempty"`
	Branch      string `json:"branch,omitempty"`
	BaseCommit  string `json:"base_commit,omitempty"`
	Summary     string `json:"summary,omitempty"` // Agent finish summary used in the PR note.
	// Repos carries push results for multi-repo runs; single-repo runs use Branch and BaseCommit.
	Repos []ReportRepo `json:"repos,omitempty"`
}

// ReportRepo is one repository's push result.
type ReportRepo struct {
	RepoSlug   string `json:"repo_slug"`
	Branch     string `json:"branch,omitempty"`
	BaseCommit string `json:"base_commit,omitempty"`
}

// HeartbeatResponse carries run IDs to cancel and the pool's queued-run count.
type HeartbeatResponse struct {
	Abort      []int `json:"abort,omitempty"`
	QueueDepth int   `json:"queue_depth"`
}

// DefaultRunnerPollInterval balances idle traffic with job pickup latency.
const DefaultRunnerPollInterval = 10 * time.Second

// HTTPOrchestratorClient is the shared worker loop's remote transport.
type HTTPOrchestratorClient struct {
	baseURL    string
	credential string
	hc         *http.Client

	// PollInterval overrides the idle and retry delay when positive.
	PollInterval time.Duration
	// Logger, when set, receives claim failures and report retries.
	Logger *log.Logger

	mu       sync.Mutex
	inflight map[int]context.CancelFunc
}

// NewHTTPOrchestratorClient takes a baseURL that includes the orchestrator's
// API prefix. A nil hc uses the default runner client.
func NewHTTPOrchestratorClient(baseURL, credential string, hc *http.Client) *HTTPOrchestratorClient {
	if hc == nil {
		hc = utils.NewHTTPClient(60 * time.Second)
	}
	return &HTTPOrchestratorClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		credential: credential,
		hc:         hc,
		inflight:   map[int]context.CancelFunc{},
	}
}

// RegisterRunner exchanges a pool registration token for an instance credential.
func RegisterRunner(ctx context.Context, baseURL, registrationToken, name string, hc *http.Client) (*RegisterResponse, error) {
	if hc == nil {
		hc = utils.NewHTTPClient(30 * time.Second)
	}
	var out RegisterResponse
	if err := doJSON(ctx, hc, strings.TrimRight(baseURL, "/")+"/runner/register", "",
		RegisterRequest{RegistrationToken: registrationToken, Name: name}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Claim polls until work is available or ctx is canceled.
func (c *HTTPOrchestratorClient) Claim(ctx context.Context) (*ClaimedJob, error) {
	interval := c.pollInterval()
	for {
		select {
		case <-ctx.Done():
			return nil, nil
		default:
		}
		var out ClaimResponse
		if err := doJSON(ctx, c.hc, c.baseURL+"/runner/claim", c.credential, nil, &out); err != nil {
			if c.Logger != nil && ctx.Err() == nil {
				c.Logger.Printf("runner: claim: %v", err)
			}
		} else if out.Job != nil {
			runCtx, cancel := context.WithCancel(ctx)
			c.register(out.Job.RunID, cancel)
			return &ClaimedJob{Spec: *out.Job, Ctx: runCtx}, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(interval):
		}
	}
}

func (c *HTTPOrchestratorClient) pollInterval() time.Duration {
	if c.PollInterval > 0 {
		return c.PollInterval
	}
	return DefaultRunnerPollInterval
}

// Emit implements OrchestratorClient.
func (c *HTTPOrchestratorClient) Emit(ctx context.Context, runID int, eventType, payloadJSON string) error {
	return doJSON(ctx, c.hc, fmt.Sprintf("%s/runner/runs/%d/events", c.baseURL, runID), c.credential,
		EmitRequest{Type: eventType, PayloadJSON: payloadJSON}, nil)
}

const (
	reportRetryBudget    = 2 * time.Minute
	reportAttemptTimeout = 30 * time.Second
)

// Report sends the terminal result even when the run context is canceled.
func (c *HTTPOrchestratorClient) Report(ctx context.Context, runID int, result RunnerResult) error {
	c.mu.Lock()
	if cancel := c.inflight[runID]; cancel != nil {
		cancel()
	}
	delete(c.inflight, runID)
	c.mu.Unlock()

	req := ReportRequest{
		Status:      result.Status,
		Error:       result.Error,
		ContainerID: result.ContainerID,
		Branch:      result.Branch,
		BaseCommit:  result.BaseCommit,
		Summary:     result.Summary,
	}
	for _, rr := range result.Repos {
		req.Repos = append(req.Repos, ReportRepo(rr))
	}
	base := context.WithoutCancel(ctx)
	url := fmt.Sprintf("%s/runner/runs/%d/result", c.baseURL, runID)
	deadline := time.Now().Add(reportRetryBudget)
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		rctx, rcancel := context.WithTimeout(base, reportAttemptTimeout)
		err := doJSON(rctx, c.hc, url, c.credential, req, nil)
		rcancel()
		if err == nil {
			return nil
		}
		var se *HTTPStatusError
		if errors.As(err, &se) && se.StatusCode >= 400 && se.StatusCode < 500 {
			return err
		}
		if !time.Now().Add(backoff).Before(deadline) {
			return fmt.Errorf("report run %d: giving up after %d attempt(s): %w", runID, attempt, err)
		}
		if c.Logger != nil {
			c.Logger.Printf("runner: report run=%d attempt %d failed, retrying in %s: %v", runID, attempt, backoff, err)
		}
		time.Sleep(backoff)
		backoff *= 2
		if backoff > reportAttemptTimeout {
			backoff = reportAttemptTimeout
		}
	}
}

func (c *HTTPOrchestratorClient) register(runID int, cancel context.CancelFunc) {
	c.mu.Lock()
	c.inflight[runID] = cancel
	c.mu.Unlock()
}

// Heartbeat renews the runner lease and cancels runs flagged by the orchestrator.
func (c *HTTPOrchestratorClient) Heartbeat(ctx context.Context, _ int) error {
	var resp HeartbeatResponse
	if err := doJSON(ctx, c.hc, c.baseURL+"/runner/heartbeat", c.credential, nil, &resp); err != nil {
		return err
	}
	for _, id := range resp.Abort {
		c.mu.Lock()
		cancel := c.inflight[id]
		c.mu.Unlock()
		if cancel != nil {
			if c.Logger != nil {
				c.Logger.Printf("runner: aborting run %d (canceled by orchestrator)", id)
			}
			cancel()
		}
	}
	return nil
}

func doJSON(ctx context.Context, hc *http.Client, url, bearer string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, rdr)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &HTTPStatusError{StatusCode: resp.StatusCode, URL: url, Body: strings.TrimSpace(string(msg))}
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

var _ OrchestratorClient = (*HTTPOrchestratorClient)(nil)
