package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"windshift/internal/database"
)

// SCMWebhookRepository persists GitLab webhook configuration and deliveries.
type SCMWebhookRepository struct {
	db database.Database
}

// SCMWebhookRepositoryAccess identifies the workspace and provider for a linked repository.
type SCMWebhookRepositoryAccess struct {
	WorkspaceID           int
	WorkspaceRepositoryID int
	ConnectionID          int
	ProviderID            int
	ProviderType          string
	RepositoryName        string
	RepositoryExternalID  string
}

// SCMWebhookConfig is the persisted configuration visible to workspace admins.
type SCMWebhookConfig struct {
	WebhookKey        string
	ExternalID        string
	PendingExternalID string
	EncryptedSecret   string
	Events            string
	Active            bool
	LastDeliveryAt    *time.Time
}

// SCMWebhookTarget contains the trusted data needed to validate an inbound webhook.
type SCMWebhookTarget struct {
	ID                    int
	WorkspaceRepositoryID int
	EncryptedSecret       string
	RepositoryExternalID  string
	ProviderType          string
}

// NewSCMWebhookRepository constructs an SCM webhook repository.
func NewSCMWebhookRepository(db database.Database) *SCMWebhookRepository {
	return &SCMWebhookRepository{db: db}
}

// GetRepositoryAccess returns workspace and provider metadata for a linked repository.
func (r *SCMWebhookRepository) GetRepositoryAccess(ctx context.Context, repoID int) (SCMWebhookRepositoryAccess, error) {
	var access SCMWebhookRepositoryAccess
	err := r.db.QueryRowContext(ctx, `
		SELECT wsc.workspace_id, wr.id, wsc.id, sp.id, sp.provider_type,
		       wr.repository_name, wr.repository_external_id
		FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		WHERE wr.id = ?
	`, repoID).Scan(&access.WorkspaceID, &access.WorkspaceRepositoryID, &access.ConnectionID, &access.ProviderID,
		&access.ProviderType, &access.RepositoryName, &access.RepositoryExternalID)
	if errors.Is(err, sql.ErrNoRows) {
		return SCMWebhookRepositoryAccess{}, ErrNotFound
	}
	if err != nil {
		return SCMWebhookRepositoryAccess{}, fmt.Errorf("load SCM webhook repository access: %w", err)
	}
	return access, nil
}

// HasManagedForProvider reports whether any linked repository for the
// provider has a managed remote webhook. Provider deletion must stop before
// the cascade loses those hook IDs.
func (r *SCMWebhookRepository) HasManagedForProvider(ctx context.Context, providerID int) (bool, error) {
	return r.hasManaged(ctx, nil, "wsc.scm_provider_id = ?", providerID)
}

// HasManagedForWorkspaceTx reports whether a workspace has managed remote
// webhooks. It runs inside the workspace-delete transaction so the check and
// delete cannot interleave with a link.
func (r *SCMWebhookRepository) HasManagedForWorkspaceTx(ctx context.Context, tx database.Tx, workspaceID int) (bool, error) {
	return r.hasManaged(ctx, tx, "wsc.workspace_id = ?", workspaceID)
}

func (r *SCMWebhookRepository) hasManaged(ctx context.Context, tx database.Tx, filter string, value int) (bool, error) {
	query := `
		SELECT EXISTS(
			SELECT 1
			FROM scm_webhooks sw
			JOIN workspace_repositories wr ON wr.id = sw.workspace_repository_id
			JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
			JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
			WHERE ` + filter + `
			  AND sp.provider_type IN ('github', 'gitea')
			  AND ((sw.webhook_external_id IS NOT NULL AND sw.webhook_external_id <> '')
			       OR (sw.pending_external_id IS NOT NULL AND sw.pending_external_id <> ''))
		)`
	var exists bool
	var err error
	if tx != nil {
		err = tx.QueryRowContext(ctx, query, value).Scan(&exists)
	} else {
		err = r.db.QueryRowContext(ctx, query, value).Scan(&exists)
	}
	if err != nil {
		return false, fmt.Errorf("check managed SCM webhooks: %w", err)
	}
	return exists, nil
}

