package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"windshift/internal/models"
)

var (
	// ErrReviewBindingUnavailable means the configured agent is no longer a
	// ready Coding profile in the action's workspace.
	ErrReviewBindingUnavailable = errors.New("the selected coding agent is paused, archived, removed, or not a Coding profile in this workspace")
	// ErrReviewRepoAccess means the binding does not carry source-control
	// access to the pull request's repository.
	ErrReviewRepoAccess = errors.New("the selected coding agent has no source-control access to this pull request's repository")
)

// ReviewDispatchRequest is the run_coding_agent node's dispatch input.
type ReviewDispatchRequest struct {
	WorkspaceID           int
	ActionID              int
	ExecutionLogID        int
	ItemID                int
	BindingID             int
	ActorUserID           int
	WorkspaceRepositoryID int
	RepoSlug              string
	PRNumber              int
	PRTitle               string
	PRURL                 string
	BaseBranch            string
	HeadBranch            string
	BaseSHA               string
	HeadSHA               string
}

// ReviewDispatchResult reports the queued run, or that this exact revision
// was already reviewed/queued for the action.
type ReviewDispatchResult struct {
	ReviewID  int
	RunID     int
	Duplicate bool
}

// ReviewDispatcher is implemented by BindingService and consumed by the
// run_coding_agent node executor.
type ReviewDispatcher interface {
	DispatchReview(ctx context.Context, req ReviewDispatchRequest) (ReviewDispatchResult, error)
}

// HasReadyCodingAgent reports whether bindingID is a ready Coding profile in
// workspaceID. It backs setup-time action validation.
func (s *BindingService) HasReadyCodingAgent(workspaceID, bindingID int) bool {
	if s == nil || s.repo == nil || workspaceID <= 0 || bindingID <= 0 {
		return false
	}
	binding, err := s.repo.Get(context.Background(), bindingID)
	if err != nil || binding == nil || binding.WorkspaceID != workspaceID {
		return false
	}
	return binding.ProfileType == models.AgentProfileCoding && binding.Lifecycle == models.AgentLifecycleReady
}

