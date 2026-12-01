package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/sanitize"
	"windshift/internal/services"
)

const runnerControlMaxBodyBytes = 1 << 20

const (
	runnerControlRequestsPerSecond = 20
	runnerControlBurst             = 100
	runnerLimiterEntryTTL          = 10 * time.Minute
)

type runnerRateLimitEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type runnerInstanceRateLimiter struct {
	mu        sync.Mutex
	entries   map[int]*runnerRateLimitEntry
	rate      rate.Limit
	burst     int
	now       func() time.Time
	lastSweep time.Time
}

func newRunnerInstanceRateLimiter(r rate.Limit, burst int) *runnerInstanceRateLimiter {
	now := time.Now
	return &runnerInstanceRateLimiter{
		entries: make(map[int]*runnerRateLimitEntry),
		rate:    r,
		burst:   burst,
		now:     now,
	}
}

func (l *runnerInstanceRateLimiter) Allow(instanceID int) bool {
	if l == nil || l.burst <= 0 {
		return true
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= runnerLimiterEntryTTL {
		for id, entry := range l.entries {
			if now.Sub(entry.lastSeen) > runnerLimiterEntryTTL {
				delete(l.entries, id)
			}
		}
		l.lastSweep = now
	}
	entry := l.entries[instanceID]
	if entry == nil {
		entry = &runnerRateLimitEntry{limiter: rate.NewLimiter(l.rate, l.burst)}
		l.entries[instanceID] = entry
	}
	entry.lastSeen = now
	return entry.limiter.Allow()
}

// RunnerControlHandler serves runner and pool administration requests.
type RunnerControlHandler struct {
	registry *services.RunnerRegistryService
	runs     *repository.AgentRunRepository
	runSvc   *services.RunService
	caps     *repository.ActionRepository
	limiter  *runnerInstanceRateLimiter
	now      func() time.Time
	baseURL  string
}

// NewRunnerControlHandler accepts nil services when the harness is disabled.
func NewRunnerControlHandler(registry *services.RunnerRegistryService, runs *repository.AgentRunRepository, runSvc *services.RunService, caps *repository.ActionRepository, now func() time.Time, baseURL string) *RunnerControlHandler {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &RunnerControlHandler{
		registry: registry,
		runs:     runs,
		runSvc:   runSvc,
		caps:     caps,
		limiter:  newRunnerInstanceRateLimiter(runnerControlRequestsPerSecond, runnerControlBurst),
		now:      now,
		baseURL:  baseURL,
	}
}

func (h *RunnerControlHandler) poolMaxConcurrent(poolID int) (int, error) {
	if h.caps == nil {
		return 0, fmt.Errorf("runner capability repository is not configured")
	}
	capRow, err := h.caps.GetCapabilityByID(poolID)
	if errors.Is(err, repository.ErrNotFound) || capRow == nil {
		return 0, services.ErrRunnerPoolUnavailable
	}
	if err != nil {
		return 0, fmt.Errorf("load runner pool capability: %w", err)
	}
	if capRow.CapabilityType != models.CapabilityRunnerPool || !capRow.IsEnabled {
		return 0, services.ErrRunnerPoolUnavailable
	}
	var cfg models.RunnerPoolConfig
	if err := json.Unmarshal([]byte(capRow.Config), &cfg); err != nil {
		return 0, fmt.Errorf("decode runner pool capability config: %w", err)
	}
	if cfg.MaxConcurrentRuns < 0 {
		return 0, fmt.Errorf("runner pool capability has negative max_concurrent_runs")
	}
	return cfg.MaxConcurrentRuns, nil
}

// Register exchanges a pool token from the body for an instance credential.
func (h *RunnerControlHandler) Register(w http.ResponseWriter, r *http.Request) {
	if h.registry == nil {
		respondServiceUnavailable(w, r, "coding-agent harness is disabled on this server")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, runnerControlMaxBodyBytes)
	var req services.RegisterRequest
	if err := newJSONDecoder(w, r).Decode(&req); err != nil {
		respondBadRequest(w, r, "invalid request body")
		return
	}
	sanitize.Apply(&req.Name, sanitize.PlainTextField)
	cred, inst, err := h.registry.Register(r.Context(), req.RegistrationToken, req.Name)
	if err != nil {
		respondUnauthorized(w, r)
		return
	}
	respondJSONCreated(w, services.RegisterResponse{
		Credential: cred,
		InstanceID: inst.ID,
		PoolID:     inst.PoolCapabilityID,
	})
}

// Claim returns a job for the runner or an empty claim when none is assigned.
func (h *RunnerControlHandler) Claim(w http.ResponseWriter, r *http.Request) {
	inst, ok := h.requireRunner(w, r)
	if !ok {
		return
	}
	maxRuns, err := h.poolMaxConcurrent(inst.PoolCapabilityID)
	if errors.Is(err, services.ErrRunnerPoolUnavailable) {
		respondForbidden(w, r)
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if err := h.registry.Heartbeat(r.Context(), inst.ID); err != nil {
		respondInternalError(w, r, err)
		return
	}
	if maxRuns > 0 {
		running, err := h.runs.CountRunningForPool(r.Context(), inst.PoolCapabilityID)
		if err != nil {
			respondInternalError(w, r, err)
			return
		}
		if running >= maxRuns {
			respondJSONOK(w, services.ClaimResponse{Job: nil})
			return
		}
	}
	next, err := h.registry.NextRunner(r.Context(), inst.PoolCapabilityID)
	if err != nil {
		if errors.Is(err, services.ErrNoLiveRunner) {
			respondJSONOK(w, services.ClaimResponse{Job: nil})
			return
		}
		respondInternalError(w, r, err)
		return
	}
	var run *models.AgentRun
	if next.ID == inst.ID {
		run, err = h.runs.ClaimQueuedForRunner(r.Context(), inst.PoolCapabilityID, inst.ID, h.now())
		if err != nil {
			respondInternalError(w, r, err)
			return
		}
	}
	if run == nil {
		respondJSONOK(w, services.ClaimResponse{Job: nil})
		return
	}
	slog.Info("runner claimed agent run",
		slog.Int("run_id", run.ID),
		slog.Int("pool_id", inst.PoolCapabilityID),
		slog.Int("runner_id", inst.ID),
		slog.String("runner_name", inst.Name),
	)
	claimedPayload, _ := json.Marshal(map[string]any{
		"phase": "claimed", "runner_id": inst.ID, "runner_name": inst.Name,
	})
	if err := h.runs.AppendEvent(r.Context(), run.ID, "lifecycle", string(claimedPayload)); err != nil {
		slog.Warn("append claimed event", slog.Int("run_id", run.ID), slog.Any("error", err))
	}
	if h.runSvc != nil {
		spec, err := h.runSvc.PrepareRemoteClaim(r.Context(), run)
		if err != nil {
			h.runSvc.FailRemoteClaim(r.Context(), run.ID, err.Error())
			respondInternalError(w, r, err)
			return
		}
		respondJSONOK(w, services.ClaimResponse{Job: &spec})
		return
	}
	respondJSONOK(w, services.ClaimResponse{Job: &services.JobSpec{RunID: run.ID, Kind: run.JobKind, Image: run.JobImage}})
}

// Events appends one event to a run the caller owns.
func (h *RunnerControlHandler) Events(w http.ResponseWriter, r *http.Request) {
	inst, ok := h.requireRunner(w, r)
	if !ok {
		return
	}
	runID, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}
	if !h.ownsRun(w, r, inst, runID) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, runnerControlMaxBodyBytes)
	var req services.EmitRequest
	if err := newJSONDecoder(w, r).Decode(&req); err != nil {
		respondBadRequest(w, r, "invalid request body")
		return
	}
	sanitize.Apply(&req.Type, sanitize.ShortIdentifier)
	if len(req.PayloadJSON) > sanitize.LongTextMaxBytes {
		respondBadRequest(w, r, "payload_json exceeds the maximum size")
		return
	}
	payload := req.PayloadJSON
	if payload == "" {
		payload = "{}"
	}
	if !json.Valid([]byte(payload)) {
		respondBadRequest(w, r, "payload_json must be valid JSON")
		return
	}
	if err := h.runs.AppendEvent(r.Context(), runID, req.Type, payload); err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONOK(w, map[string]any{"ok": true})
}