// IssueSyncEnabled reports whether a linked repository has an enabled issue
// sync config. Managed hooks subscribe to issue events only in that state.
func (r *SCMWebhookRepository) IssueSyncEnabled(ctx context.Context, repoID int) (bool, error) {
	var enabled bool
	err := r.db.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM issue_sync_configs WHERE workspace_repository_id = ? AND sync_enabled = ?)",
		repoID, true).Scan(&enabled)
	if err != nil {
		return false, fmt.Errorf("check issue sync config: %w", err)
	}
	return enabled, nil
}

// GetConfig returns the webhook configuration for a linked repository.
func (r *SCMWebhookRepository) GetConfig(ctx context.Context, repoID int) (SCMWebhookConfig, error) {
	var config SCMWebhookConfig
	var lastDelivery sql.NullTime
	var externalID, pendingExternalID, events sql.NullString
	err := r.db.QueryRowContext(ctx, `
		SELECT webhook_key, COALESCE(webhook_external_id, ''), COALESCE(pending_external_id, ''),
		       webhook_secret_encrypted, events, is_active, last_delivery_at
		FROM scm_webhooks
		WHERE workspace_repository_id = ?
	`, repoID).Scan(&config.WebhookKey, &externalID, &pendingExternalID, &config.EncryptedSecret, &events, &config.Active, &lastDelivery)
	if errors.Is(err, sql.ErrNoRows) {
		return SCMWebhookConfig{}, ErrNotFound
	}
	if err != nil {
		return SCMWebhookConfig{}, fmt.Errorf("load SCM webhook config: %w", err)
	}
	config.ExternalID = externalID.String
	config.PendingExternalID = pendingExternalID.String
	config.Events = events.String
	if lastDelivery.Valid {
		config.LastDeliveryAt = &lastDelivery.Time
	}
	return config, nil
}

// RotateConfig creates or rotates a webhook secret. rotateKey controls whether
// an existing callback key is replaced; managed providers (GitHub) must rotate
// the key because the remote hook was registered against the new URL.
func (r *SCMWebhookRepository) RotateConfig(ctx context.Context, repoID int, newKey, encryptedSecret, events, externalID string, rotateKey bool) (string, error) {
	return r.RotateConfigWithPending(ctx, repoID, newKey, encryptedSecret, events, externalID, "", rotateKey)
}

// RotateConfigWithPending persists the replacement hook together with the
// outgoing hook ID so a failed remote deletion can be retried after a reload.
// The pending ID is cleared only by ClearPendingExternalID after the provider
// confirms the deletion.
func (r *SCMWebhookRepository) RotateConfigWithPending(ctx context.Context, repoID int, newKey, encryptedSecret, events, externalID, pendingExternalID string, rotateKey bool) (string, error) {
	var key string
	err := r.db.QueryRowContext(ctx, `SELECT webhook_key FROM scm_webhooks WHERE workspace_repository_id = ?`, repoID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		key = newKey
		_, err = r.db.ExecWriteContext(ctx, `
			INSERT INTO scm_webhooks(workspace_repository_id, webhook_key, webhook_external_id,
				pending_external_id, webhook_secret_encrypted, events, is_active)
			VALUES (?, ?, ?, ?, ?, ?, true)
		`, repoID, key, nullWebhookString(externalID), nullWebhookString(pendingExternalID), encryptedSecret, events)
	} else if err == nil {
		if rotateKey {
			_, err = r.db.ExecWriteContext(ctx, `
				UPDATE scm_webhooks
				SET webhook_key = ?, webhook_secret_encrypted = ?, webhook_external_id = ?,
				    pending_external_id = ?, events = ?, is_active = true, updated_at = CURRENT_TIMESTAMP
				WHERE workspace_repository_id = ?
			`, newKey, encryptedSecret, nullWebhookString(externalID), nullWebhookString(pendingExternalID), events, repoID)
			if err == nil {
				key = newKey
			}
		} else {
			_, err = r.db.ExecWriteContext(ctx, `
				UPDATE scm_webhooks
				SET webhook_secret_encrypted = ?, webhook_external_id = ?, pending_external_id = ?,
				    events = ?, is_active = true, updated_at = CURRENT_TIMESTAMP
				WHERE workspace_repository_id = ?
			`, encryptedSecret, nullWebhookString(externalID), nullWebhookString(pendingExternalID), events, repoID)
		}
	}
	if err != nil {
		return "", fmt.Errorf("rotate SCM webhook config: %w", err)
	}
	return key, nil
}

