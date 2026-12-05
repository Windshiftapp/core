package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"

	"windshift/internal/database"
	"windshift/internal/models"
)

// AgentPRReviewRepository owns the durable dispatch ledger for review-only
// coding-agent runs. The unique key is (action, item, repository, PR, head
// revision); a second delivery for the same revision finds the existing row
// instead of queueing another review.
type AgentPRReviewRepository struct {
	db database.Database
}

// NewAgentPRReviewRepository constructs the repository.
func NewAgentPRReviewRepository(db database.Database) *AgentPRReviewRepository {
	return &AgentPRReviewRepository{db: db}
}

// Reserve inserts the review row unless the same revision was already
// reserved. It returns the row ID (existing or new) and whether this call
// created it.
func (r *AgentPRReviewRepository) Reserve(ctx context.Context, review *models.AgentPRReview) (id int, created bool, err error) {
	if review.Marker == "" {
		review.Marker, err = newReviewMarker()
		if err != nil {
			return 0, false, err
		}
	}
	err = r.db.QueryRowWriteContext(ctx, `
		INSERT INTO agent_pr_reviews (
			workspace_id, action_id, execution_log_id, item_id,
			workspace_repository_id, repo_slug, pr_number, base_sha, head_sha,
			author_user_id, marker, status
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued')
		ON CONFLICT(action_id, item_id, workspace_repository_id, pr_number, head_sha) DO NOTHING
		RETURNING id
	`, review.WorkspaceID, review.ActionID, review.ExecutionLogID, review.ItemID,
		review.WorkspaceRepositoryID, review.RepoSlug, review.PRNumber, review.BaseSHA, review.HeadSHA,
		nullPositiveIntArgForReview(review.AuthorUserID), review.Marker,
	).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if err != sql.ErrNoRows {
		return 0, false, fmt.Errorf("reserve agent PR review: %w", err)
	}
	err = r.db.QueryRowReadContext(ctx, `
		SELECT id, marker, COALESCE(author_user_id, 0) FROM agent_pr_reviews
		WHERE action_id = ? AND item_id = ? AND workspace_repository_id = ?
		  AND pr_number = ? AND head_sha = ?
	`, review.ActionID, review.ItemID, review.WorkspaceRepositoryID, review.PRNumber, review.HeadSHA).Scan(&id, &review.Marker, &review.AuthorUserID)
	if err != nil {
		return 0, false, fmt.Errorf("load reserved agent PR review: %w", err)
	}
	return id, false, nil
}

func nullPositiveIntArgForReview(value int) any {
	if value > 0 {
		return value
	}
	return nil
}

