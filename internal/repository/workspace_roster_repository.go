package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"windshift/internal/database"
	"windshift/internal/models"
)

// WorkspaceRosterRepository resolves workspace-scoped grants into a user
// roster. It exists so a bounded roster read replaces loading the instance
// directory and running a permission check per candidate.
//
// The grant joins mirror the permission snapshot builder
// (permissionCacheBuilder.loadWorkspaceRolePermissions,
// loadGroupRolePermissions and loadPersonalWorkspacePermissions); the
// resolver-equivalence tests in the test repository pin the two paths together.
type WorkspaceRosterRepository struct {
	db database.Database
}

// NewWorkspaceRosterRepository creates a WorkspaceRosterRepository.
func NewWorkspaceRosterRepository(db database.Database) *WorkspaceRosterRepository {
	return &WorkspaceRosterRepository{db: db}
}

// WorkspaceRosterFilter selects the grant a listed user must hold.
type WorkspaceRosterFilter struct {
	// PermissionKey is the workspace permission the grant must include, for
	// example models.PermissionItemView.
	PermissionKey string
	// RoleBuiltinKeys optionally restricts the roster to grants made through
	// these built-in workspace roles. Empty accepts any enabled role grant.
	RoleBuiltinKeys []string
}

// WorkspaceAssigneePolicy is the workspace's assignee-roster setting.
type WorkspaceAssigneePolicy struct {
	// Found is false when the workspace does not exist; callers keep the
	// unrestricted behavior and let the grant check deny.
	Found bool
	// Restricted limits the roster to the roles named by the resolver instead
	// of admitting every user the Everyone fallback covers.
	Restricted bool
	// Personal marks a personal workspace, where ownership is the only grant.
	// The restriction does not apply: it would leave the owner unassignable.
	Personal bool
}

// RestrictsToMembers reports whether the policy limits the roster.
func (p WorkspaceAssigneePolicy) RestrictsToMembers() bool {
	return p.Found && p.Restricted && !p.Personal
}

// AssigneePolicy reads the workspace's assignee restriction.
func (r *WorkspaceRosterRepository) AssigneePolicy(ctx context.Context, workspaceID int) (WorkspaceAssigneePolicy, error) {
	if workspaceID <= 0 {
		return WorkspaceAssigneePolicy{}, nil
	}
	var policy WorkspaceAssigneePolicy
	err := r.db.QueryRowContext(ctx,
		`SELECT restrict_assignees_to_members, is_personal FROM workspaces WHERE id = ?`,
		workspaceID,
	).Scan(&policy.Restricted, &policy.Personal)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceAssigneePolicy{}, nil
	}
	if err != nil {
		return WorkspaceAssigneePolicy{}, fmt.Errorf("workspace roster: read assignee policy for workspace %d: %w", workspaceID, err)
	}
	policy.Found = true
	return policy, nil
}