// Result accepts a terminal verdict from the owning runner.
func (h *RunnerControlHandler) Result(w http.ResponseWriter, r *http.Request) {
	inst, ok := h.requireRunner(w, r)
	if !ok {
		return
	}
	runID, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}
	if !h.ownsRun(w, r, inst, runID) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, runnerControlMaxBodyBytes)
	var req services.ReportRequest
	if err := newJSONDecoder(w, r).Decode(&req); err != nil {
		respondBadRequest(w, r, "invalid request body")
		return
	}
	sanitize.ApplyAll(
		sanitize.Pair{Target: &req.Error, Policy: sanitize.RichText},
		sanitize.Pair{Target: &req.Summary, Policy: sanitize.RichText},
		sanitize.Pair{Target: &req.ContainerID, Policy: sanitize.ShortIdentifier},
		sanitize.Pair{Target: &req.Branch, Policy: sanitize.ShortIdentifier},
		sanitize.Pair{Target: &req.BaseCommit, Policy: sanitize.ShortIdentifier},
	)
	var resultRepos []services.RunnerRepoResult
	for i := range req.Repos {
		sanitize.ApplyAll(
			sanitize.Pair{Target: &req.Repos[i].RepoSlug, Policy: sanitize.ShortIdentifier},
			sanitize.Pair{Target: &req.Repos[i].Branch, Policy: sanitize.ShortIdentifier},
			sanitize.Pair{Target: &req.Repos[i].BaseCommit, Policy: sanitize.ShortIdentifier},
		)
		resultRepos = append(resultRepos, services.RunnerRepoResult{
			RepoSlug:   req.Repos[i].RepoSlug,
			Branch:     req.Repos[i].Branch,
			BaseCommit: req.Repos[i].BaseCommit,
		})
	}
	status := req.Status
	if !models.IsAgentRunTerminal(status) {
		respondBadRequest(w, r, "status must be a terminal agent-run state")
		return
	}
	if h.runSvc != nil {
		if err := h.runSvc.FinalizeRemote(r.Context(), runID, services.RunnerResult{
			Status:      status,
			Error:       req.Error,
			ContainerID: req.ContainerID,
			Branch:      req.Branch,
			BaseCommit:  req.BaseCommit,
			Summary:     req.Summary,
			Repos:       resultRepos,
		}, req.Branch, req.BaseCommit); err != nil {
			respondInternalError(w, r, err)
			return
		}
		respondJSONOK(w, map[string]any{"ok": true})
		return
	}
	if req.ContainerID != "" {
		if err := h.runs.SetContainerID(r.Context(), runID, req.ContainerID); err != nil {
			respondInternalError(w, r, err)
			return
		}
	}
	transitioned, err := h.runs.FinalizeRunning(r.Context(), runID, status, services.RedactString(req.Error), h.now())
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !transitioned {
		respondConflict(w, r, "agent run is not running")
		return
	}
	_ = h.runs.AppendEvent(r.Context(), runID, "lifecycle", `{"phase":"`+status+`"}`)
	respondJSONOK(w, map[string]any{"ok": true})
}