func newReviewMarker() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate review marker: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// AttachRun records the queued run on the review row.
func (r *AgentPRReviewRepository) AttachRun(ctx context.Context, reviewID, runID int) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE agent_pr_reviews SET agent_run_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?
	`, runID, reviewID)
	if err != nil {
		return fmt.Errorf("attach run to agent PR review %d: %w", reviewID, err)
	}
	return nil
}

// Release removes a reservation whose run could not be queued, so a later
// delivery can retry after the configuration is fixed.
func (r *AgentPRReviewRepository) Release(ctx context.Context, reviewID int) error {
	_, err := r.db.ExecWriteContext(ctx, `
		DELETE FROM agent_pr_reviews WHERE id = ? AND agent_run_id IS NULL AND status = 'queued'
	`, reviewID)
	if err != nil {
		return fmt.Errorf("release agent PR review %d: %w", reviewID, err)
	}
	return nil
}

// ReleaseTerminalWithoutReview removes a reservation whose run ended without
// posting a review, so a later delivery can retry the same revision.
func (r *AgentPRReviewRepository) ReleaseTerminalWithoutReview(ctx context.Context, reviewID int) (bool, error) {
	res, err := r.db.ExecWriteContext(ctx, `
		DELETE FROM agent_pr_reviews
		WHERE id = ? AND comment_id IS NULL AND status = 'failed'
	`, reviewID)
	if err != nil {
		return false, fmt.Errorf("release terminal agent PR review %d: %w", reviewID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleaseStale removes an abandoned reservation: a queued row with no run (a
// crash between reservation and enqueue) or a posting row that never recorded
// its comment. The cutoff keeps a concurrent delivery from stealing a live
// reservation.
func (r *AgentPRReviewRepository) ReleaseStale(ctx context.Context, reviewID int, cutoff time.Time) (bool, error) {
	res, err := r.db.ExecWriteContext(ctx, `
		DELETE FROM agent_pr_reviews
		WHERE id = ? AND comment_id IS NULL AND (
			(status = 'queued' AND agent_run_id IS NULL AND updated_at < ?) OR
			(status = 'queued' AND agent_run_id IN (
				SELECT id FROM agent_runs
				WHERE status IN ('succeeded','failed','canceled','killed')
				  AND ended_at IS NOT NULL AND ended_at < ?
			)) OR
			(status = 'posting' AND updated_at < ?)
		)
	`, reviewID, cutoff, cutoff, cutoff)
	if err != nil {
		return false, fmt.Errorf("release stale agent PR review %d: %w", reviewID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// CommentForReview finds a comment already carrying the review's idempotency
// marker, so a crash after comment insertion but before ledger completion is
// adopted instead of posting a duplicate.
func (r *AgentPRReviewRepository) CommentForReview(ctx context.Context, itemID, reviewID, authorID int) (int, error) {
	var marker string
	var recorded sql.NullInt64
	var rowAuthor sql.NullInt64
	err := r.db.QueryRowReadContext(ctx, `SELECT marker, comment_id, author_user_id FROM agent_pr_reviews WHERE id = ?`, reviewID).Scan(&marker, &recorded, &rowAuthor)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("load review marker: %w", err)
	}
	if recorded.Valid {
		return int(recorded.Int64), nil
	}
	if marker == "" {
		marker = fmt.Sprintf("%d", reviewID)
	}
	if rowAuthor.Valid && rowAuthor.Int64 > 0 {
		authorID = int(rowAuthor.Int64)
	}
	query := `SELECT id FROM comments WHERE item_id = ? AND content LIKE ?`
	args := []any{itemID, fmt.Sprintf("%%<!-- windshift-pr-review:%s -->%%", marker)}
	if authorID > 0 {
		query += ` AND author_id = ?`
		args = append(args, authorID)
	}
	query += ` ORDER BY id DESC LIMIT 1`
	var commentID int
	err = r.db.QueryRowReadContext(ctx, query, args...).Scan(&commentID)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("find review comment: %w", err)
	}
	return commentID, nil
}

// ClaimForPost moves the row from queued to posting for the matching run.
// False means another delivery/run already owns the advisory comment.
func (r *AgentPRReviewRepository) ClaimForPost(ctx context.Context, reviewID, runID int) (bool, error) {
	res, err := r.db.ExecWriteContext(ctx, `
		UPDATE agent_pr_reviews
		SET status = 'posting', attempts = attempts + 1, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = 'queued' AND (agent_run_id IS NULL OR agent_run_id = ?)
	`, reviewID, runID)
	if err != nil {
		return false, fmt.Errorf("claim agent PR review %d: %w", reviewID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// Complete records the posted comment and clears any transient error.
func (r *AgentPRReviewRepository) Complete(ctx context.Context, reviewID, commentID int) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE agent_pr_reviews
		SET status = 'posted', comment_id = ?, last_error = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, commentID, reviewID)
	if err != nil {
		return fmt.Errorf("complete agent PR review %d: %w", reviewID, err)
	}
	return nil
}

// Fail records why an advisory review could not be posted.
func (r *AgentPRReviewRepository) Fail(ctx context.Context, reviewID int, reason string) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE agent_pr_reviews
		SET status = 'failed', last_error = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, reason, reviewID)
	if err != nil {
		return fmt.Errorf("fail agent PR review %d: %w", reviewID, err)
	}
	return nil
}

// Load returns the review row for a run's review key.
func (r *AgentPRReviewRepository) Load(ctx context.Context, key *models.ReviewRunSpec) (*models.AgentPRReview, error) {
	if key == nil {
		return nil, nil
	}
	var review models.AgentPRReview
	var runID, commentID sql.NullInt64
	var executionLogID sql.NullInt64
	var lastError sql.NullString
	err := r.db.QueryRowReadContext(ctx, `
		SELECT id, workspace_id, action_id, COALESCE(execution_log_id, 0), item_id,
			workspace_repository_id, repo_slug, pr_number, base_sha, head_sha,
			COALESCE(author_user_id, 0), marker,
			agent_run_id, status, comment_id, COALESCE(last_error, ''), attempts,
			created_at, updated_at
		FROM agent_pr_reviews
		WHERE action_id = ? AND item_id = ? AND workspace_repository_id = ?
		  AND pr_number = ? AND head_sha = ?
	`, key.ActionID, key.ItemID, key.WorkspaceRepositoryID, key.PRNumber, key.HeadSHA).Scan(
		&review.ID, &review.WorkspaceID, &review.ActionID, &executionLogID, &review.ItemID,
		&review.WorkspaceRepositoryID, &review.RepoSlug, &review.PRNumber, &review.BaseSHA, &review.HeadSHA,
		&review.AuthorUserID, &review.Marker,
		&runID, &review.Status, &commentID, &lastError, &review.Attempts,
		&review.CreatedAt, &review.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load agent PR review: %w", err)
	}
	if executionLogID.Valid {
		review.ExecutionLogID = int(executionLogID.Int64)
	}
	if runID.Valid {
		id := int(runID.Int64)
		review.AgentRunID = &id
	}
	if commentID.Valid {
		id := int(commentID.Int64)
		review.CommentID = &id
	}
	review.LastError = lastError.String
	return &review, nil
}

// CurrentHeadSHA reads the latest synced head for a linked pull request. An
// empty result means the link is gone or has never carried a revision.
func (r *AgentPRReviewRepository) CurrentHeadSHA(ctx context.Context, itemID, workspaceRepositoryID, prNumber int) (string, error) {
	var head sql.NullString
	err := r.db.QueryRowReadContext(ctx, `
		SELECT head_sha FROM item_scm_links
		WHERE item_id = ? AND workspace_repository_id = ? AND link_type = 'pull_request' AND external_id = ?
	`, itemID, workspaceRepositoryID, fmt.Sprintf("%d", prNumber)).Scan(&head)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read linked PR head: %w", err)
	}
	return head.String, nil
}