// ListGrantedUsers returns active users whose workspace grants include the
// filter's permission. Owned agents inherit the owner's grants, so an agent is
// listed when its owner holds the grant. Fields are limited to what a picker
// needs; email, timezone, and language are never read.
func (r *WorkspaceRosterRepository) ListGrantedUsers(ctx context.Context, workspaceID int, filter WorkspaceRosterFilter) ([]models.User, error) {
	if workspaceID <= 0 {
		return []models.User{}, nil
	}
	if filter.PermissionKey == "" {
		return nil, fmt.Errorf("workspace roster: permission key is required")
	}

	cte, args := rosterGrantCTE(workspaceID, filter)
	rows, err := r.db.QueryContext(ctx, cte+`
SELECT u.id, u.username, u.first_name, u.last_name, u.is_active, u.avatar_url,
       COALESCE(u.is_agent, false), u.created_at
FROM users u
WHERE u.is_active = true
  AND (`+rosterGrantMatchSQL+`)
ORDER BY u.first_name, u.last_name, u.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("workspace roster: list granted users: %w", err)
	}
	defer func() { _ = rows.Close() }()

	users := make([]models.User, 0)
	for rows.Next() {
		var user models.User
		var avatarURL sql.NullString
		if err := rows.Scan(
			&user.ID, &user.Username, &user.FirstName, &user.LastName, &user.IsActive,
			&avatarURL, &user.IsAgent, &user.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("workspace roster: scan user: %w", err)
		}
		if avatarURL.Valid {
			user.AvatarURL = avatarURL.String
		}
		user.FullName = user.FirstName + " " + user.LastName
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("workspace roster: iterate granted users: %w", err)
	}
	return users, nil
}

// IsGrantedUser reports whether one active user holds the filter's grant. It
// runs the same grant query as ListGrantedUsers narrowed to that user, so the
// write-path check and the roster cannot diverge.
func (r *WorkspaceRosterRepository) IsGrantedUser(ctx context.Context, workspaceID, userID int, filter WorkspaceRosterFilter) (bool, error) {
	if workspaceID <= 0 || userID <= 0 {
		return false, nil
	}
	if filter.PermissionKey == "" {
		return false, fmt.Errorf("workspace roster: permission key is required")
	}

	cte, args := rosterGrantCTE(workspaceID, filter)
	args = append(args, userID)
	var granted bool
	if err := r.db.QueryRowContext(ctx, cte+`
SELECT EXISTS(
	SELECT 1
	FROM users u
	WHERE u.is_active = true
	  AND u.id = ?
	  AND (`+rosterGrantMatchSQL+`)
)`, args...).Scan(&granted); err != nil {
		return false, fmt.Errorf("workspace roster: check granted user %d: %w", userID, err)
	}
	return granted, nil
}

// rosterGrantMatchSQL matches a user by its own id or by its owner's id, which
// is how an owned agent inherits the owner's grants.
const rosterGrantMatchSQL = `u.id IN (SELECT user_id FROM granted)
	OR (COALESCE(u.is_agent, false) = true AND u.agent_owner_user_id IN (SELECT user_id FROM granted))`

// rosterGrantCTE builds the grant-holder CTE: enabled role grants, grants
// through active groups, and personal-workspace ownership. Personal ownership
// grants every permission key, and it is the only grant a personal workspace
// has, so it stays in the CTE even when the roster is role-filtered.
func rosterGrantCTE(workspaceID int, filter WorkspaceRosterFilter) (cte string, args []any) {
	var sqlText strings.Builder
	args = make([]any, 0, 8)

	sqlText.WriteString(`WITH granted (user_id) AS (
	SELECT uwr.user_id
	FROM user_workspace_roles uwr
	JOIN workspace_roles wr ON wr.id = uwr.role_id AND wr.permissions_enabled = true
	JOIN role_permissions rp ON rp.role_id = uwr.role_id
	JOIN permissions p ON p.id = rp.permission_id
	WHERE uwr.workspace_id = ?`)
	args = append(args, workspaceID)
	sqlText.WriteString(`
	  AND p.permission_key = ?`)
	args = append(args, filter.PermissionKey)
	if len(filter.RoleBuiltinKeys) > 0 {
		sqlText.WriteString(`
	  AND wr.builtin_key IN (` + placeholders(len(filter.RoleBuiltinKeys)) + `)`)
		for _, key := range filter.RoleBuiltinKeys {
			args = append(args, key)
		}
	}

	sqlText.WriteString(`
	UNION
	SELECT gm.user_id
	FROM group_members gm
	JOIN groups g ON g.id = gm.group_id AND g.is_active = true
	JOIN group_workspace_roles gwr ON gwr.group_id = gm.group_id AND gwr.workspace_id = ?
	JOIN workspace_roles wr ON wr.id = gwr.role_id AND wr.permissions_enabled = true
	JOIN role_permissions rp ON rp.role_id = gwr.role_id
	JOIN permissions p ON p.id = rp.permission_id
	WHERE p.permission_key = ?`)
	args = append(args, workspaceID, filter.PermissionKey)
	if len(filter.RoleBuiltinKeys) > 0 {
		sqlText.WriteString(`
	  AND wr.builtin_key IN (` + placeholders(len(filter.RoleBuiltinKeys)) + `)`)
		for _, key := range filter.RoleBuiltinKeys {
			args = append(args, key)
		}
	}

	sqlText.WriteString(`
	UNION
	SELECT w.owner_id
	FROM workspaces w
	WHERE w.id = ? AND w.is_personal = true AND w.active = true AND w.owner_id IS NOT NULL
)
`)
	args = append(args, workspaceID)

	return sqlText.String(), args
}