// ClearPendingExternalID clears a pending deletion only when it still names the
// hook the caller just removed. A concurrent rotation's newer pending ID is
// preserved.
func (r *SCMWebhookRepository) ClearPendingExternalID(ctx context.Context, repoID int, externalID string) error {
	if externalID == "" {
		return nil
	}
	if _, err := r.db.ExecWriteContext(ctx, `
		UPDATE scm_webhooks
		SET pending_external_id = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE workspace_repository_id = ? AND pending_external_id = ?
	`, repoID, externalID); err != nil {
		return fmt.Errorf("clear pending SCM webhook deletion: %w", err)
	}
	return nil
}

func nullWebhookString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// UpdateEvents stores the subscription set the managed hook now has.
func (r *SCMWebhookRepository) UpdateEvents(ctx context.Context, repoID int, events string) error {
	if _, err := r.db.ExecWriteContext(ctx, `
		UPDATE scm_webhooks
		SET events = ?, updated_at = CURRENT_TIMESTAMP
		WHERE workspace_repository_id = ?
	`, events, repoID); err != nil {
		return fmt.Errorf("update SCM webhook events: %w", err)
	}
	return nil
}

// DeleteConfig removes a linked repository's webhook configuration.
func (r *SCMWebhookRepository) DeleteConfig(ctx context.Context, repoID int) error {
	if _, err := r.db.ExecWriteContext(ctx, `DELETE FROM scm_webhooks WHERE workspace_repository_id = ?`, repoID); err != nil {
		return fmt.Errorf("delete SCM webhook config: %w", err)
	}
	return nil
}

// GetTargetByKey returns an active webhook target and its validation metadata.
func (r *SCMWebhookRepository) GetTargetByKey(ctx context.Context, key string) (SCMWebhookTarget, error) {
	var target SCMWebhookTarget
	err := r.db.QueryRowContext(ctx, `
		SELECT sw.id, sw.workspace_repository_id, sw.webhook_secret_encrypted,
		       wr.repository_external_id, sp.provider_type
		FROM scm_webhooks sw
		JOIN workspace_repositories wr ON wr.id = sw.workspace_repository_id
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		WHERE sw.webhook_key = ? AND sw.is_active = true AND wr.is_active = true
	`, key).Scan(
		&target.ID,
		&target.WorkspaceRepositoryID,
		&target.EncryptedSecret,
		&target.RepositoryExternalID,
		&target.ProviderType,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return SCMWebhookTarget{}, ErrNotFound
	}
	if err != nil {
		return SCMWebhookTarget{}, fmt.Errorf("load SCM webhook target: %w", err)
	}
	return target, nil
}

// RecordPendingDelivery records a deduplicated delivery and updates webhook activity.
// Both writes share a transaction so a failed activity update cannot leave an
// unscheduled pending delivery behind.
func (r *SCMWebhookRepository) RecordPendingDelivery(ctx context.Context, webhookID int, deliveryID, eventType, summary string) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin SCM webhook delivery tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, `
		INSERT INTO scm_webhook_deliveries(scm_webhook_id, delivery_id, event_type, payload_summary, status)
		VALUES (?, ?, ?, ?, 'pending') ON CONFLICT DO NOTHING
	`, webhookID, deliveryID, eventType, summary)
	if err != nil {
		return false, fmt.Errorf("record pending SCM webhook delivery: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read pending SCM webhook delivery result: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE scm_webhooks
		SET last_delivery_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, webhookID); err != nil {
		return false, fmt.Errorf("update SCM webhook activity: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit SCM webhook delivery: %w", err)
	}
	return inserted > 0, nil
}

// CompleteDelivery records the final delivery outcome.
func (r *SCMWebhookRepository) CompleteDelivery(
	ctx context.Context,
	webhookID int,
	deliveryID, status, errorMessage string,
	processingTime time.Duration,
) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE scm_webhook_deliveries
		SET status = ?, error_message = ?, processing_time_ms = ?, updated_at = CURRENT_TIMESTAMP
		WHERE scm_webhook_id = ? AND delivery_id = ?
	`, status, errorMessage, processingTime.Milliseconds(), webhookID, deliveryID)
	if err != nil {
		return fmt.Errorf("complete SCM webhook delivery: %w", err)
	}
	return nil
}
