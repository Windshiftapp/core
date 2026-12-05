package services

import (
	"context"
	"log"
)

// OrchestratorClient is the shared worker's local or remote transport.
type OrchestratorClient interface {
	// Claim blocks until a job is admitted for this runner or ctx is
	// canceled. It returns (nil, nil) when the client is shutting down
	// with no further work — callers treat that as a clean stop, not an
	// error.
	Claim(ctx context.Context) (*ClaimedJob, error)

	// Emit attempts best-effort delivery of an event for an in-flight run.
	Emit(ctx context.Context, runID int, eventType, payloadJSON string) error

	// Report records the terminal verdict for a run. After Report the
	// runner must not Emit further events for that run.
	Report(ctx context.Context, runID int, result RunnerResult) error

	// Heartbeat renews remote leases; the in-process transport does not need one.
	Heartbeat(ctx context.Context, runID int) error
}

// JobSpec carries the inputs for one admitted job.
type JobSpec struct {
	RunID int `json:"run_id"`

	// WorkspacePath is the local checkout path; remote jobs leave it empty.
	WorkspacePath string `json:"workspace_path,omitempty"`

	Env map[string]string `json:"env,omitempty"`

	// InitialPrompt is the server-selected coding-agent prompt.
	InitialPrompt string `json:"initial_prompt,omitempty"`

	Kind  string `json:"kind,omitempty"`
	Image string `json:"image,omitempty"`

	// Repo is the legacy primary checkout for a remote job.
	Repo *JobRepo `json:"repo,omitempty"`

	// Repos lists remote checkouts, primary first.
	Repos []JobRepo `json:"repos,omitempty"`
}

// JobRepo identifies a checkout prepared by the remote runner.
type JobRepo struct {
	WorkspaceID int    `json:"workspace_id"`
	Slug        string `json:"slug"`     // "owner/repo"
	BaseRef     string `json:"base_ref"` // branch to cut the run branch from
	// ContinueBranch replaces BaseRef with an existing PR head.
	ContinueBranch string `json:"continue_branch,omitempty"`
	// ReadOnly marks a review checkout. No branch is pushed for the repo.
	ReadOnly bool `json:"read_only,omitempty"`
	// Review fields pin the checkout to the exact PR revisions under review.
	ReviewHeadSHA   string   `json:"review_head_sha,omitempty"`
	ReviewBaseSHA   string   `json:"review_base_sha,omitempty"`
	ReviewFetchRefs []string `json:"review_fetch_refs,omitempty"`
}

// ClaimedJob pairs a job's inputs with its runtime cancellation context.
type ClaimedJob struct {
	Spec JobSpec `json:"spec"`

	Ctx context.Context `json:"-"`
}

// RunWorker executes admitted jobs until the transport or context stops it.
func RunWorker(ctx context.Context, client OrchestratorClient, runner Runner, logger *log.Logger) {
	for {
		if ctx.Err() != nil {
			return
		}
		job, err := client.Claim(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Printf("run worker: claim: %v", err)
			continue
		}
		if job == nil {
			return
		}
		runID := job.Spec.RunID
		jobCtx := job.Ctx
		if jobCtx == nil {
			jobCtx = ctx
		}
		emit := func(eventType, payloadJSON string) error {
			return client.Emit(jobCtx, runID, eventType, payloadJSON)
		}
		result := runner.Run(jobCtx, RunInput{
			RunID:         runID,
			WorkspacePath: job.Spec.WorkspacePath,
			Env:           job.Spec.Env,
			InitialPrompt: job.Spec.InitialPrompt,
			Kind:          job.Spec.Kind,
			Image:         job.Spec.Image,
			Repo:          job.Spec.Repo,
			Repos:         job.Spec.Repos,
		}, emit)
		if err := client.Report(jobCtx, runID, result); err != nil {
			logger.Printf("run worker: report run=%d: %v", runID, err)
		}
	}
}