// Heartbeat renews a runner lease and returns abort IDs and queue depth.
func (h *RunnerControlHandler) Heartbeat(w http.ResponseWriter, r *http.Request) {
	inst, ok := h.requireRunner(w, r)
	if !ok {
		return
	}
	if err := h.registry.Heartbeat(r.Context(), inst.ID); err != nil {
		respondInternalError(w, r, err)
		return
	}
	abort, err := h.runs.ListAbortableRuns(r.Context(), inst.ID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	depth, err := h.runs.CountQueuedForPool(r.Context(), inst.PoolCapabilityID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONOK(w, services.HeartbeatResponse{Abort: abort, QueueDepth: depth})
}

func (h *RunnerControlHandler) requireRunner(w http.ResponseWriter, r *http.Request) (*models.RunnerInstance, bool) {
	if h.registry == nil || h.runs == nil {
		respondServiceUnavailable(w, r, "coding-agent harness is disabled on this server")
		return nil, false
	}
	cred := bearerCredential(r)
	if cred == "" {
		respondUnauthorized(w, r)
		return nil, false
	}
	inst, err := h.registry.Authenticate(r.Context(), cred)
	if err != nil {
		respondUnauthorized(w, r)
		return nil, false
	}
	if !h.limiter.Allow(inst.ID) {
		w.Header().Set("Retry-After", "1")
		respondTooManyRequests(w, r, "Runner request rate exceeded. Retry shortly.")
		return nil, false
	}
	return inst, true
}

func (h *RunnerControlHandler) ownsRun(w http.ResponseWriter, r *http.Request, inst *models.RunnerInstance, runID int) bool {
	run, err := h.runs.Get(r.Context(), runID)
	if err != nil {
		respondNotFound(w, r, "agent run")
		return false
	}
	if run.RunnerID == nil || *run.RunnerID != inst.ID {
		respondForbidden(w, r)
		return false
	}
	if run.Status != models.AgentRunStatusRunning {
		respondConflict(w, r, "agent run is not running")
		return false
	}
	return true
}

func bearerCredential(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}
