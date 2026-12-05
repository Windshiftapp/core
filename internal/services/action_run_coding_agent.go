package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"windshift/internal/models"
	"windshift/internal/utils"
)

// RunCodingAgentNodeExecutor queues a review-only coding-agent run for the
// pull request that triggered the action. It validates the configuration and
// event shape here; binding authorization, repository access, and the
// revision-scoped dedup reservation live in ReviewDispatcher.
type RunCodingAgentNodeExecutor struct {
	dispatcher ReviewDispatcher
}

// NewRunCodingAgentNodeExecutor constructs the executor.
func NewRunCodingAgentNodeExecutor(dispatcher ReviewDispatcher) *RunCodingAgentNodeExecutor {
	return &RunCodingAgentNodeExecutor{dispatcher: dispatcher}
}

// NodeType implements NodeExecutor.
func (e *RunCodingAgentNodeExecutor) NodeType() models.ActionNodeType {
	return models.ActionNodeRunCodingAgent
}

// Execute implements NodeExecutor.
func (e *RunCodingAgentNodeExecutor) Execute(node *models.ActionNode, ctx *models.ExecutionContext, stepResult *models.StepResult) error {
	var config models.RunCodingAgentNodeConfig
	if err := json.Unmarshal([]byte(node.NodeConfig), &config); err != nil {
		return fmt.Errorf("failed to parse run_coding_agent config: %w", err)
	}
	if config.BindingID <= 0 {
		return errors.New("run_coding_agent requires a ready coding agent binding")
	}
	if e.dispatcher == nil {
		return errors.New("run_coding_agent: coding-agent runtime is unavailable")
	}
	if ctx == nil || ctx.Event == nil || ctx.Action == nil {
		return errors.New("run_coding_agent: execution context is missing")
	}
	event := ctx.Event
	values := event.NewValues
	state := strings.ToLower(strings.TrimSpace(eventString(values["pr.state"])))
	if state != "" && state != "open" {
		return skipReviewNode(stepResult, fmt.Sprintf("pull request state is %s", state))
	}
	if eventValueIsTrue(values["pr.is_draft"]) {
		return skipReviewNode(stepResult, "pull request is still a draft")
	}
	repoID := utils.InterfaceToIntPtr(values["repo.workspace_repository_id"])
	prNumber := utils.InterfaceToIntPtr(values["pr.number"])
	if repoID == nil || *repoID <= 0 || prNumber == nil || *prNumber <= 0 {
		return errors.New("run_coding_agent requires repo.workspace_repository_id and pr.number from an SCM pull-request trigger")
	}
	headSHA := strings.TrimSpace(eventString(values["pr.head_sha"]))
	baseSHA := strings.TrimSpace(eventString(values["pr.base_sha"]))
	if !validGitObjectID(headSHA) || !validGitObjectID(baseSHA) {
		return errors.New("run_coding_agent requires the pull request's full base and head commit ids")
	}
	repoSlug := strings.TrimSpace(eventString(values["repo.full_name"]))
	itemID := event.ItemID
	workspaceID := event.WorkspaceID
	if itemID <= 0 || workspaceID <= 0 {
		return errors.New("run_coding_agent requires a triggering work item")
	}
	if ctx.Item != nil && ctx.Item.ID != itemID {
		return skipReviewNode(stepResult, "run_coding_agent only reviews the triggering item's pull request, not iterator body items")
	}

	result, err := e.dispatcher.DispatchReview(ctx.Context, ReviewDispatchRequest{
		WorkspaceID:           workspaceID,
		ActionID:              ctx.Action.ID,
		ExecutionLogID:        ctx.ExecutionLogID,
		ItemID:                itemID,
		BindingID:             config.BindingID,
		ActorUserID:           ctx.EffectiveActorID,
		WorkspaceRepositoryID: *repoID,
		RepoSlug:              repoSlug,
		PRNumber:              *prNumber,
		PRTitle:               strings.TrimSpace(eventString(values["pr.title"])),
		PRURL:                 strings.TrimSpace(eventString(values["pr.url"])),
		BaseBranch:            strings.TrimSpace(eventString(values["pr.base_branch"])),
		HeadBranch:            strings.TrimSpace(eventString(values["pr.head_branch"])),
		BaseSHA:               baseSHA,
		HeadSHA:               headSHA,
	})
	if err != nil {
		return fmt.Errorf("run_coding_agent: %w", err)
	}
	if result.Duplicate {
		return skipReviewNode(stepResult, "this pull request revision is already queued or reviewed for this action")
	}
	stepResult.Output = map[string]any{
		"review_id":    result.ReviewID,
		"agent_run_id": result.RunID,
		"repository":   repoSlug,
		"pr_number":    *prNumber,
		"base_sha":     baseSHA,
		"head_sha":     headSHA,
	}
	return nil
}

func eventString(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

func skipReviewNode(stepResult *models.StepResult, reason string) error {
	if stepResult.Output == nil {
		stepResult.Output = map[string]any{}
	}
	stepResult.Output["skipped"] = true
	stepResult.Output["reason"] = reason
	return nil
}