// DispatchReview validates the binding and repository access, reserves the
// revision-scoped review row, and queues a review-only run. A duplicate
// revision is a no-op; every other failure is returned so the action history
// records the reason instead of falling back to another agent.
func (s *BindingService) DispatchReview(ctx context.Context, req ReviewDispatchRequest) (ReviewDispatchResult, error) {
	if s == nil || s.repo == nil || s.runs == nil {
		return ReviewDispatchResult{}, errors.New("the coding-agent runtime is unavailable")
	}
	if req.BindingID <= 0 {
		return ReviewDispatchResult{}, ErrCodingAgentBindingRequired
	}
	if req.WorkspaceID <= 0 || req.ItemID <= 0 || req.ActionID <= 0 ||
		req.WorkspaceRepositoryID <= 0 || strings.TrimSpace(req.RepoSlug) == "" || req.PRNumber <= 0 {
		return ReviewDispatchResult{}, errors.New("review dispatch is missing its workspace, action, item, repository, or PR scope")
	}
	if !validGitObjectID(req.HeadSHA) || !validGitObjectID(req.BaseSHA) {
		return ReviewDispatchResult{}, errors.New("review dispatch requires full base and head commit ids")
	}

	binding, err := s.repo.Get(ctx, req.BindingID)
	if err != nil {
		return ReviewDispatchResult{}, fmt.Errorf("load coding agent binding: %w", err)
	}
	if binding == nil || binding.WorkspaceID != req.WorkspaceID ||
		binding.ProfileType != models.AgentProfileCoding || binding.Lifecycle != models.AgentLifecycleReady {
		return ReviewDispatchResult{}, ErrReviewBindingUnavailable
	}
	repo, ok := reviewBindingRepo(binding, req.RepoSlug)
	if !ok || repo.SCMConnectionID == nil {
		return ReviewDispatchResult{}, ErrReviewRepoAccess
	}
	if !s.workspaceRepositoryMatches(ctx, req.WorkspaceID, req.WorkspaceRepositoryID, req.RepoSlug, *repo.SCMConnectionID) {
		return ReviewDispatchResult{}, ErrReviewRepoAccess
	}
	if s.scmCreds == nil {
		return ReviewDispatchResult{}, errors.New("the coding-agent SCM credential resolver is unavailable")
	}
	// Resolve the repository credential now so a broken or unauthorized SCM
	// connection fails in action history before a review row is reserved.
	if _, providerType, baseURL, err := s.scmCreds.ResolveForRunAsUser(ctx, *repo.SCMConnectionID, req.ActorUserID); err != nil {
		return ReviewDispatchResult{}, fmt.Errorf("%w: %v", ErrReviewRepoAccess, err)
	} else if _, err := deriveCloneURL(providerType, baseURL, req.RepoSlug); err != nil {
		return ReviewDispatchResult{}, fmt.Errorf("%w: %v", ErrReviewRepoAccess, err)
	}

	trigger := &models.RunTrigger{
		Kind: "review",
		Review: &models.ReviewRunSpec{
			ActionID:              req.ActionID,
			ExecutionLogID:        req.ExecutionLogID,
			ItemID:                req.ItemID,
			WorkspaceRepositoryID: req.WorkspaceRepositoryID,
			RepoSlug:              req.RepoSlug,
			PRNumber:              req.PRNumber,
			PRTitle:               req.PRTitle,
			PRURL:                 req.PRURL,
			BaseBranch:            req.BaseBranch,
			HeadBranch:            req.HeadBranch,
			BaseSHA:               req.BaseSHA,
			HeadSHA:               req.HeadSHA,
		},
	}
	reviewID, created, err := s.reviews.Reserve(ctx, &models.AgentPRReview{
		WorkspaceID:           req.WorkspaceID,
		ActionID:              req.ActionID,
		ExecutionLogID:        req.ExecutionLogID,
		ItemID:                req.ItemID,
		WorkspaceRepositoryID: req.WorkspaceRepositoryID,
		RepoSlug:              req.RepoSlug,
		PRNumber:              req.PRNumber,
		BaseSHA:               req.BaseSHA,
		HeadSHA:               req.HeadSHA,
		AuthorUserID:          binding.ActingUserID,
	})
	if err != nil {
		return ReviewDispatchResult{}, err
	}
	if !created {
		if commentID, cerr := s.reviews.CommentForReview(ctx, req.ItemID, reviewID, binding.ActingUserID); cerr == nil && commentID > 0 {
			if err := s.reviews.Complete(ctx, reviewID, commentID); err != nil {
				s.logger.Printf("binding service: adopt review comment %d for review %d: %v", commentID, reviewID, err)
			}
			return ReviewDispatchResult{ReviewID: reviewID, Duplicate: true}, nil
		}
		retryable, rerr := s.reviews.ReleaseStale(ctx, reviewID, time.Now().UTC().Add(-5*time.Minute))
		if rerr != nil {
			s.logger.Printf("binding service: release stale review %d: %v", reviewID, rerr)
		}
		if !retryable {
			retryable, rerr = s.reviews.ReleaseTerminalWithoutReview(ctx, reviewID)
			if rerr != nil {
				s.logger.Printf("binding service: release failed review %d: %v", reviewID, rerr)
			}
		}
		if !retryable {
			return ReviewDispatchResult{ReviewID: reviewID, Duplicate: true}, nil
		}
		reviewID, created, err = s.reviews.Reserve(ctx, &models.AgentPRReview{
			WorkspaceID:           req.WorkspaceID,
			ActionID:              req.ActionID,
			ExecutionLogID:        req.ExecutionLogID,
			ItemID:                req.ItemID,
			WorkspaceRepositoryID: req.WorkspaceRepositoryID,
			RepoSlug:              req.RepoSlug,
			PRNumber:              req.PRNumber,
			BaseSHA:               req.BaseSHA,
			HeadSHA:               req.HeadSHA,
			AuthorUserID:          binding.ActingUserID,
		})
		if err != nil {
			return ReviewDispatchResult{}, err
		}
		if !created {
			return ReviewDispatchResult{ReviewID: reviewID, Duplicate: true}, nil
		}
	}

	runID, err := s.startRunForBinding(ctx, binding, req.WorkspaceID, req.ItemID, req.ActorUserID, trigger)
	if err != nil {
		if rerr := s.reviews.Release(ctx, reviewID); rerr != nil {
			s.logger.Printf("binding service: release review %d after dispatch failure: %v", reviewID, rerr)
		}
		return ReviewDispatchResult{}, err
	}
	if runID == 0 {
		if rerr := s.reviews.Release(ctx, reviewID); rerr != nil {
			s.logger.Printf("binding service: release review %d without a run: %v", reviewID, rerr)
		}
		return ReviewDispatchResult{}, errors.New("review run was not queued")
	}
	if err := s.reviews.AttachRun(ctx, reviewID, runID); err != nil {
		s.logger.Printf("binding service: attach run=%d to review=%d: %v", runID, reviewID, err)
	}
	return ReviewDispatchResult{ReviewID: reviewID, RunID: runID}, nil
}

