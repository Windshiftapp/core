package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"windshift/internal/cacheutil"
	"windshift/internal/database"
	"windshift/internal/models"
	"windshift/internal/repository"

	"golang.org/x/sync/singleflight"
)

// PermissionService handles cached permission resolution
type PermissionService struct {
	cache           *cacheutil.TypedCache[*models.UserPermissionCache]
	db              database.Database
	itemRepo        *repository.ItemRepository
	cacheCommitMu   sync.RWMutex
	cacheGeneration atomic.Uint64

	// everyone holds the user-independent Everyone fallback, shared by every
	// snapshot. It is rebuilt when an authorization mutation advances
	// everyoneGeneration.
	everyone           atomic.Pointer[everyoneTable]
	everyoneGeneration atomic.Uint64
	everyoneLoads      singleflight.Group

	// snapshotLoads coalesces concurrent cold snapshot builds. The flight is
	// keyed by the permission generation as well as the user, so a request that
	// starts after a revocation cannot join a flight that is still carrying the
	// previous generation's grants.
	snapshotLoads singleflight.Group

	workspaceAccess *workspaceAccessCache
	closeOnce       sync.Once
	closeErr        error

	hits                 int64
	misses               int64
	errors               int64
	permissionCheckCount int64
	permissionCheckNanos int64
	// permissionSnapshotDecodes is retained for the diagnostics contract. The
	// typed cache hands out decoded snapshots, so nothing decodes on the check
	// path and this counter must stay at zero.
	permissionSnapshotDecodes atomic.Uint64

	ttl       time.Duration
	batchSize int

	allPermissionKeys []string
}

// PermissionCacheConfig represents configuration for the permission cache
type PermissionCacheConfig struct {
	TTL             time.Duration `json:"ttl"`               // Default: 15min
	MaxCacheSize    int           `json:"max_cache_size"`    // Legacy MiB budget; seeds MaxEntries when unset
	MaxEntries      int           `json:"max_entries"`       // Entry bound; 0 derives from MaxCacheSize
	WarmupOnStartup bool          `json:"warmup_on_startup"` // Default: true
	PreWarmActive   bool          `json:"pre_warm_active"`   // Default: true
	BatchSize       int           `json:"batch_size"`        // Default: 100
}

// permissionSnapshotEstimateBytes is the rough working-set cost of one cached
// snapshot, used to translate the legacy MiB budget into an entry bound. After
// the Everyone fallback was hoisted out of snapshots, a snapshot is bounded by
// the user's own grants rather than the instance workspace count.
const permissionSnapshotEstimateBytes = 16 * 1024

// permissionCacheMaxEntries resolves the entry bound, preferring an explicit
// MaxEntries and otherwise deriving one from the legacy MiB budget.
func permissionCacheMaxEntries(config PermissionCacheConfig) int {
	if config.MaxEntries > 0 {
		return config.MaxEntries
	}
	if config.MaxCacheSize <= 0 {
		return 0
	}
	return config.MaxCacheSize * 1024 * 1024 / permissionSnapshotEstimateBytes
}

// DefaultPermissionCacheConfig returns default configuration
// deadcode-keep: called by core-tests test fixtures (invitations_test.go, items_test.go, iterations_test.go and others)
func DefaultPermissionCacheConfig() PermissionCacheConfig {
	return PermissionCacheConfig{
		TTL:             15 * time.Minute,
		MaxCacheSize:    123,
		WarmupOnStartup: true,
		PreWarmActive:   true,
		BatchSize:       100,
	}
}

// NewPermissionService creates a new permission service with caching
func NewPermissionService(db database.Database, config PermissionCacheConfig) (*PermissionService, error) {
	service := &PermissionService{
		cache: cacheutil.NewTyped[*models.UserPermissionCache]("permissions", cacheutil.TypedCacheOptions{
			TTL:        config.TTL,
			MaxEntries: permissionCacheMaxEntries(config),
			Shards:     64,
		}),
		db:              db,
		itemRepo:        repository.NewItemRepository(db),
		workspaceAccess: newWorkspaceAccessCache(),
		ttl:             config.TTL,
		batchSize:       config.BatchSize,
	}

	if err := service.loadAllPermissionKeys(); err != nil {
		slog.Warn("Failed to pre-load permission keys; will lazy-load on first cache build",
			slog.String("component", "permissions"),
			slog.Any("error", err))
	}

	if config.WarmupOnStartup {
		go service.WarmCache()
	}

	return service, nil
}

// HasWorkspacePermission checks if user has a specific workspace permission
// Returns true if:
// 1. User is system admin, OR
// 2. User has the specified permission on the workspace, OR
// 3. Workspace has NO permission restrictions (accessible to all logged-in users)
func (ps *PermissionService) HasWorkspacePermission(userID, workspaceID int, permission string) (bool, error) {
	startTime := time.Now()
	defer func() {
		atomic.AddInt64(&ps.permissionCheckCount, 1)
		atomic.AddInt64(&ps.permissionCheckNanos, time.Since(startTime).Nanoseconds())
	}()

	cached, err := ps.effectivePermissionSnapshot(userID)
	if err != nil {
		return false, err
	}
	return ps.workspacePermission(cached, workspaceID, permission), nil
}

