package repository

import (
	"context"
	"database/sql"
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
	// RoleBuiltinKey optionally restricts the roster to grants made through one
	// built-in workspace role. Empty accepts any enabled role grant and
	// personal-workspace ownership.
	RoleBuiltinKey string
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

	query, args := rosterGrantQuery(workspaceID, filter)
	rows, err := r.db.QueryContext(ctx, query, args...)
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

// rosterGrantQuery builds the roster statement: one CTE of grant-holder ids,
// then the active users whose own id or owner id is in it. The id lookups keep
// the plan on the users primary key and idx_users_agent_owner instead of
// walking the directory.
func rosterGrantQuery(workspaceID int, filter WorkspaceRosterFilter) (query string, args []any) {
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
	if filter.RoleBuiltinKey != "" {
		sqlText.WriteString(`
	  AND wr.builtin_key = ?`)
		args = append(args, filter.RoleBuiltinKey)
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
	if filter.RoleBuiltinKey != "" {
		sqlText.WriteString(`
	  AND wr.builtin_key = ?`)
		args = append(args, filter.RoleBuiltinKey)
	}

	// Personal workspace ownership grants every permission key, so it counts as
	// a grant of the filtered permission whatever the key is. It is not a role
	// grant, so a role-filtered roster skips it.
	if filter.RoleBuiltinKey == "" {
		sqlText.WriteString(`
	UNION
	SELECT w.owner_id
	FROM workspaces w
	WHERE w.id = ? AND w.is_personal = true AND w.active = true AND w.owner_id IS NOT NULL`)
		args = append(args, workspaceID)
	}

	sqlText.WriteString(`
)
SELECT u.id, u.username, u.first_name, u.last_name, u.is_active, u.avatar_url,
       COALESCE(u.is_agent, false), u.created_at
FROM users u
WHERE u.is_active = true
  AND (
	u.id IN (SELECT user_id FROM granted)
	OR (COALESCE(u.is_agent, false) = true AND u.agent_owner_user_id IN (SELECT user_id FROM granted))
  )
ORDER BY u.first_name, u.last_name, u.id`)

	return sqlText.String(), args
}