// workspaceRepositoryMatches verifies the event's repository id belongs to the
// action's workspace and carries the expected slug, so a mismatched id cannot
// scope dedup or the current-head check to another repository.
func (s *BindingService) workspaceRepositoryMatches(ctx context.Context, workspaceID, repositoryID int, slug string, connectionID int) bool {
	if s.db == nil || workspaceID <= 0 || repositoryID <= 0 || slug == "" || connectionID <= 0 {
		return false
	}
	var name string
	err := s.db.QueryRowReadContext(ctx, `
		SELECT wr.repository_name
		FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		WHERE wr.id = ? AND wsc.workspace_id = ? AND wr.workspace_scm_connection_id = ?
	`, repositoryID, workspaceID, connectionID).Scan(&name)
	return err == nil && strings.EqualFold(name, slug)
}

// reviewBindingRepo resolves the binding repo the pull request belongs to.
func reviewBindingRepo(binding *models.WorkspaceAgentBinding, slug string) (models.BindingRepo, bool) {
	for _, repo := range binding.Repos {
		if strings.EqualFold(repo.RepoSlug, slug) {
			return repo, true
		}
	}
	if strings.EqualFold(binding.RepoSlug, slug) && binding.SCMConnectionID != nil {
		return models.BindingRepo{
			RepoSlug:        binding.RepoSlug,
			RepoBaseRef:     binding.RepoBaseRef,
			SCMConnectionID: binding.SCMConnectionID,
			IsPrimary:       true,
		}, true
	}
	return models.BindingRepo{}, false
}

// reviewRunPrompt is appended to a review-only run's static coding-agent
// prompt. It supplies the exact revision, repository layout, the item's other
// linked pull requests, and the reviewer instructions/contract.
func (s *BindingService) reviewRunPrompt(ctx context.Context, binding *models.WorkspaceAgentBinding, spec *models.ReviewRunSpec) string {
	if spec == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Review-only run\n")
	b.WriteString("This run is an advisory code review, not a branch-editing continuation. It is already checked out at the pull request's exact head revision. Do not commit, amend, push, open another pull request, or merge: the agent has no push grant, no SCM credential, and no permission to change the branch.\n\n")
	fmt.Fprintf(&b, "Pull request: `%s#%d`", spec.RepoSlug, spec.PRNumber)
	if spec.PRTitle != "" {
		fmt.Fprintf(&b, " — %s", spec.PRTitle)
	}
	b.WriteString("\n")
	if spec.PRURL != "" {
		fmt.Fprintf(&b, "Pull request URL: %s\n", spec.PRURL)
	}
	fmt.Fprintf(&b, "Reviewed head commit: `%s`\n", spec.HeadSHA)
	fmt.Fprintf(&b, "Diff base commit: `%s`\n", spec.BaseSHA)
	if spec.HeadBranch != "" || spec.BaseBranch != "" {
		fmt.Fprintf(&b, "Branches: `%s` → `%s`\n", spec.HeadBranch, spec.BaseBranch)
	}
	b.WriteString("\nInspect the whole change first:\n\n```sh\ngit diff --stat ")
	b.WriteString(spec.BaseSHA)
	b.WriteString("...")
	b.WriteString(spec.HeadSHA)
	b.WriteString("\ngit diff ")
	b.WriteString(spec.BaseSHA)
	b.WriteString("...")
	b.WriteString(spec.HeadSHA)
	b.WriteString("\n```\n\n")
	b.WriteString("Read the surrounding code and tests, not only the diff. If the base commit is not an ancestor of the head, `git diff <base>...<head>` uses Git's merge-base, which is the PR's intended change.\n")

	if layout := reviewRepoLayout(binding); layout != "" {
		b.WriteString("\nRepository checkouts in this run (review the target repository):\n")
		b.WriteString(layout)
	}
	if others := s.otherLinkedPRs(ctx, binding.WorkspaceID, spec.ItemID, spec.WorkspaceRepositoryID, spec.PRNumber); len(others) > 0 {
		b.WriteString("\nOther pull requests linked to this work item (context only; do not review them unless they affect this change):\n")
		for _, pr := range others {
			fmt.Fprintf(&b, "- `%s#%d` %s (%s", pr.RepoSlug, pr.PRNumber, pr.Title, pr.State)
			if pr.HeadSHA != "" {
				fmt.Fprintf(&b, ", head %s", shortSHA(pr.HeadSHA))
			}
			b.WriteString(")\n")
		}
	}

	if instructions := s.reviewerInstructions(); instructions != "" {
		b.WriteString("\n## Reviewer instructions\n")
		b.WriteString(instructions)
		b.WriteString("\n")
	}
	b.WriteString("\n## Advisory review output\n")
	b.WriteString("Your finish summary is posted automatically as an advisory comment on the work item; do not post a separate duplicate comment. Include:\n")
	b.WriteString("- the pull request and reviewed commit (the harness adds the header);\n")
	b.WriteString("- concrete findings with file and line references and their observable impact, ordered by severity;\n")
	b.WriteString("- the explicit line `No findings.` when you found no actionable defects;\n")
	b.WriteString("- `Coverage incomplete: ...` naming what you could not inspect when the review is not complete.\n")
	b.WriteString("Keep it human-facing and do not claim the change is approved, current, or merge-ready.\n")
	return b.String()
}

