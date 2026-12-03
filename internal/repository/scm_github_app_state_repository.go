package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"windshift/internal/database"
)

// SCMGitHubAppSetupState is one pending GitHub App Manifest or installation
// handshake. The plaintext state is never stored; StateHash is SHA-256.
type SCMGitHubAppSetupState struct {
	ProviderID int
	UserID     int
	Action     string
	Flow       string
	ExpiresAt  time.Time
}

// SCMGitHubAppStateRepository persists one-time GitHub App setup states.
type SCMGitHubAppStateRepository struct {
	db database.Database
}

func NewSCMGitHubAppStateRepository(db database.Database) *SCMGitHubAppStateRepository {
	return &SCMGitHubAppStateRepository{db: db}
}

// Create stores a new state. Callers must hash the plaintext before calling.
func (r *SCMGitHubAppStateRepository) Create(ctx context.Context, stateHash string, providerID, userID int, action, flow string, expiresAt time.Time) error {
	_, err := r.db.ExecWriteContext(ctx, `
		INSERT INTO scm_github_app_setup_states
			(state_hash, provider_id, user_id, action, flow, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, stateHash, providerID, userID, action, flow, expiresAt)
	if err != nil {
		return fmt.Errorf("create GitHub App setup state: %w", err)
	}
	return nil
}

// Consume atomically marks a state used and returns its binding. Replayed,
// expired, or wrong-user states return ErrNotFound so callers cannot
// distinguish them from an unknown state.
func (r *SCMGitHubAppStateRepository) Consume(ctx context.Context, stateHash string, userID int, expectedAction string) (SCMGitHubAppSetupState, error) {
	var state SCMGitHubAppSetupState
	err := r.db.QueryRowWriteContext(ctx, `
		UPDATE scm_github_app_setup_states
		SET consumed_at = CURRENT_TIMESTAMP
		WHERE state_hash = ?
		  AND user_id = ?
		  AND action = ?
		  AND consumed_at IS NULL
		  AND expires_at > CURRENT_TIMESTAMP
		RETURNING provider_id, user_id, action, flow, expires_at
	`, stateHash, userID, expectedAction).Scan(&state.ProviderID, &state.UserID, &state.Action, &state.Flow, &state.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SCMGitHubAppSetupState{}, ErrNotFound
	}
	if err != nil {
		return SCMGitHubAppSetupState{}, fmt.Errorf("consume GitHub App setup state: %w", err)
	}
	return state, nil
}

// DeleteExpired removes stale states. It runs from the existing SCM OAuth
// cleanup loop; a failure only delays cleanup.
func (r *SCMGitHubAppStateRepository) DeleteExpired(ctx context.Context) (int64, error) {
	result, err := r.db.ExecWriteContext(ctx, `
		DELETE FROM scm_github_app_setup_states
		WHERE expires_at < CURRENT_TIMESTAMP
	`)
	if err != nil {
		return 0, fmt.Errorf("delete expired GitHub App setup states: %w", err)
	}
	return result.RowsAffected()
}

// DeleteForProvider removes pending states when a draft provider is discarded.
func (r *SCMGitHubAppStateRepository) DeleteForProvider(ctx context.Context, providerID int) error {
	if _, err := r.db.ExecWriteContext(ctx, `
		DELETE FROM scm_github_app_setup_states WHERE provider_id = ?
	`, providerID); err != nil {
		return fmt.Errorf("delete GitHub App setup states for provider %d: %w", providerID, err)
	}
	return nil
}
