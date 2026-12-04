package scm

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"windshift/internal/models"
	"windshift/internal/repository"
)

// IssueSyncPollInterval is the steady-state polling cadence for issue sync.
// Webhooks only shorten the latency for a single issue; polling remains the
// recovery path for missed deliveries.
const IssueSyncPollInterval = 5 * time.Minute

const issueSyncWebhookHealthOperation = repository.SCMHealthOperationIssueSyncWebhook

// IssueSyncWebhookState describes the effective inbound mode for one linked
// repository. Configured reports a stored remote hook ID, Subscribed reports
// that the hook's applied subscription set includes issue events, and
// DeliveryConfirmed reports that at least one delivery has arrived. A hook that
// exists with only base events stays on polling-only mode: a provider that
// rejected the issue-event PATCH still sends repository activity, but issue
// updates only arrive through polling.
type IssueSyncWebhookState struct {
	ConnectionID      int        `json:"-"`
	ProviderType      string     `json:"-"`
	Managed           bool       `json:"managed"`
	Configured        bool       `json:"configured"`
	Subscribed        bool       `json:"subscribed"`
	DeliveryConfirmed bool       `json:"delivery_confirmed"`
	Active            bool       `json:"active"`
	LastDeliveryAt    *time.Time `json:"last_delivery_at,omitempty"`
	LastAttemptAt     *time.Time `json:"last_attempt_at,omitempty"`
	LastSuccessAt     *time.Time `json:"last_success_at,omitempty"`
	LastFailureAt     *time.Time `json:"last_failure_at,omitempty"`
	ProvisionFailed   bool       `json:"provision_failed"`
	ProvisionError    string     `json:"provision_error,omitempty"`
}

// GetWebhookState loads the managed-hook and provisioning status for a linked
// repository. It is read-only and safe to call from the settings view.
func (s *IssueSyncService) GetWebhookState(ctx context.Context, workspaceRepositoryID int) (IssueSyncWebhookState, error) {
	var state IssueSyncWebhookState
	err := s.db.QueryRowContext(ctx, `
		SELECT wsc.id, sp.provider_type
		FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		WHERE wr.id = ?
	`, workspaceRepositoryID).Scan(&state.ConnectionID, &state.ProviderType)
	if err != nil {
		return IssueSyncWebhookState{}, fmt.Errorf("load repository provider: %w", err)
	}
	state.Managed = state.ProviderType == string(models.SCMProviderTypeGitHub) ||
		state.ProviderType == string(models.SCMProviderTypeGitea)

	var active bool
	var lastDelivery sql.NullTime
	var events string
	err = s.db.QueryRowContext(ctx, `
		SELECT is_active, last_delivery_at, COALESCE(events, '[]')
		FROM scm_webhooks
		WHERE workspace_repository_id = ? AND COALESCE(webhook_external_id, '') <> ''
	`, workspaceRepositoryID).Scan(&active, &lastDelivery, &events)
	switch {
	case err == nil:
		state.Configured = true
		state.Active = active
		state.Subscribed = webhookEventsIncludeIssueEvents(events)
		if lastDelivery.Valid {
			state.LastDeliveryAt = &lastDelivery.Time
			state.DeliveryConfirmed = true
		}
	case err != sql.ErrNoRows:
		return IssueSyncWebhookState{}, fmt.Errorf("load repository webhook: %w", err)
	}

	var attemptAt, successAt, failureAt sql.NullTime
	var lastError sql.NullString
	err = s.db.QueryRowContext(ctx, `
		SELECT last_attempt_at, last_success_at, last_failure_at, last_error
		FROM scm_connection_health
		WHERE workspace_scm_connection_id = ? AND operation = ?
	`, state.ConnectionID, issueSyncWebhookHealthOperation).Scan(&attemptAt, &successAt, &failureAt, &lastError)
	switch {
	case err == nil:
		if attemptAt.Valid {
			state.LastAttemptAt = &attemptAt.Time
		}
		if successAt.Valid {
			state.LastSuccessAt = &successAt.Time
		}
		if failureAt.Valid {
			state.LastFailureAt = &failureAt.Time
		}
		if lastError.Valid {
			state.ProvisionError = lastError.String
			state.ProvisionFailed = failureAt.Valid && (!successAt.Valid || failureAt.Time.After(successAt.Time))
		}
	case err != sql.ErrNoRows:
		return IssueSyncWebhookState{}, fmt.Errorf("load webhook provisioning health: %w", err)
	}

	return state, nil
}

// webhookEventsIncludeIssueEvents reports whether the stored subscription set
// (written only after a successful remote update) carries issue traffic.
func webhookEventsIncludeIssueEvents(raw string) bool {
	var events []string
	if json.Unmarshal([]byte(raw), &events) != nil {
		return false
	}
	issue, comment := false, false
	for _, event := range events {
		switch event {
		case "issues":
			issue = true
		case "issue_comment":
			comment = true
		}
	}
	return issue && comment
}

// RecordWebhookProvisioning stores the outcome of the one-time provisioning
// attempt for a linked repository, so the settings view can explain a denied
// registration without retrying it on every poll.
func (s *IssueSyncService) RecordWebhookProvisioning(ctx context.Context, workspaceRepositoryID int, setupErr error) error {
	state, err := s.GetWebhookState(ctx, workspaceRepositoryID)
	if err != nil {
		return err
	}
	result := repository.SCMHealthResult{
		ConnectionID:     state.ConnectionID,
		Operation:        issueSyncWebhookHealthOperation,
		CheckedResources: 1,
	}
	if setupErr != nil {
		result.FailedResources = 1
		result.LastError = setupErr.Error()
	}
	health := repository.NewSCMHealthRepository(s.db)
	if _, err := health.RecordResult(ctx, result); err != nil {
		return fmt.Errorf("record webhook provisioning health: %w", err)
	}
	return nil
}
