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
}

func (t *RunTrigger) HasInstruction() bool {
	return t != nil && strings.TrimSpace(t.Instruction) != ""
}

func (t *RunTrigger) IsContinuation() bool {
	return t != nil && strings.TrimSpace(t.ContinueHeadBranch) != ""
}

// AgentRunEvent records one execution or orchestration event.
type AgentRunEvent struct {
	ID          int       `json:"id"`
	RunID       int       `json:"run_id"`
	Timestamp   time.Time `json:"ts"`
	Type        string    `json:"type"`
	PayloadJSON string    `json:"payload_json"`
}