// HasWorkspaceGrant reports whether the user holds the permission through an
// actual workspace grant rather than the system-admin bypass: personal
// workspace ownership, an explicit user or group role with permissions
// enabled, or the Everyone fallback. Use it where bare admin reach must not
// count as belonging to the workspace, such as assignee rosters.
func (ps *PermissionService) HasWorkspaceGrant(userID, workspaceID int, permission string) (bool, error) {
	startTime := time.Now()
	defer func() {
		atomic.AddInt64(&ps.permissionCheckCount, 1)
		atomic.AddInt64(&ps.permissionCheckNanos, time.Since(startTime).Nanoseconds())
	}()

	cached, err := ps.effectivePermissionSnapshot(userID)
	if err != nil {
		return false, err
	}
	return ps.workspaceGrant(cached, workspaceID, permission), nil
}

// workspaceGrant evaluates one permission against a snapshot's grants alone,
// resolving the shared Everyone fallback for this call.
func (ps *PermissionService) workspaceGrant(cached *models.UserPermissionCache, workspaceID int, permission string) bool {
	if cached == nil {
		return false
	}
	if !cached.UsesSharedEveryone {
		return workspaceGrantFromSnapshot(cached, workspaceID, permission)
	}
	if table := ps.resolveEveryoneTable(); table != nil && table.has(workspaceID, permission) {
		return true
	}
	return cached.WorkspacePermissions[workspaceID][permission]
}

// workspaceGrantFromSnapshot is the legacy-overlay form of workspaceGrant: the
// embedded Everyone map is the only implicit fallback.
func workspaceGrantFromSnapshot(cached *models.UserPermissionCache, workspaceID int, permission string) bool {
	if cached == nil {
		return false
	}
	return cached.WorkspaceEveryone[workspaceID][permission] || cached.WorkspacePermissions[workspaceID][permission]
}

func workspacePermissionFromSnapshot(cached *models.UserPermissionCache, workspaceID int, permission string) bool {
	if cached == nil {
		return false
	}
	if cached.IsSystemAdmin {
		return true
	}
	if everyonePerms := cached.WorkspaceEveryone[workspaceID]; everyonePerms[permission] {
		return true
	}
	return cached.WorkspacePermissions[workspaceID][permission]
}

// resolveEveryoneTable loads the shared Everyone fallback once for a batch of
// workspace checks. A nil result means the fallback is unavailable for this
// request: explicit grants are still honored and the implicit grant fails
// closed, and the next request retries.
func (ps *PermissionService) resolveEveryoneTable() *everyoneTable {
	table, err := ps.ensureEveryoneTable()
	if err != nil {
		return nil
	}
	return table
}

// everyoneTableFor resolves the shared fallback for a snapshot, or nil when the
// snapshot carries its own overlay or the table is unavailable.
func (ps *PermissionService) everyoneTableFor(cached *models.UserPermissionCache) *everyoneTable {
	if cached == nil || !cached.UsesSharedEveryone {
		return nil
	}
	return ps.resolveEveryoneTable()
}

// workspacePermissionResolved evaluates one workspace permission against an
// already-resolved Everyone fallback. A snapshot carrying the legacy
// WorkspaceEveryone overlay uses it as the authoritative fallback; otherwise
// the shared table is consulted. A nil table fails the implicit grant closed.
func workspacePermissionResolved(cached *models.UserPermissionCache, table *everyoneTable, workspaceID int, permission string) bool {
	if cached == nil {
		return false
	}
	if !cached.UsesSharedEveryone {
		return workspacePermissionFromSnapshot(cached, workspaceID, permission)
	}
	if cached.IsSystemAdmin {
		return true
	}
	if table != nil && table.has(workspaceID, permission) {
		return true
	}
	return cached.WorkspacePermissions[workspaceID][permission]
}

// workspacePermission evaluates one workspace permission against a snapshot,
// resolving the shared fallback for this call.
func (ps *PermissionService) workspacePermission(cached *models.UserPermissionCache, workspaceID int, permission string) bool {
	if cached == nil {
		return false
	}
	if !cached.UsesSharedEveryone {
		return workspacePermissionFromSnapshot(cached, workspaceID, permission)
	}
	return workspacePermissionResolved(cached, ps.resolveEveryoneTable(), workspaceID, permission)
}

func (ps *PermissionService) effectivePermissionSnapshot(userID int) (*models.UserPermissionCache, error) {
	cached, err := ps.getUserPermissionCache(userID)
	if err == nil {
		atomic.AddInt64(&ps.hits, 1)
		return cached, nil
	}

	atomic.AddInt64(&ps.misses, 1)
	cached, err = ps.buildAndStoreUserPermissionCache(userID)
	if err != nil {
		atomic.AddInt64(&ps.errors, 1)
		return nil, err
	}
	return cached, nil
}

