package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"windshift/internal/database"
	"windshift/internal/models"
)

// RunnerRepository persists runner enrollment and instance records.
type RunnerRepository struct {
	db database.Database
}

func NewRunnerRepository(db database.Database) *RunnerRepository {
	return &RunnerRepository{db: db}
}

func nullTimeArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// InsertRegistrationToken stores a new pool-scoped registration token (by
// hash) and returns its id.
func (r *RunnerRepository) InsertRegistrationToken(ctx context.Context, poolID int, tokenHash, tokenPrefix, description string, createdBy *int, expiresAt *time.Time) (int, error) {
	var id int64
	err := r.db.QueryRowWriteContext(ctx, `
		INSERT INTO runner_registration_tokens(pool_capability_id, token_hash, token_prefix, description, created_by_user_id, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)
		RETURNING id
	`,
		poolID, tokenHash, tokenPrefix, description, nullIntArg(createdBy), nullTimeArg(expiresAt),
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert runner registration token: %w", err)
	}
	return int(id), nil
}

// IsEnabledRunnerPool checks the pool behind a soft reference.
func (r *RunnerRepository) IsEnabledRunnerPool(ctx context.Context, poolID int) (bool, error) {
	var enabled bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM action_capabilities
			WHERE id = ? AND capability_type = ? AND is_enabled = true
		)
	`, poolID, models.CapabilityRunnerPool).Scan(&enabled)
	if err != nil {
		return false, fmt.Errorf("check enabled runner pool: %w", err)
	}
	return enabled, nil
}

// GetActiveRegistrationTokenByHash returns the registration token matching
// the hash that is neither revoked nor expired as of now. Returns
// sql.ErrNoRows when no such active token exists.
func (r *RunnerRepository) GetActiveRegistrationTokenByHash(ctx context.Context, tokenHash string, now time.Time) (*models.RunnerRegistrationToken, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, pool_capability_id, token_prefix, description, created_by_user_id, created_at, expires_at, revoked_at
		FROM runner_registration_tokens
		WHERE token_hash = ?
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)
	`, tokenHash, now)
	return scanRegistrationToken(row)
}

// RevokeRegistrationToken marks a registration token revoked. Idempotent:
// re-revoking leaves the original revoked_at in place.
func (r *RunnerRepository) RevokeRegistrationToken(ctx context.Context, id int, now time.Time) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE runner_registration_tokens SET revoked_at = ?
		WHERE id = ? AND revoked_at IS NULL
	`, now, id)
	if err != nil {
		return fmt.Errorf("revoke runner registration token: %w", err)
	}
	return nil
}

// ConsumeRegistrationToken reports whether this call marked the token used.
func (r *RunnerRepository) ConsumeRegistrationToken(ctx context.Context, id int, now time.Time) (bool, error) {
	res, err := r.db.ExecWriteContext(ctx, `
		UPDATE runner_registration_tokens SET revoked_at = ?
		WHERE id = ? AND revoked_at IS NULL
		  AND EXISTS (
			SELECT 1 FROM action_capabilities ac
			WHERE ac.id = runner_registration_tokens.pool_capability_id
			  AND ac.capability_type = ?
			  AND ac.is_enabled = true
		  )
	`, now, id, models.CapabilityRunnerPool)
	if err != nil {
		return false, fmt.Errorf("consume runner registration token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("consume runner registration token: rows affected: %w", err)
	}
	return n == 1, nil
}

// ListRegistrationTokensForPool includes revoked and expired metadata, newest first.
func (r *RunnerRepository) ListRegistrationTokensForPool(ctx context.Context, poolID int) ([]*models.RunnerRegistrationToken, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, pool_capability_id, token_prefix, description, created_by_user_id, created_at, expires_at, revoked_at
		FROM runner_registration_tokens
		WHERE pool_capability_id = ?
		ORDER BY created_at DESC, id DESC
	`, poolID)
	if err != nil {
		return nil, fmt.Errorf("list runner registration tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*models.RunnerRegistrationToken
	for rows.Next() {
		tok, err := scanRegistrationToken(rows)
		if err != nil {
			return nil, fmt.Errorf("scan runner registration token: %w", err)
		}
		out = append(out, tok)
	}
	return out, rows.Err()
}

// ListInstancesForPool includes revoked instances, newest first.
func (r *RunnerRepository) ListInstancesForPool(ctx context.Context, poolID int) ([]*models.RunnerInstance, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, pool_capability_id, name, status, registered_at, last_heartbeat_at, revoked_at
		FROM runner_instances
		WHERE pool_capability_id = ?
		ORDER BY registered_at DESC, id DESC
	`, poolID)
	if err != nil {
		return nil, fmt.Errorf("list runner instances: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*models.RunnerInstance
	for rows.Next() {
		inst, err := scanInstance(rows)
		if err != nil {
			return nil, fmt.Errorf("scan runner instance: %w", err)
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

// InsertInstance stores a newly-registered runner (by credential hash) in
// the active state and returns its id.
func (r *RunnerRepository) InsertInstance(ctx context.Context, poolID int, name, credentialHash string, now time.Time) (int, error) {
	var id int64
	err := r.db.QueryRowWriteContext(ctx, `
		INSERT INTO runner_instances(pool_capability_id, name, credential_hash, status, registered_at)
		VALUES (?, ?, ?, ?, ?)
		RETURNING id
	`,
		poolID, name, credentialHash, models.RunnerInstanceStatusActive, now,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert runner instance: %w", err)
	}
	return int(id), nil
}

// GetActiveInstanceByCredentialHash returns the active runner instance whose
// credential hashes to the given value, or sql.ErrNoRows if none is active.
func (r *RunnerRepository) GetActiveInstanceByCredentialHash(ctx context.Context, credentialHash string) (*models.RunnerInstance, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, pool_capability_id, name, status, registered_at, last_heartbeat_at, revoked_at
		FROM runner_instances
		WHERE credential_hash = ? AND status = ? AND revoked_at IS NULL
	`, credentialHash, models.RunnerInstanceStatusActive)
	return scanInstance(row)
}

