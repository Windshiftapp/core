package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"windshift/internal/database"
)

// FlagAgentsAllowCentralizedServiceUsers is the centralized identity settings key.
const FlagAgentsAllowCentralizedServiceUsers = "agents.allow_centralized_service_users"

// AllowlistEntry grants one workspace, or all workspaces if WorkspaceID is nil.
type AllowlistEntry struct {
	UserID          int
	WorkspaceID     *int
	Reason          string
	CreatedByUserID *int
	CreatedAt       string
}

// AgentSecurityRepository persists centralized identity policy.
type AgentSecurityRepository struct {
	db database.Database
}

func NewAgentSecurityRepository(db database.Database) *AgentSecurityRepository {
	return &AgentSecurityRepository{db: db}
}

// GetAllowCentralizedServiceUsers defaults to disabled when the row is missing.
func (r *AgentSecurityRepository) GetAllowCentralizedServiceUsers(ctx context.Context) (bool, error) {
	var raw string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = ?`, FlagAgentsAllowCentralizedServiceUsers).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read security flag: %w", err)
	}
	return strings.EqualFold(strings.TrimSpace(raw), "true"), nil
}

func (r *AgentSecurityRepository) SetAllowCentralizedServiceUsers(ctx context.Context, enabled bool) error {
	value := "false"
	if enabled {
		value = "true"
	}
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE system_settings
		SET value = ?, updated_at = CURRENT_TIMESTAMP
		WHERE key = ?
	`, value, FlagAgentsAllowCentralizedServiceUsers)
	if err != nil {
		return fmt.Errorf("write security flag: %w", err)
	}
	return nil
}

// AddAllowlistEntries inserts a batch atomically. An empty workspace list
// inserts one global grant.
func (r *AgentSecurityRepository) AddAllowlistEntries(ctx context.Context, userID int, workspaceIDs []int, createdByUserID *int, reason string) error {
	if userID <= 0 {
		return errors.New("agent security: user_id is required")
	}
	return database.WithTx(r.db, func(tx database.Tx) error {
		if len(workspaceIDs) == 0 {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO global_agent_acting_user_allowlist(user_id, workspace_id, reason, created_by_user_id)
				VALUES (?, NULL, ?, ?)
			`, userID, reason, nullIntArg(createdByUserID))
			if err != nil {
				return fmt.Errorf("insert any-workspace grant: %w", err)
			}
			return nil
		}
		for _, ws := range workspaceIDs {
			if ws <= 0 {
				return fmt.Errorf("workspace id must be positive, got %d", ws)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO global_agent_acting_user_allowlist(user_id, workspace_id, reason, created_by_user_id)
				VALUES (?, ?, ?, ?)
			`, userID, ws, reason, nullIntArg(createdByUserID)); err != nil {
				return fmt.Errorf("insert grant for workspace %d: %w", ws, err)
			}
		}
		return nil
	})
}

// AddAllowlistEntry returns a constraint error for a duplicate grant.
func (r *AgentSecurityRepository) AddAllowlistEntry(ctx context.Context, userID int, workspaceID, createdByUserID *int, reason string) error {
	if userID <= 0 {
		return errors.New("agent security: user_id is required")
	}
	_, err := r.db.ExecWriteContext(ctx, `
		INSERT INTO global_agent_acting_user_allowlist(user_id, workspace_id, reason, created_by_user_id)
		VALUES (?, ?, ?, ?)
	`, userID, nullIntArg(workspaceID), reason, nullIntArg(createdByUserID))
	if err != nil {
		return fmt.Errorf("insert allowlist entry: %w", err)
	}
	return nil
}

// RemoveAllowlistEntry matches exactly one scope and returns the deletion count.
func (r *AgentSecurityRepository) RemoveAllowlistEntry(ctx context.Context, userID int, workspaceID *int) (int64, error) {
	var (
		res sql.Result
		err error
	)
	if workspaceID == nil {
		res, err = r.db.ExecWriteContext(ctx,
			`DELETE FROM global_agent_acting_user_allowlist WHERE user_id = ? AND workspace_id IS NULL`,
			userID,
		)
	} else {
		res, err = r.db.ExecWriteContext(ctx,
			`DELETE FROM global_agent_acting_user_allowlist WHERE user_id = ? AND workspace_id = ?`,
			userID, *workspaceID,
		)
	}
	if err != nil {
		return 0, fmt.Errorf("delete allowlist entry: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ListAllowlist returns grants newest first.
func (r *AgentSecurityRepository) ListAllowlist(ctx context.Context) ([]AllowlistEntry, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT user_id, workspace_id, reason, created_by_user_id, created_at
		FROM global_agent_acting_user_allowlist
		ORDER BY created_at DESC, user_id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list allowlist: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []AllowlistEntry
	for rows.Next() {
		var e AllowlistEntry
		var workspaceID sql.NullInt64
		var createdBy sql.NullInt64
		if err := rows.Scan(&e.UserID, &workspaceID, &e.Reason, &createdBy, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan allowlist entry: %w", err)
		}
		if workspaceID.Valid {
			v := int(workspaceID.Int64)
			e.WorkspaceID = &v
		}
		if createdBy.Valid {
			v := int(createdBy.Int64)
			e.CreatedByUserID = &v
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate allowlist: %w", err)
	}
	return out, nil
}

// IsAllowed checks for a matching grant without consulting the enable flag.
func (r *AgentSecurityRepository) IsAllowed(ctx context.Context, userID, workspaceID int) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM global_agent_acting_user_allowlist
		WHERE user_id = ?
		  AND (workspace_id IS NULL OR workspace_id = ?)
	`, userID, workspaceID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("query allowlist match: %w", err)
	}
	return n > 0, nil
}
