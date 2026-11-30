package services

import (
	"context"
	"errors"
	"fmt"

	"windshift/internal/database"
	"windshift/internal/models"
	"windshift/internal/repository"
)

// WorkspaceUserResolver is the canonical source for users who can act on a
// workspace item. Humans need a workspace grant of item.view; bare system-admin
// reach is not a grant. Agents additionally need a ready binding in that
// workspace.
type WorkspaceUserResolver struct {
	users       *UserReadService
	permissions *PermissionService
	presence    *AgentPresenceService
	roster      *repository.WorkspaceRosterRepository
}

// NewWorkspaceUserResolver constructs a workspace-scoped user resolver.
func NewWorkspaceUserResolver(db database.Database, permissions *PermissionService) *WorkspaceUserResolver {
	return &WorkspaceUserResolver{
		users:       NewUserReadService(db),
		permissions: permissions,
		presence: NewAgentPresenceService(
			repository.NewWorkspaceAgentBindingRepository(db),
			repository.NewRunnerRepository(db),
		),
		roster: repository.NewWorkspaceRosterRepository(db),
	}
}

// List returns active actionable users with fields limited for picker use.
func (r *WorkspaceUserResolver) List(ctx context.Context, workspaceID int) ([]models.User, error) {
	if workspaceID <= 0 {
		return nil, fmt.Errorf("workspace user resolver: invalid workspace id %d", workspaceID)
	}
	if r == nil || r.users == nil || r.permissions == nil || r.presence == nil || r.roster == nil {
		return nil, errors.New("workspace user resolver is not configured")
	}

	candidates, err := r.grantedUsers(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	presence, err := r.presence.ForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("workspace user resolver: %w", err)
	}

	resolved := make([]models.User, 0, len(candidates))
	for _, user := range candidates {
		agentPresence, readyAgent := presence[user.ID]
		if user.IsAgent && !readyAgent {
			continue
		}

		user.Email = ""
		user.Timezone = ""
		user.Language = ""
		if user.IsAgent {
			user.AgentPresence = agentPresence
		}
		resolved = append(resolved, user)
	}
	return resolved, nil
}

// grantedUsers returns the active users the workspace's assignee policy admits.
// A restricted workspace lists only its explicit Editor/Administrator members.
// Otherwise, when the Everyone fallback admits every active user there is no
// per-user grant to evaluate and the directory read is the whole roster;
// failing that, the roster is joined from the workspace grant tables so
// unrelated accounts are never loaded or granted a permission snapshot.
func (r *WorkspaceUserResolver) grantedUsers(ctx context.Context, workspaceID int) ([]models.User, error) {
	policy, err := r.roster.AssigneePolicy(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("workspace user resolver: %w", err)
	}
	if policy.RestrictsToMembers() {
		users, err := r.roster.ListGrantedUsers(ctx, workspaceID, restrictedRosterFilter())
		if err != nil {
			return nil, fmt.Errorf("workspace user resolver: %w", err)
		}
		return users, nil
	}

	everyone, err := r.permissions.EveryoneGrants(workspaceID, models.PermissionItemView)
	if err != nil {
		return nil, fmt.Errorf("workspace user resolver: %w", err)
	}
	if everyone {
		users, err := r.users.ListAll()
		if err != nil {
			return nil, fmt.Errorf("workspace user resolver: list users: %w", err)
		}
		return users, nil
	}

	users, err := r.roster.ListGrantedUsers(ctx, workspaceID, repository.WorkspaceRosterFilter{
		PermissionKey: models.PermissionItemView,
	})
	if err != nil {
		return nil, fmt.Errorf("workspace user resolver: %w", err)
	}
	return users, nil
}

// restrictedRosterFilter limits a roster to the built-in roles a members-only
// workspace keeps assignable.
func restrictedRosterFilter() repository.WorkspaceRosterFilter {
	return repository.WorkspaceRosterFilter{
		PermissionKey:   models.PermissionItemView,
		RoleBuiltinKeys: models.AssignableWorkspaceRoleKeys(),
	}
}

// CanAct reports whether an active user belongs in the workspace picker
// roster. It uses the same permission and binding rules as List.
func (r *WorkspaceUserResolver) CanAct(ctx context.Context, userID, workspaceID int) (bool, error) {
	if userID <= 0 || workspaceID <= 0 {
		return false, nil
	}
	if r == nil || r.users == nil || r.permissions == nil || r.presence == nil || r.roster == nil {
		return false, errors.New("workspace user resolver is not configured")
	}

	user, err := r.users.GetByID(userID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("workspace user resolver: get user %d: %w", userID, err)
	}
	if !user.IsActive {
		return false, nil
	}
	if user.IsAgent {
		presence, err := r.presence.ForWorkspace(ctx, workspaceID)
		if err != nil {
			return false, fmt.Errorf("workspace user resolver: %w", err)
		}
		if _, ready := presence[userID]; !ready {
			return false, nil
		}
	}

	allowed, err := r.granted(ctx, userID, workspaceID)
	if err != nil {
		return false, fmt.Errorf("workspace user resolver: check access for user %d: %w", userID, err)
	}
	return allowed, nil
}

// granted applies the workspace's assignee policy to one user. Restricted
// workspaces use the same grant query as the roster; otherwise the workspace
// grant snapshot decides.
func (r *WorkspaceUserResolver) granted(ctx context.Context, userID, workspaceID int) (bool, error) {
	policy, err := r.roster.AssigneePolicy(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("workspace user resolver: %w", err)
	}
	if policy.RestrictsToMembers() {
		return r.roster.IsGrantedUser(ctx, workspaceID, userID, restrictedRosterFilter())
	}
	return r.permissions.HasWorkspaceGrant(userID, workspaceID, models.PermissionItemView)
}

// CanActInWorkspace adapts CanAct to synchronous validation interfaces.
func (r *WorkspaceUserResolver) CanActInWorkspace(userID, workspaceID int) (bool, error) {
	return r.CanAct(context.Background(), userID, workspaceID)
}
