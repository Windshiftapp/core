package models

import (
	"strings"
	"time"
)

const (
	AgentRunStatusQueued    = "queued"
	AgentRunStatusRunning   = "running"
	AgentRunStatusSucceeded = "succeeded"
	AgentRunStatusFailed    = "failed"
	AgentRunStatusCanceled  = "canceled"
	AgentRunStatusKilled    = "killed"
)

const (
	JobKindGeneralAgent    = "general_agent"
	JobKindCodingAgent     = "coding_agent"
	JobKindStandardAgent   = "standard_agent"
	JobKindActionContainer = "action_container"
	JobKindCITask          = "ci_task"
)

const (
	// DefaultAgentTriggerToken is the literal PR continuation keyword.
	DefaultAgentTriggerToken = "@agent"
	// AgentCommentMarker lets the PR poller recognize agent-authored comments.
	AgentCommentMarker = "<!-- windshift-agent -->"
)

func IsAgentRunTerminal(status string) bool {
	switch status {
	case AgentRunStatusSucceeded,
		AgentRunStatusFailed,
		AgentRunStatusCanceled,
		AgentRunStatusKilled:
		return true
	}
	return false
}

// AgentRun records a single agent or container job.
type AgentRun struct {
	ID          int        `json:"id"`
	WorkspaceID int        `json:"workspace_id"`
	ItemID      *int       `json:"item_id,omitempty"`
	BindingID   *int       `json:"binding_id,omitempty"`
	Status      string     `json:"status"`
	QueuedAt    time.Time  `json:"queued_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	ContainerID string     `json:"container_id,omitempty"`
	Error       string     `json:"error,omitempty"`
	// TargetPoolID is nil for runs not dispatched to a remote pool.
	TargetPoolID *int `json:"target_pool_id,omitempty"`
	// RunnerID is the soft reference to the remote instance that claimed the run.
	RunnerID *int   `json:"runner_id,omitempty"`
	JobKind  string `json:"job_kind,omitempty"`
	JobImage string `json:"job_image,omitempty"`
	// IsEphemeral marks private verification runs that cannot deliver changes.
	IsEphemeral bool `json:"is_ephemeral,omitempty"`
	// TriggeredByUserID identifies the trigger actor and OAuth SCM principal.
	TriggeredByUserID *int `json:"triggered_by_user_id,omitempty"`
	// Standard-agent identity and lineage are execution snapshots.
	ActingUserID           *int   `json:"acting_user_id,omitempty"`
	RootInitiatorUserID    *int   `json:"root_initiator_user_id,omitempty"`
	ImmediateTriggerUserID *int   `json:"immediate_trigger_user_id,omitempty"`
	ParentRunID            *int   `json:"parent_run_id,omitempty"`
	ChainDepth             int    `json:"chain_depth,omitempty"`
	SessionID              string `json:"session_id,omitempty"`
	ProfileVersion         int    `json:"profile_version,omitempty"`
	// GrantsJSON contains admitted capabilities and immutable run inputs. ProfileSnapshotJSON
	// contains the immutable Standard profile inputs used by the run.
	GrantsJSON          string      `json:"grants_json,omitempty"`
	ProfileSnapshotJSON string      `json:"profile_snapshot_json,omitempty"`
	Trigger             *RunTrigger `json:"trigger,omitempty"`
	CreatedAt           time.Time   `json:"created_at"`
	UpdatedAt           time.Time   `json:"updated_at"`
}

// RunTrigger carries the persisted trigger inputs and continuation context.
type RunTrigger struct {
	Kind string `json:"kind,omitempty"`
	// Instruction is the free-form directive that triggered the run — the body
	// of the @mentioning comment. Treated as the run's primary instruction for
	// what to do, layered on after the static prompt and the binding's persona.
	Instruction string `json:"instruction,omitempty"`
	// CommentID is the comment the instruction came from (0 if none); audit only.
	CommentID int `json:"comment_id,omitempty"`
	// AuthorID is the user who wrote the triggering comment (0 if none).
	AuthorID int `json:"author_id,omitempty"`

	ContinuePRNumber   int    `json:"continue_pr_number,omitempty"`
	ContinueRepoSlug   string `json:"continue_repo_slug,omitempty"`
	ContinueHeadBranch string `json:"continue_head_branch,omitempty"`
	// ContinueCommentID identifies the SCM comment, not the Windshift comment.
	ContinueCommentID int64 `json:"continue_comment_id,omitempty"`
	ContinueEventID   int64 `json:"continue_event_id,omitempty"`
	// Review is set for review-only runs started by the run_coding_agent
	// action node. It carries the immutable PR revision the run reviews and
	// the dedup/audit scope the post-run comment is keyed by.
	Review *ReviewRunSpec `json:"review,omitempty"`
}

// ReviewRunSpec identifies the pull request revision a review-only run covers.
// ActionID and item/repository/PR/revision form the durable dedup key: one
// advisory review per action and revision.
type ReviewRunSpec struct {
	ActionID              int    `json:"action_id"`
	ExecutionLogID        int    `json:"execution_log_id,omitempty"`
	ItemID                int    `json:"item_id"`
	WorkspaceRepositoryID int    `json:"workspace_repository_id"`
	RepoSlug              string `json:"repo_slug"`
	PRNumber              int    `json:"pr_number"`
	PRTitle               string `json:"pr_title,omitempty"`
	PRURL                 string `json:"pr_url,omitempty"`
	BaseBranch            string `json:"base_branch,omitempty"`
	HeadBranch            string `json:"head_branch,omitempty"`
	BaseSHA               string `json:"base_sha"`
	HeadSHA               string `json:"head_sha"`
}

// AgentPRReview is the durable dispatch/dedup record for one review-only run.
// A unique (action, item, repository, PR, head revision) key makes overlapping
// triggers, duplicate deliveries, and retries converge on a single review.
type AgentPRReview struct {
	ID                    int       `json:"id"`
	WorkspaceID           int       `json:"workspace_id"`
	ActionID              int       `json:"action_id"`
	ExecutionLogID        int       `json:"execution_log_id,omitempty"`
	ItemID                int       `json:"item_id"`
	WorkspaceRepositoryID int       `json:"workspace_repository_id"`
	RepoSlug              string    `json:"repo_slug"`
	PRNumber              int       `json:"pr_number"`
	BaseSHA               string    `json:"base_sha"`
	HeadSHA               string    `json:"head_sha"`
	AuthorUserID          int       `json:"author_user_id,omitempty"`
	Marker                string    `json:"marker,omitempty"`
	AgentRunID            *int      `json:"agent_run_id,omitempty"`
	Status                string    `json:"status"`
	CommentID             *int      `json:"comment_id,omitempty"`
	LastError             string    `json:"last_error,omitempty"`
	Attempts              int       `json:"attempts"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

func (t *RunTrigger) HasInstruction() bool {
	return t != nil && strings.TrimSpace(t.Instruction) != ""
}

func (t *RunTrigger) IsContinuation() bool {
	return t != nil && strings.TrimSpace(t.ContinueHeadBranch) != ""
}

// IsReview reports whether this trigger starts a review-only run.
func (t *RunTrigger) IsReview() bool {
	return t != nil && t.Review != nil
}

// AgentRunEvent records one execution or orchestration event.
type AgentRunEvent struct {
	ID          int       `json:"id"`
	RunID       int       `json:"run_id"`
	Timestamp   time.Time `json:"ts"`
	Type        string    `json:"type"`
	PayloadJSON string    `json:"payload_json"`
}