// buildAndStoreUserPermissionCache coalesces concurrent cold builds for one
// user, then prevents a snapshot that started before an invalidation from
// being written back after the invalidation completed. Permission builds
// intentionally happen outside the commit lock so unrelated reads remain
// concurrent; the generation check makes the final write linear.
func (ps *PermissionService) buildAndStoreUserPermissionCache(userID int) (*models.UserPermissionCache, error) {
	generation := ps.cacheGeneration.Load()
	result, err, _ := ps.snapshotLoads.Do(fmt.Sprintf("%d:%d", userID, generation), func() (any, error) {
		// A caller can miss the cache, be descheduled, and reach the flight
		// after an earlier build stored the snapshot. Re-check inside the
		// flight so it shares the build instead of probing again.
		if cached, cacheErr := ps.getUserPermissionCache(userID); cacheErr == nil {
			return cached, nil
		}
		return ps.buildAndStoreUserPermissionCacheOnce(userID)
	})
	if err != nil {
		return nil, err
	}
	cached, ok := result.(*models.UserPermissionCache)
	if !ok {
		return nil, fmt.Errorf("unexpected permission snapshot type %T", result)
	}
	return cached, nil
}

func (ps *PermissionService) buildAndStoreUserPermissionCacheOnce(userID int) (*models.UserPermissionCache, error) {
	for {
		generation := ps.cacheGeneration.Load()
		cached, err := ps.buildUserPermissionCache(userID)
		if err != nil {
			return nil, err
		}
		stored, err := ps.storeUserPermissionCacheIfCurrent(userID, cached, generation)
		if err != nil {
			slog.Warn("failed to store effective permission snapshot",
				slog.String("component", "permissions"),
				slog.Int("user_id", userID),
				slog.Any("error", err))
			return cached, nil
		}
		if stored {
			return cached, nil
		}
	}
}

func (ps *PermissionService) storeUserPermissionCacheIfCurrent(
	userID int,
	cached *models.UserPermissionCache,
	generation uint64,
) (bool, error) {
	ps.cacheCommitMu.RLock()
	defer ps.cacheCommitMu.RUnlock()
	if generation != ps.cacheGeneration.Load() {
		return false, nil
	}
	return true, ps.storeUserPermissionCache(userID, cached)
}

// HasGlobalPermission checks if user has a specific global permission
func (ps *PermissionService) HasGlobalPermission(userID int, permission string) (bool, error) {
	// Cache misses build a complete snapshot so later checks stay in memory.
	cached, err := ps.getUserPermissionCache(userID)
	if err == nil {
		atomic.AddInt64(&ps.hits, 1)

		if cached.IsSystemAdmin {
			return true, nil
		}

		return cached.GlobalPermissions[permission], nil
	}

	atomic.AddInt64(&ps.misses, 1)
	return ps.loadUserPermissionAndCheckGlobal(userID, permission)
}