func (s *BindingService) reviewerInstructions() string {
	if s.prompts == nil {
		return ""
	}
	if template, ok := s.prompts.AgentTemplate("code_reviewer"); ok {
		return strings.TrimSpace(template.Instructions)
	}
	return ""
}

func reviewRepoLayout(binding *models.WorkspaceAgentBinding) string {
	repos := orderReposPrimaryFirst(binding)
	if len(repos) == 0 {
		return ""
	}
	var b strings.Builder
	for _, repo := range repos {
		dir := repo.DirName()
		if len(repos) == 1 {
			dir = "the workspace root"
		}
		fmt.Fprintf(&b, "- `%s` → %s\n", repo.RepoSlug, dir)
	}
	return b.String()
}

type reviewLinkedPR struct {
	RepoID   int
	RepoSlug string
	PRNumber int
	Title    string
	State    string
	HeadSHA  string
}

func (s *BindingService) otherLinkedPRs(ctx context.Context, workspaceID, itemID, targetRepoID, targetPR int) []reviewLinkedPR {
	if s.db == nil || itemID <= 0 {
		return nil
	}
	rows, err := s.db.QueryReadContext(ctx, `
		SELECT isl.workspace_repository_id, wr.repository_name, isl.external_id,
			COALESCE(isl.title, ''), COALESCE(isl.state, ''), COALESCE(isl.head_sha, '')
		FROM item_scm_links isl
		JOIN workspace_repositories wr ON wr.id = isl.workspace_repository_id
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		WHERE isl.item_id = ? AND wsc.workspace_id = ? AND isl.link_type = 'pull_request'
		ORDER BY isl.created_at DESC, isl.id DESC
	`, itemID, workspaceID)
	if err != nil {
		s.logger.Printf("binding service: list linked PRs for review item=%d: %v", itemID, err)
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []reviewLinkedPR
	for rows.Next() {
		var pr reviewLinkedPR
		var externalID string
		if err := rows.Scan(&pr.RepoID, &pr.RepoSlug, &externalID, &pr.Title, &pr.State, &pr.HeadSHA); err != nil {
			s.logger.Printf("binding service: scan linked PR for review item=%d: %v", itemID, err)
			return out
		}
		if _, scanErr := fmt.Sscanf(externalID, "%d", &pr.PRNumber); scanErr != nil {
			continue
		}
		if pr.PRNumber == targetPR && pr.RepoID == targetRepoID {
			continue
		}
		out = append(out, pr)
	}
	if err := rows.Err(); err != nil {
		s.logger.Printf("binding service: iterate linked PRs for review item=%d: %v", itemID, err)
	}
	return out
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func validGitObjectID(sha string) bool {
	if len(sha) != 40 && len(sha) != 64 {
		return false
	}
	for i := 0; i < len(sha); i++ {
		switch c := sha[i]; {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