// TouchHeartbeat records a runner's liveness ping. Only active instances are
// updated, so a heartbeat from a revoked runner is a no-op.
func (r *RunnerRepository) TouchHeartbeat(ctx context.Context, id int, now time.Time) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE runner_instances SET last_heartbeat_at = ?
		WHERE id = ? AND status = ?
	`, now, id, models.RunnerInstanceStatusActive)
	if err != nil {
		return fmt.Errorf("touch runner heartbeat: %w", err)
	}
	return nil
}

// RevokeInstance evicts a single runner. Idempotent.
func (r *RunnerRepository) RevokeInstance(ctx context.Context, id int, now time.Time) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE runner_instances SET status = ?, revoked_at = ?
		WHERE id = ? AND status = ?
	`, models.RunnerInstanceStatusRevoked, now, id, models.RunnerInstanceStatusActive)
	if err != nil {
		return fmt.Errorf("revoke runner instance: %w", err)
	}
	return nil
}

// RevokeStaleInstances revokes stale instances and returns the count.
func (r *RunnerRepository) RevokeStaleInstances(ctx context.Context, staleBefore, now time.Time) (int, error) {
	res, err := r.db.ExecWriteContext(ctx, `
		UPDATE runner_instances
		SET status = ?, revoked_at = ?
		WHERE status = ?
		  AND ((last_heartbeat_at IS NOT NULL AND last_heartbeat_at < ?)
		    OR (last_heartbeat_at IS NULL AND registered_at < ?))
	`,
		models.RunnerInstanceStatusRevoked, now,
		models.RunnerInstanceStatusActive, staleBefore, staleBefore,
	)
	if err != nil {
		return 0, fmt.Errorf("revoke stale instances: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("revoke stale instances: rows affected: %w", err)
	}
	return int(n), nil
}

// ListLiveInstancesForPool returns live instances oldest-registered first.
// An instance without a heartbeat is evaluated by registration time.
func (r *RunnerRepository) ListLiveInstancesForPool(ctx context.Context, poolID int, freshSince time.Time) ([]*models.RunnerInstance, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, pool_capability_id, name, status, registered_at, last_heartbeat_at, revoked_at
		FROM runner_instances
		WHERE pool_capability_id = ? AND status = ?
		  AND ((last_heartbeat_at IS NOT NULL AND last_heartbeat_at >= ?)
		    OR (last_heartbeat_at IS NULL AND registered_at >= ?))
		ORDER BY registered_at ASC, id ASC
	`, poolID, models.RunnerInstanceStatusActive, freshSince, freshSince)
	if err != nil {
		return nil, fmt.Errorf("list live instances for pool: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*models.RunnerInstance
	for rows.Next() {
		inst, err := scanInstance(rows)
		if err != nil {
			return nil, fmt.Errorf("scan live runner instance: %w", err)
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

// CountLiveInstancesForPool uses the same freshness rules as ListLiveInstancesForPool.
func (r *RunnerRepository) CountLiveInstancesForPool(ctx context.Context, poolID int, freshSince time.Time) (int, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM runner_instances
		WHERE pool_capability_id = ? AND status = ?
		  AND ((last_heartbeat_at IS NOT NULL AND last_heartbeat_at >= ?)
		    OR (last_heartbeat_at IS NULL AND registered_at >= ?))
	`, poolID, models.RunnerInstanceStatusActive, freshSince, freshSince)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("count live instances for pool: %w", err)
	}
	return n, nil
}

func scanRegistrationToken(row interface{ Scan(...any) error }) (*models.RunnerRegistrationToken, error) {
	tok := &models.RunnerRegistrationToken{}
	var description sql.NullString
	var createdBy sql.NullInt64
	var expiresAt, revokedAt sql.NullTime
	if err := row.Scan(
		&tok.ID, &tok.PoolCapabilityID, &tok.TokenPrefix, &description,
		&createdBy, &tok.CreatedAt, &expiresAt, &revokedAt,
	); err != nil {
		return nil, err
	}
	if description.Valid {
		tok.Description = description.String
	}
	if createdBy.Valid {
		v := int(createdBy.Int64)
		tok.CreatedByUserID = &v
	}
	if expiresAt.Valid {
		tok.ExpiresAt = &expiresAt.Time
	}
	if revokedAt.Valid {
		tok.RevokedAt = &revokedAt.Time
	}
	return tok, nil
}

func scanInstance(row interface{ Scan(...any) error }) (*models.RunnerInstance, error) {
	inst := &models.RunnerInstance{}
	var name sql.NullString
	var lastHeartbeat, revokedAt sql.NullTime
	if err := row.Scan(
		&inst.ID, &inst.PoolCapabilityID, &name, &inst.Status,
		&inst.RegisteredAt, &lastHeartbeat, &revokedAt,
	); err != nil {
		return nil, err
	}
	if name.Valid {
		inst.Name = name.String
	}
	if lastHeartbeat.Valid {
		inst.LastHeartbeatAt = &lastHeartbeat.Time
	}
	if revokedAt.Valid {
		inst.RevokedAt = &revokedAt.Time
	}
	return inst, nil
}