// HasGlobalPermissionContext is the request-aware form used by hot read paths.
// Cache hits remain allocation-free; a miss uses one cancellable SQL probe
// instead of building the full permission snapshot after the request is gone.
func (ps *PermissionService) HasGlobalPermissionContext(ctx context.Context, userID int, permission string) (bool, error) {
	if cached, err := ps.getUserPermissionCache(userID); err == nil {
		atomic.AddInt64(&ps.hits, 1)
		return cached.IsSystemAdmin || cached.GlobalPermissions[permission], nil
	}
	atomic.AddInt64(&ps.misses, 1)
	var allowed bool
	err := ps.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM user_global_permissions ugp
			JOIN permissions p ON p.id = ugp.permission_id
			WHERE ugp.user_id = ? AND p.permission_key IN (?, 'system.admin')
			UNION
			SELECT 1 FROM group_members gm
			JOIN groups g ON g.id = gm.group_id AND g.is_active = true
			JOIN group_global_permissions ggp ON ggp.group_id = gm.group_id
			JOIN permissions p ON p.id = ggp.permission_id
			WHERE gm.user_id = ? AND p.permission_key IN (?, 'system.admin')
		)
	`, userID, permission, userID, permission).Scan(&allowed)
	if err != nil {
		atomic.AddInt64(&ps.errors, 1)
		return false, fmt.Errorf("error checking global permission: %w", err)
	}
	return allowed, nil
}

// HasWorkspacePermissions checks multiple permissions in single operation
func (ps *PermissionService) HasWorkspacePermissions(userID, workspaceID int, permissions []string) (map[string]bool, error) {
	cached, err := ps.getUserPermissionCache(userID)
	if err == nil {
		atomic.AddInt64(&ps.hits, 1)
		return ps.workspacePermissionResults(cached, workspaceID, permissions), nil
	}

	atomic.AddInt64(&ps.misses, 1)
	return ps.loadUserPermissionAndCheckMultiple(userID, workspaceID, permissions)
}

// IsSystemAdmin checks if user is system administrator
func (ps *PermissionService) IsSystemAdmin(userID int) (bool, error) {
	cached, err := ps.getUserPermissionCache(userID)
	if err == nil {
		atomic.AddInt64(&ps.hits, 1)
		return cached.IsSystemAdmin, nil
	}

	// Keep this probe aligned with auth_policy.go when the snapshot is absent.
	atomic.AddInt64(&ps.misses, 1)
	var hasPermission bool
	err = ps.db.QueryRow(repository.SystemAdminGrantQuery, userID, userID).Scan(&hasPermission)
	if err != nil {
		atomic.AddInt64(&ps.errors, 1)
		return false, fmt.Errorf("error checking system admin permission: %w", err)
	}

	return hasPermission, nil
}

// IsSystemAdminContext is the request-aware form of IsSystemAdmin.
func (ps *PermissionService) IsSystemAdminContext(ctx context.Context, userID int) (bool, error) {
	if cached, err := ps.getUserPermissionCache(userID); err == nil {
		atomic.AddInt64(&ps.hits, 1)
		return cached.IsSystemAdmin, nil
	}
	atomic.AddInt64(&ps.misses, 1)
	var hasPermission bool
	err := ps.db.QueryRowContext(ctx, repository.SystemAdminGrantQuery, userID, userID).Scan(&hasPermission)
	if err != nil {
		atomic.AddInt64(&ps.errors, 1)
		return false, fmt.Errorf("error checking system admin permission: %w", err)
	}
	return hasPermission, nil
}

// GetItemWorkspaceID returns the current workspace for an item. Item location
// is intentionally not stored in permission snapshots because doing so would
// couple item moves to authorization-cache invalidation.
func (ps *PermissionService) GetItemWorkspaceID(_, itemID int) (int, error) {
	workspaceID, err := ps.itemRepo.GetWorkspaceID(itemID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return 0, fmt.Errorf("item not found: %d", itemID)
		}
		atomic.AddInt64(&ps.errors, 1)
		return 0, fmt.Errorf("error querying item workspace: %w", err)
	}

	return workspaceID, nil
}

// getUserPermissionCache retrieves cached permission data for a user. The
// returned snapshot is shared and must be treated as immutable.
func (ps *PermissionService) getUserPermissionCache(userID int) (*models.UserPermissionCache, error) {
	cached, ok := ps.cache.Get(userID)
	if !ok {
		return nil, fmt.Errorf("permission cache miss for user %d", userID)
	}
	if time.Now().After(cached.ExpiresAt) {
		ps.cache.Delete(userID)
		return nil, fmt.Errorf("cache entry expired")
	}
	return cached, nil
}

// loadUserPermissionAndCheckGlobal loads user permissions from DB and checks global permission
func (ps *PermissionService) loadUserPermissionAndCheckGlobal(userID int, permission string) (bool, error) {
	cached, err := ps.buildAndStoreUserPermissionCache(userID)
	if err != nil {
		atomic.AddInt64(&ps.errors, 1)
		return false, err
	}

	if cached.IsSystemAdmin {
		return true, nil
	}

	return cached.GlobalPermissions[permission], nil
}

// loadUserPermissionAndCheckMultiple loads user permissions and checks multiple permissions
func (ps *PermissionService) loadUserPermissionAndCheckMultiple(userID, workspaceID int, permissions []string) (map[string]bool, error) {
	cached, err := ps.buildAndStoreUserPermissionCache(userID)
	if err != nil {
		atomic.AddInt64(&ps.errors, 1)
		return make(map[string]bool), err
	}
	return ps.workspacePermissionResults(cached, workspaceID, permissions), nil
}

func workspacePermissionResults(
	cached *models.UserPermissionCache,
	workspaceID int,
	permissions []string,
) map[string]bool {
	result := make(map[string]bool)
	if cached.IsSystemAdmin {
		for _, permission := range permissions {
			result[permission] = true
		}
		return result
	}
	everyone := cached.WorkspaceEveryone[workspaceID]
	explicit := cached.WorkspacePermissions[workspaceID]
	for _, permission := range permissions {
		result[permission] = everyone[permission] || explicit[permission]
	}
	return result
}

// workspacePermissionResults is the multi-permission form of workspacePermission.
func (ps *PermissionService) workspacePermissionResults(
	cached *models.UserPermissionCache,
	workspaceID int,
	permissions []string,
) map[string]bool {
	if !cached.UsesSharedEveryone {
		return workspacePermissionResults(cached, workspaceID, permissions)
	}
	return workspacePermissionResultsResolved(cached, ps.resolveEveryoneTable(), workspaceID, permissions)
}

func workspacePermissionResultsResolved(
	cached *models.UserPermissionCache,
	table *everyoneTable,
	workspaceID int,
	permissions []string,
) map[string]bool {
	result := make(map[string]bool)
	if cached.IsSystemAdmin {
		for _, permission := range permissions {
			result[permission] = true
		}
		return result
	}
	explicit := cached.WorkspacePermissions[workspaceID]
	for _, permission := range permissions {
		result[permission] = explicit[permission] || (table != nil && table.has(workspaceID, permission))
	}
	return result
}

// GetGroupMemberships returns the group IDs for a user, leveraging the permission cache.
// Falls back to a direct DB query on cache miss.
func (ps *PermissionService) GetGroupMemberships(userID int) ([]int, error) {
	cached, err := ps.getUserPermissionCache(userID)
	if err == nil {
		atomic.AddInt64(&ps.hits, 1)
		return slices.Clone(cached.GroupMemberships), nil
	}

	atomic.AddInt64(&ps.misses, 1)
	cached, err = ps.buildAndStoreUserPermissionCache(userID)
	if err != nil {
		atomic.AddInt64(&ps.errors, 1)
		return nil, err
	}
	return slices.Clone(cached.GroupMemberships), nil
}

// HasWorkspaceRole checks whether a user has a specific role in a workspace.
func (ps *PermissionService) HasWorkspaceRole(userID, workspaceID, roleID int) (bool, error) {
	cache, err := ps.GetUserEffectivePermissions(userID)
	if err != nil {
		return false, err
	}
	for _, rid := range cache.RoleAssignments[workspaceID] {
		if rid == roleID {
			return true, nil
		}
	}
	return false, nil
}

// GetUserEffectivePermissions returns the full effective permission cache for a user,
// including explicit roles, group-based roles, and "Everyone" implicit permissions.
func (ps *PermissionService) GetUserEffectivePermissions(userID int) (*models.UserPermissionCache, error) {
	return ps.effectivePermissionSnapshot(userID)
}

// InvalidateUserCache removes a user's permission cache. If the user owns
// any agents, their caches are invalidated as well so the delegation stays
// consistent after a permission mutation on the owner.
func (ps *PermissionService) InvalidateUserCache(userID int) error {
	return ps.InvalidateMultipleUserCaches([]int{userID})
}

func (ps *PermissionService) invalidateUserCaches(userIDs []int) error {
	ps.cacheCommitMu.Lock()
	defer ps.cacheCommitMu.Unlock()
	ps.cacheGeneration.Add(1)
	ps.everyoneGeneration.Add(1)
	for _, userID := range userIDs {
		ps.cache.Delete(userID)
	}
	return nil
}

// ownedAgentIDsForOwners resolves the agents owned by many users in one query,
// grouped by owner id. Owners with no agents are absent from the map.
func (ps *PermissionService) ownedAgentIDsForOwners(ownerIDs []int) (map[int][]int, error) {
	owned := make(map[int][]int, len(ownerIDs))
	if len(ownerIDs) == 0 {
		return owned, nil
	}
	args := make([]any, 0, len(ownerIDs))
	for _, ownerID := range ownerIDs {
		args = append(args, ownerID)
	}
	rows, err := ps.db.Query(
		"SELECT id, agent_owner_user_id FROM users WHERE agent_owner_user_id IN ("+placeholders(len(ownerIDs))+")",
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("enumerate agents owned by users: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var agentID, ownerID int
		if err := rows.Scan(&agentID, &ownerID); err != nil {
			return nil, fmt.Errorf("scan agent owned by user: %w", err)
		}
		owned[ownerID] = append(owned[ownerID], agentID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agents owned by users: %w", err)
	}
	return owned, nil
}

// InvalidateMultipleUserCaches removes permission caches for multiple users
func (ps *PermissionService) InvalidateMultipleUserCaches(userIDs []int) error {
	allIDs := make(map[int]struct{}, len(userIDs))
	for _, userID := range userIDs {
		allIDs[userID] = struct{}{}
	}
	// Resolve every owner's agents in one query instead of one query per user;
	// workspace-wide invalidation can pass hundreds of users.
	agentsByOwner, err := ps.ownedAgentIDsForOwners(userIDs)
	if err != nil {
		return err
	}
	for _, agentIDs := range agentsByOwner {
		for _, agentID := range agentIDs {
			allIDs[agentID] = struct{}{}
		}
	}
	ids := make([]int, 0, len(allIDs))
	for userID := range allIDs {
		ids = append(ids, userID)
	}
	return ps.invalidateUserCaches(ids)
}

// InvalidateGroupMemberCaches invalidates caches for all members of a group
func (ps *PermissionService) InvalidateGroupMemberCaches(groupID int) error {
	// Invalidation reaches inactive groups too; reactivation must not reuse stale snapshots.
	userIDs, err := ps.getGroupMembers(groupID)
	if err != nil {
		return fmt.Errorf("error getting group members for cache invalidation: %w", err)
	}

	return ps.InvalidateMultipleUserCaches(userIDs)
}

// InvalidateWorkspaceMemberCaches invalidates caches for all members of a workspace
func (ps *PermissionService) InvalidateWorkspaceMemberCaches(workspaceID int) error {
	rows, err := ps.db.Query(`
		SELECT DISTINCT user_id FROM user_workspace_roles WHERE workspace_id = ?
		UNION
		SELECT DISTINCT gm.user_id FROM group_members gm
		JOIN group_workspace_roles gwr ON gm.group_id = gwr.group_id
		WHERE gwr.workspace_id = ?
	`, workspaceID, workspaceID)
	if err != nil {
		return fmt.Errorf("error getting workspace members for cache invalidation: %w", err)
	}
	defer rows.Close()

	userIDs, err := scanIntColumn(rows)
	if err != nil {
		return fmt.Errorf("error iterating workspace members for cache invalidation: %w", err)
	}

	return ps.InvalidateMultipleUserCaches(userIDs)
}

// getGroupMembers returns all user IDs in a group. Used by cache invalidation
// helpers when group permissions or membership change. Not filtered by
// groups.is_active: invalidation must reach members of inactive groups too,
// otherwise reactivating a group leaves stale "no perm" caches in place.
func (ps *PermissionService) getGroupMembers(groupID int) ([]int, error) {
	rows, err := ps.db.Query(`
		SELECT user_id FROM group_members WHERE group_id = ?
	`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanIntColumn(rows)
}

// OnUserPermissionChanged should be called when user permissions are modified
func (ps *PermissionService) OnUserPermissionChanged(userID int) error {
	return ps.resetAfterInvalidationError(ps.InvalidateUserCache(userID))
}

// OnGroupPermissionChanged should be called when group permissions are modified
func (ps *PermissionService) OnGroupPermissionChanged(groupID int) error {
	return ps.resetAfterInvalidationError(ps.InvalidateGroupMemberCaches(groupID))
}

// OnUserGroupMembershipChanged should be called when user is added/removed from group
func (ps *PermissionService) OnUserGroupMembershipChanged(userID, groupID int) error {
	return ps.OnUserPermissionChanged(userID)
}

// OnWorkspacePermissionChanged should be called when workspace-level permissions change
func (ps *PermissionService) OnWorkspacePermissionChanged(workspaceID int) error {
	return ps.resetAfterInvalidationError(ps.InvalidateWorkspaceMemberCaches(workspaceID))
}

// OnRoleChanged should be called when a role's permissions are modified
func (ps *PermissionService) OnRoleChanged(roleID int) error {
	var errs []error
	userIDs, err := ps.getUsersWithRole(roleID)
	if err != nil {
		errs = append(errs, fmt.Errorf("get direct users with role %d: %w", roleID, err))
	} else if err = ps.InvalidateMultipleUserCaches(userIDs); err != nil {
		errs = append(errs, fmt.Errorf("invalidate direct users with role %d: %w", roleID, err))
	}

	groupUserIDs, err := ps.getUsersInGroupsWithRole(roleID)
	if err != nil {
		errs = append(errs, fmt.Errorf("get group users with role %d: %w", roleID, err))
	} else if len(groupUserIDs) > 0 {
		if err := ps.InvalidateMultipleUserCaches(groupUserIDs); err != nil {
			errs = append(errs, fmt.Errorf("invalidate group users with role %d: %w", roleID, err))
		}
	}
	if len(errs) > 0 {
		if resetErr := ps.ResetPermissionCache(); resetErr != nil {
			return errors.Join(append(errs, fmt.Errorf("reset permission cache: %w", resetErr))...)
		}
	}
	return nil
}

// OnPermissionSetChanged should be called when a permission set's permissions are modified
func (ps *PermissionService) OnPermissionSetChanged(permissionSetID int) error {
	configSetIDs, err := ps.getConfigurationSetsUsingPermissionSet(permissionSetID)
	if err != nil {
		slog.Error("Failed to get configuration sets using permission set",
			slog.String("component", "permissions"),
			slog.Int("permission_set_id", permissionSetID),
			slog.Any("error", err))
		return ps.resetAfterInvalidationError(err)
	}

	var errs []error
	for _, configSetID := range configSetIDs {
		if err := ps.invalidateConfigurationSetWorkspaces(configSetID); err != nil {
			errs = append(errs, fmt.Errorf("invalidate configuration set %d: %w", configSetID, err))
		}
	}
	return ps.resetAfterInvalidationError(errors.Join(errs...))
}

// OnEveryoneAccessChanged resets the entire permission cache when the implicit
// "everyone" access level changes (i.e., a role's first assignment is added or
// its last assignment is removed for a workspace).
func (ps *PermissionService) OnEveryoneAccessChanged() {
	if err := ps.ResetPermissionCache(); err != nil {
		slog.Error("Failed to reset permission cache after everyone-access change",
			slog.String("component", "permissions"),
			slog.Any("error", err))
	}
}

// ResetPermissionCache invalidates every permission snapshot and prevents an
// in-flight build from committing an older generation afterward.
func (ps *PermissionService) ResetPermissionCache() error {
	if ps.cache == nil {
		return nil
	}
	ps.cacheCommitMu.Lock()
	defer ps.cacheCommitMu.Unlock()
	ps.cacheGeneration.Add(1)
	ps.everyoneGeneration.Add(1)
	ps.cache.Reset()
	return nil
}

// OnConfigurationSetChanged should be called when a configuration set is modified or reassigned
func (ps *PermissionService) OnConfigurationSetChanged(configurationSetID int) error {
	return ps.resetAfterInvalidationError(ps.invalidateConfigurationSetWorkspaces(configurationSetID))
}

func (ps *PermissionService) resetAfterInvalidationError(invalidationErr error) error {
	if invalidationErr == nil {
		return nil
	}
	if resetErr := ps.ResetPermissionCache(); resetErr != nil {
		return errors.Join(invalidationErr, fmt.Errorf("reset permission cache: %w", resetErr))
	}
	return nil
}

func (ps *PermissionService) invalidateConfigurationSetWorkspaces(configurationSetID int) error {
	workspaceIDs, err := ps.getWorkspacesUsingConfigurationSet(configurationSetID)
	if err != nil {
		return err
	}
	var errs []error
	for _, workspaceID := range workspaceIDs {
		if err := ps.InvalidateWorkspaceMemberCaches(workspaceID); err != nil {
			errs = append(errs, fmt.Errorf("invalidate workspace %d: %w", workspaceID, err))
		}
	}
	return errors.Join(errs...)
}

// Helper functions for cache invalidation

// getUsersWithRole returns all user IDs that have been assigned a specific role
func (ps *PermissionService) getUsersWithRole(roleID int) ([]int, error) {
	rows, err := ps.db.Query(`
		SELECT DISTINCT user_id
		FROM user_workspace_roles
		WHERE role_id = ?
	`, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanIntColumn(rows)
}

// getUsersInGroupsWithRole returns all user IDs in groups that have been assigned a specific role
func (ps *PermissionService) getUsersInGroupsWithRole(roleID int) ([]int, error) {
	rows, err := ps.db.Query(`
		SELECT DISTINCT gm.user_id
		FROM group_workspace_roles gwr
		JOIN group_members gm ON gwr.group_id = gm.group_id
		WHERE gwr.role_id = ?
	`, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanIntColumn(rows)
}

// getConfigurationSetsUsingPermissionSet returns all configuration set IDs using a specific permission set
func (ps *PermissionService) getConfigurationSetsUsingPermissionSet(permissionSetID int) ([]int, error) {
	rows, err := ps.db.Query(`
		SELECT id
		FROM configuration_sets
		WHERE permission_set_id = ?
	`, permissionSetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanIntColumn(rows)
}

// getWorkspacesUsingConfigurationSet returns all workspace IDs using a specific configuration set
func (ps *PermissionService) getWorkspacesUsingConfigurationSet(configSetID int) ([]int, error) {
	rows, err := ps.db.Query(`
		SELECT workspace_id
		FROM workspace_configuration_sets
		WHERE configuration_set_id = ?
	`, configSetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanIntColumn(rows)
}

// GetCacheStats returns current cache performance statistics
func (ps *PermissionService) GetCacheStats() models.CacheStats {
	hits := atomic.LoadInt64(&ps.hits)
	misses := atomic.LoadInt64(&ps.misses)
	errCount := atomic.LoadInt64(&ps.errors)
	total := hits + misses

	hitRatio := 0.0
	if total > 0 {
		hitRatio = float64(hits) / float64(total)
	}

	// Calculate the average workspace-permission check time without taking a
	// process-wide lock on the permission hot path.
	avgLoadTime := int64(0)
	checkCount := atomic.LoadInt64(&ps.permissionCheckCount)
	if checkCount > 0 {
		avgLoadTime = atomic.LoadInt64(&ps.permissionCheckNanos) / checkCount / int64(time.Millisecond)
	}

	// Get cache info - the typed cache exposes its live entry count directly.
	totalUsers := int64(0)
	if ps.cache != nil {
		totalUsers = int64(ps.cache.Len())
	}
	workspaceAccessStats := ps.GetWorkspaceAccessStats()

	return models.CacheStats{
		Hits:                       hits,
		Misses:                     misses,
		Errors:                     errCount,
		HitRatio:                   hitRatio,
		AvgLoadTime:                avgLoadTime,
		TotalUsers:                 totalUsers,
		PermissionSnapshotDecodes:  workspaceAccessStats.PermissionSnapshotDecodes,
		ActiveWorkspaceCacheHits:   workspaceAccessStats.ActiveWorkspaceCacheHits,
		ActiveWorkspaceCacheMisses: workspaceAccessStats.ActiveWorkspaceCacheMisses,
	}
}

// buildUserPermissionCache loads complete permission profile from database
func (ps *PermissionService) buildUserPermissionCache(userID int) (*models.UserPermissionCache, error) {
	inherited, ok, err := ps.inheritedAgentPermissionCache(userID)
	if err != nil || ok {
		return inherited, err
	}

	builder := newPermissionCacheBuilder(ps, userID)
	if _, err := builder.loadSystemAdmin(); err != nil {
		return nil, err
	}
	// Admins keep every grant in their snapshot, not only the ones that
	// authorize access: HasWorkspaceGrant reads them to separate "may act" from
	// "belongs to this workspace". Group memberships and role assignments also
	// keep user_in_group and user_in_role conditions resolvable for admins.
	//
	// The Everyone fallback is user-independent and is not part of this
	// snapshot. Workspace checks load it lazily and fail closed, so a global
	// permission check never depends on unrelated workspace defaults.
	if err := builder.loadGlobalPermissions(); err != nil {
		return nil, err
	}
	if err := builder.loadGroupMemberships(); err != nil {
		return nil, err
	}
	if err := builder.loadUserRoleAssignments(); err != nil {
		return nil, err
	}
	if err := builder.loadWorkspaceRolePermissions(); err != nil {
		return nil, err
	}
	if err := builder.loadGroupRolePermissions(); err != nil {
		return nil, err
	}
	if err := builder.loadPersonalWorkspacePermissions(); err != nil {
		return nil, err
	}
	return builder.cached, nil
}

// storeUserPermissionCache stores permission cache data. The snapshot pointer
// is cached as-is; callers must not mutate it afterward.
//
//nolint:unparam // the error result keeps the store contract stable for callers that propagate it.
func (ps *PermissionService) storeUserPermissionCache(userID int, cached *models.UserPermissionCache) error {
	ps.cache.Set(userID, cached)
	return nil
}

// getWorkspaceActiveMap returns a map of workspace_id -> active flag
func (ps *PermissionService) getWorkspaceActiveMap() (map[int]bool, error) {
	rows, err := ps.db.Query(`SELECT id, active FROM workspaces WHERE is_personal = false OR is_personal IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[int]bool)
	for rows.Next() {
		var id int
		var active bool
		if err := rows.Scan(&id, &active); err != nil {
			return nil, err
		}
		result[id] = active
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// getRolePermissions loads permission keys for a given workspace role id
func (ps *PermissionService) getRolePermissions(roleID int) (map[string]bool, error) {
	rows, err := ps.db.Query(`
		SELECT p.permission_key
		FROM role_permissions rp
		JOIN permissions p ON rp.permission_id = p.id
		WHERE rp.role_id = ?
	`, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	perms := make(map[string]bool)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scan permission for role %d: %w", roleID, err)
		}
		perms[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return perms, nil
}

// loadAllPermissionKeys fetches all permission keys from the database and
// stores them on the service. The permissions table is static, so this only
// needs to run once (at startup or lazily on first cache build).
func (ps *PermissionService) loadAllPermissionKeys() error {
	rows, err := ps.db.Query(`SELECT permission_key FROM permissions`)
	if err != nil {
		return err
	}
	defer rows.Close()

	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return fmt.Errorf("scan permission key: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	ps.allPermissionKeys = keys
	return nil
}

// scanIntColumn collects a complete single-int-column result set into a slice.
func scanIntColumn(rows *sql.Rows) ([]int, error) {
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

// WarmCache pre-loads permissions for recently active users
func (ps *PermissionService) WarmCache() {
	slog.Info("Starting permission cache warm-up",
		slog.String("component", "permissions"))

	// Get recently active users (last 24 hours)
	activeUsers, err := ps.getRecentlyActiveUsers(24 * time.Hour)
	if err != nil {
		slog.Error("Error getting recently active users for cache warm-up",
			slog.String("component", "permissions"),
			slog.Any("error", err))
		return
	}

	warmedCount := 0
	for _, userID := range activeUsers {
		if err := ps.preWarmUserCache(userID); err != nil {
			slog.Warn("Error warming cache for user",
				slog.String("component", "permissions"),
				slog.Int("user_id", userID),
				slog.Any("error", err))
			continue
		}
		warmedCount++

		// Add small delay to prevent overwhelming the database
		if warmedCount%ps.batchSize == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}

	slog.Info("Permission cache warm-up completed",
		slog.String("component", "permissions"),
		slog.Int("users_cached", warmedCount))
}

// preWarmUserCache loads and caches permissions for a specific user
func (ps *PermissionService) preWarmUserCache(userID int) error {
	_, err := ps.buildAndStoreUserPermissionCache(userID)
	return err
}

// getRecentlyActiveUsers returns user IDs who were active in the specified duration
func (ps *PermissionService) getRecentlyActiveUsers(duration time.Duration) ([]int, error) {
	since := time.Now().Add(-duration)

	rows, err := ps.db.Query(`
		SELECT user_id
		FROM user_sessions
		WHERE is_active = true AND expires_at > CURRENT_TIMESTAMP AND created_at > ?
		GROUP BY user_id
		ORDER BY MAX(created_at) DESC
		LIMIT ?
	`, since, ps.batchSize*2) // Limit to prevent excessive warm-up

	if err != nil {
		// If session table doesn't exist or has issues, fall back to basic user list
		rows, err = ps.db.Query(`
			SELECT id FROM users 
			WHERE is_active = true
			ORDER BY updated_at DESC
			LIMIT ?
		`, ps.batchSize)

		if err != nil {
			return nil, err
		}
	}
	defer rows.Close()

	return scanIntColumn(rows)
}

// Close stops the cache worker without closing the shared database.
// Repeated calls are safe, including when no cache was initialized.
func (ps *PermissionService) Close() error {
	ps.closeOnce.Do(func() {
		if ps.cache != nil {
			ps.closeErr = ps.cache.Close()
		}
	})
	return ps.closeErr
}
