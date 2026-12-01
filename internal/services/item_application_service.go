package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"windshift/internal/database"
	"windshift/internal/itemevents"
	"windshift/internal/logger"
	"windshift/internal/markdown"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/sla"
	"windshift/internal/validation"
)

var (
	ErrItemForbidden             = errors.New("item access forbidden")
	ErrItemWatcherForbidden      = errors.New("managing other watchers requires edit permission")
	ErrItemConflict              = errors.New("item mutation conflict")
	ErrItemTypeMigrationRequired = errors.New("item type migration requires a target status")
)

type ItemIssueSync interface {
	PushStatusToGitHub(context.Context, int, int)
}

type ItemListRequest struct {
	WorkspaceIDs       []int
	UserID             int
	WorkspaceID        int
	CollectionID       int
	QL                 string
	SubQL              string
	Filters            ItemFilters
	Pagination         PaginationParams
	SortBy             string
	SortAsc            bool
	OmitDescriptions   bool
	IncludeWatermark   bool
	IncludeHasChildren bool
	ExcludePersonal    bool
}

type ItemListResult struct {
	Items          []models.Item
	Total          int
	NextCursor     string
	Watermark      int64
	SortableFields []string
}

type ItemApplicationService struct {
	db         database.Database
	items      *repository.ItemRepository
	crud       *ItemCRUDService
	perm       *PermissionService
	create     *ItemCreationService
	update     *ItemUpdateApplicationService
	delete     *ItemDeletionApplicationService
	activity   *ActivityTracker
	approvals  *ApprovalService
	hierarchy  *HierarchyService
	resolver   *IDResolverService
	move       *ItemWorkspaceMoveService
	cache      *ItemCacheService
	conditions *ConditionService
	events     *EventCoordinator
	issueSync  ItemIssueSync
	matrix     *TransitionMatrixService
	bulk       *ItemUpdateService
	mentions   *MentionService
	comments   *CommentService
	// assetPerm gates asset titles in history; nil means asset references are
	// left unresolved rather than leaking a title the viewer cannot see.
	assetPerm AssetPermissionChecker
	// clock is the SLA evaluation clock. Reporting must share it so an
	// ongoing-breach snapshot matches the engine's "now"; nil means wall time.
	clock sla.Clock
}

func NewItemApplicationService(
	db database.Database,
	perm *PermissionService,
	create *ItemCreationService,
	update *ItemUpdateApplicationService,
	deleteService *ItemDeletionApplicationService,
) *ItemApplicationService {
	return &ItemApplicationService{
		db:        db,
		items:     repository.NewItemRepository(db),
		crud:      NewItemCRUDService(db),
		perm:      perm,
		create:    create,
		update:    update,
		delete:    deleteService,
		hierarchy: NewHierarchyService(db).WithPermissions(perm),
		resolver:  NewIDResolverService(db),
		move:      NewItemWorkspaceMoveService(db),
		matrix:    NewTransitionMatrixService(db),
		bulk:      NewItemUpdateService(db).WithPermissionService(perm),
	}
}

func (s *ItemApplicationService) WithCache(cache *ItemCacheService) *ItemApplicationService {
	s.cache = cache
	// The item read path resolves the effective project through ItemCRUDService,
	// so it needs the same cache.
	s.crud.WithCache(cache)
	return s
}

// WithClock makes SLA-derived reporting use the engine's clock.
func (s *ItemApplicationService) WithClock(clock sla.Clock) *ItemApplicationService {
	s.clock = clock
	return s
}

// now returns the SLA clock instant, falling back to wall time.
func (s *ItemApplicationService) now() time.Time {
	if s.clock != nil {
		return s.clock.Now()
	}
	return time.Now()
}

func (s *ItemApplicationService) WithWorkflow(conditions *ConditionService, events *EventCoordinator, issueSync ItemIssueSync) *ItemApplicationService {
	s.conditions = conditions
	s.events = events
	s.issueSync = issueSync
	return s
}

func (s *ItemApplicationService) WithMutationEffects(mentions *MentionService) *ItemApplicationService {
	s.mentions = mentions
	return s
}

// WithComments wires the comment service used to persist the optional comment
// collected by a transition screen.
func (s *ItemApplicationService) WithComments(comments *CommentService) *ItemApplicationService {
	s.comments = comments
	return s
}

// WithAssetPermissions lets history resolve asset references only for viewers
// who can see the asset's set.
func (s *ItemApplicationService) WithAssetPermissions(checker AssetPermissionChecker) *ItemApplicationService {
	s.assetPerm = checker
	return s
}

type ItemWatchStatus struct {
	ItemID       int  `json:"item_id"`
	Watching     bool `json:"watching"`
	WatcherCount int  `json:"watcher_count"`
}

type ItemDeleteInfo struct {
	HasChildren     bool   `json:"has_children"`
	DescendantCount int    `json:"descendant_count"`
	ParentID        *int   `json:"parent_id"`
	Title           string `json:"title"`
	ItemTypeID      *int   `json:"item_type_id"`
	WorkspaceID     int    `json:"workspace_id"`
	HierarchyLevel  *int   `json:"hierarchy_level"`
}

type ItemMutationCount struct {
	Count int `json:"count"`
}

type ItemRankInput struct {
	PreviousItemID *int
	NextItemID     *int
}

type ItemTransitionOption struct {
	ID            int    `json:"id"`
	BuiltinKey    string `json:"builtin_key"`
	Name          string `json:"name"`
	Value         string `json:"value"`
	CategoryColor string `json:"category_color,omitempty"`
	// Screen is the transition screen the client must open before calling the
	// transition endpoint, or nil when the move has no screen (WI-1835).
	Screen *ItemTransitionScreen `json:"screen,omitempty"`
}

// ItemTransitionScreen is the screen summary attached to an available
// transition so the client can decide whether to open the screen modal before
// calling the transition endpoint.
type ItemTransitionScreen struct {
	ID                 int    `json:"id"`
	Name               string `json:"name"`
	FieldCount         int    `json:"field_count"`
	RequiredFieldCount int    `json:"required_field_count"`
}

type ItemTransitionSummary struct {
	CurrentStatus        string                  `json:"current_status"`
	AvailableTransitions []ItemTransitionOption  `json:"available_transitions"`
	PendingApproval      *PendingApprovalSummary `json:"pending_approval,omitempty"`
}

type ItemTransitionResult struct {
	Item        *models.Item `json:"item"`
	OldStatusID *int         `json:"old_status_id"`
	NewStatusID *int         `json:"new_status_id"`
	NoOp        bool         `json:"no_op"`
}

type ItemTypeChangeInput struct {
	TargetItemTypeID int
	TargetStatusID   *int
}

type ItemBacklogRequest struct {
	UserID, WorkspaceID, CollectionID int
	QL, SubQL                         string
	Pagination                        PaginationParams
	OmitDescriptions                  bool
	IncludeWatermark                  bool
	ExcludePersonal                   bool
}

type ItemChangesRequest struct {
	UserID, WorkspaceID, CollectionID int
	Since                             int64
	SinceProvided                     bool
	Through                           int64
	ThroughProvided                   bool
	Limit                             int
	SubQL                             string
	ExcludePersonal                   bool
}

type ItemChangesResult struct {
	ChangedItemIDs     []int `json:"changed_item_ids"`
	RemovedItemIDs     []int `json:"removed_item_ids"`
	Watermark          int64 `json:"watermark"`
	NextCursor         int64 `json:"next_cursor"`
	HasMore            bool  `json:"has_more"`
	ResetRequired      bool  `json:"reset_required"`
	RequiresFullReload bool  `json:"requires_full_reload"`
	MembershipDirty    bool  `json:"membership_dirty"`
}

type ItemBulkResult struct {
	Atomic         bool           `json:"atomic"`
	RequestedCount int            `json:"requested_count"`
	UpdatedCount   int            `json:"updated_count"`
	UnchangedCount int            `json:"unchanged_count"`
	Items          []*models.Item `json:"items"`
}

type RoadmapHierarchyDatesResult struct {
	Items     []models.RoadmapHierarchyDate `json:"items"`
	Truncated bool                          `json:"truncated"`
}

func (s *ItemApplicationService) WithReads(activity *ActivityTracker, approvals *ApprovalService) *ItemApplicationService {
	s.activity = activity
	s.approvals = approvals
	return s
}

func (s *ItemApplicationService) List(ctx context.Context, request ItemListRequest) (ItemListResult, error) {
	workspaceIDs, err := s.perm.AccessibleWorkspaceIDs(request.UserID)
	if err != nil {
		return ItemListResult{}, err
	}
	if len(request.WorkspaceIDs) > 0 {
		workspaceIDs = slices.DeleteFunc(workspaceIDs, func(id int) bool {
			return !slices.Contains(request.WorkspaceIDs, id)
		})
	}
	if err := s.requireCollectionRead(request.UserID, request.CollectionID, workspaceIDs); err != nil {
		return ItemListResult{}, err
	}
	if request.ExcludePersonal {
		workspaceIDs, err = repository.FilterSharedWorkspaceIDs(s.db, workspaceIDs)
		if err != nil {
			return ItemListResult{}, err
		}
	}
	if len(workspaceIDs) == 0 {
		return ItemListResult{Items: []models.Item{}, SortableFields: repository.SystemSortableFieldKeys()}, nil
	}

	page, err := s.crud.ListWithQLPageContext(ctx, ListWithQLParams{
		WorkspaceID: request.WorkspaceID, CollectionID: request.CollectionID,
		QLQuery: request.QL, SubQLQuery: request.SubQL,
		WorkspaceIDs: workspaceIDs, UserID: request.UserID,
		Filters: request.Filters, Pagination: request.Pagination,
		SortBy: request.SortBy, SortAsc: request.SortAsc,
		OmitDescriptions: request.OmitDescriptions,
	})
	if err != nil {
		return ItemListResult{}, err
	}
	if err := s.enrich(ctx, request.UserID, page.Items); err != nil {
		return ItemListResult{}, err
	}
	if request.IncludeHasChildren {
		if err := s.decorateHasChildren(ctx, workspaceIDs, page.Items); err != nil {
			return ItemListResult{}, err
		}
	}

	var watermark int64
	if request.IncludeWatermark {
		watermark, err = repository.NewItemChangeRepository(s.db).CurrentWatermark(workspaceIDs, request.WorkspaceID)
		if err != nil {
			return ItemListResult{}, err
		}
	}
	return ItemListResult{
		Items: page.Items, Total: page.Total, NextCursor: page.NextCursor,
		Watermark: watermark, SortableFields: repository.SystemSortableFieldKeys(),
	}, nil
}

// decorateHasChildren sets HasChildren on the page rows from one batched,
// permission-scoped lookup so a hierarchy view can render expanders before it
// loads any subtree.
func (s *ItemApplicationService) decorateHasChildren(ctx context.Context, workspaceIDs []int, items []models.Item) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]int, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	withChildren, err := s.items.HasChildrenByItemIDContext(ctx, ids, workspaceIDs)
	if err != nil {
		return err
	}
	for i := range items {
		if _, ok := withChildren[items[i].ID]; ok {
			items[i].HasChildren = true
		}
	}
	return nil
}

// ItemHierarchyRequest describes an ancestor-scoped hierarchy read for one
// level-scoped base page. The collection/QL scope is resolved server-side, so
// the caller cannot widen it.
type ItemHierarchyRequest struct {
	UserID        int
	WorkspaceID   int
	CollectionID  int
	QL            string
	SubQL         string
	RootIDs       []int
	MaxDepth      int
	PerRootLimit  int
	PerRootOffset int
}

// Hierarchy returns the matching descendants of each requested root, grouped by
// root. Items the caller cannot view are excluded by the repository scope.
func (s *ItemApplicationService) Hierarchy(ctx context.Context, request ItemHierarchyRequest) ([]repository.HierarchyRootGroup, error) {
	workspaceIDs, err := s.perm.AccessibleWorkspaceIDs(request.UserID)
	if err != nil {
		return nil, err
	}
	if request.WorkspaceID > 0 {
		workspaceIDs = slices.DeleteFunc(workspaceIDs, func(id int) bool {
			return id != request.WorkspaceID
		})
	}
	if err := s.requireCollectionRead(request.UserID, request.CollectionID, workspaceIDs); err != nil {
		return nil, err
	}
	groups, err := s.crud.HierarchyDescendantsContext(ctx, HierarchyListParams{
		WorkspaceID:      request.WorkspaceID,
		CollectionID:     request.CollectionID,
		QLQuery:          request.QL,
		SubQLQuery:       request.SubQL,
		WorkspaceIDs:     workspaceIDs,
		UserID:           request.UserID,
		RootIDs:          request.RootIDs,
		MaxDepth:         request.MaxDepth,
		PerRootLimit:     request.PerRootLimit,
		PerRootOffset:    request.PerRootOffset,
		OmitDescriptions: true,
	})
	if err != nil {
		return nil, err
	}
	return s.decorateHierarchyGroups(ctx, request.UserID, workspaceIDs, groups)
}

// decorateHierarchyGroups enriches every returned descendant and marks
// HasChildren so deeper expanders render without another round trip.
func (s *ItemApplicationService) decorateHierarchyGroups(ctx context.Context, userID int, workspaceIDs []int, groups []repository.HierarchyRootGroup) ([]repository.HierarchyRootGroup, error) {
	flat := make([]models.Item, 0)
	for _, group := range groups {
		for _, entry := range group.Items {
			flat = append(flat, entry.Item)
		}
	}
	if len(flat) == 0 {
		return groups, nil
	}
	if err := s.enrich(ctx, userID, flat); err != nil {
		return nil, err
	}
	if err := s.decorateHasChildren(ctx, workspaceIDs, flat); err != nil {
		return nil, err
	}
	enriched := make(map[int]models.Item, len(flat))
	for _, item := range flat {
		enriched[item.ID] = item
	}
	for gi := range groups {
		for ii := range groups[gi].Items {
			if item, ok := enriched[groups[gi].Items[ii].ID]; ok {
				groups[gi].Items[ii].Item = item
			}
		}
	}
	return groups, nil
}

// LevelCounts returns the filtered item count per item-type hierarchy level,
// backing the level picker's counts and default selection.
func (s *ItemApplicationService) LevelCounts(ctx context.Context, request ItemListRequest) ([]repository.HierarchyLevelCount, error) {
	workspaceIDs, err := s.perm.AccessibleWorkspaceIDs(request.UserID)
	if err != nil {
		return nil, err
	}
	if request.WorkspaceID > 0 {
		workspaceIDs = slices.DeleteFunc(workspaceIDs, func(id int) bool {
			return id != request.WorkspaceID
		})
	}
	if err := s.requireCollectionRead(request.UserID, request.CollectionID, workspaceIDs); err != nil {
		return nil, err
	}
	if len(workspaceIDs) == 0 {
		return []repository.HierarchyLevelCount{}, nil
	}
	return s.crud.LevelCountsContext(ctx, ListWithQLParams{
		WorkspaceID:  request.WorkspaceID,
		CollectionID: request.CollectionID,
		QLQuery:      request.QL,
		SubQLQuery:   request.SubQL,
		WorkspaceIDs: workspaceIDs,
		UserID:       request.UserID,
		Filters:      request.Filters,
	})
}

func (s *ItemApplicationService) requireCollectionRead(userID, collectionID int, workspaceIDs []int) error {
	if collectionID <= 0 {
		return nil
	}
	collection, err := repository.NewCollectionRepository(s.db).GetByID(collectionID)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrCollectionNotFound
	}
	if err != nil {
		return err
	}
	if collection.IsPrivate && (collection.CreatedBy == nil || *collection.CreatedBy != userID) {
		return ErrCollectionNotFound
	}
	if collection.WorkspaceID != nil && !slices.Contains(workspaceIDs, *collection.WorkspaceID) {
		return ErrCollectionNotFound
	}
	return nil
}

func (s *ItemApplicationService) Backlog(ctx context.Context, request ItemBacklogRequest) (ItemListResult, error) {
	workspaceIDs, err := s.perm.AccessibleWorkspaceIDs(request.UserID)
	if err != nil {
		return ItemListResult{}, err
	}
	if request.ExcludePersonal {
		workspaceIDs, err = repository.FilterSharedWorkspaceIDs(s.db, workspaceIDs)
		if err != nil {
			return ItemListResult{}, err
		}
		if request.WorkspaceID > 0 && !slices.Contains(workspaceIDs, request.WorkspaceID) {
			// An explicitly targeted personal workspace yields no backlog.
			return ItemListResult{Items: []models.Item{}, SortableFields: repository.SystemSortableFieldKeys()}, nil
		}
	}
	if err := s.requireCollectionRead(request.UserID, request.CollectionID, workspaceIDs); err != nil {
		return ItemListResult{}, err
	}
	if len(workspaceIDs) == 0 {
		return ItemListResult{Items: []models.Item{}, SortableFields: repository.SystemSortableFieldKeys()}, nil
	}
	items, total, err := s.crud.GetBacklogItemsContext(ctx, BacklogParams{
		WorkspaceID: request.WorkspaceID, CollectionID: request.CollectionID,
		QLQuery: request.QL, SubQLQuery: request.SubQL, WorkspaceIDs: workspaceIDs,
		UserID: request.UserID, Pagination: request.Pagination, OmitDescriptions: request.OmitDescriptions,
	})
	if err != nil {
		return ItemListResult{}, err
	}
	if err := s.enrich(ctx, request.UserID, items); err != nil {
		return ItemListResult{}, err
	}
	var watermark int64
	if request.IncludeWatermark {
		watermark, err = repository.NewItemChangeRepository(s.db).CurrentWatermark(workspaceIDs, request.WorkspaceID)
		if err != nil {
			return ItemListResult{}, err
		}
	}
	return ItemListResult{Items: items, Total: total, Watermark: watermark, SortableFields: repository.SystemSortableFieldKeys()}, nil
}

func (s *ItemApplicationService) Changes(ctx context.Context, request ItemChangesRequest) (ItemChangesResult, error) {
	workspaceIDs, err := s.perm.AccessibleWorkspaceIDs(request.UserID)
	if err != nil {
		return ItemChangesResult{}, err
	}
	if request.ExcludePersonal {
		workspaceIDs, err = repository.FilterSharedWorkspaceIDs(s.db, workspaceIDs)
		if err != nil {
			return ItemChangesResult{}, err
		}
		if request.WorkspaceID > 0 && !slices.Contains(workspaceIDs, request.WorkspaceID) {
			// An explicitly targeted personal workspace yields no window.
			return ItemChangesResult{ChangedItemIDs: []int{}, RemovedItemIDs: []int{}}, nil
		}
	}
	if err := s.requireCollectionRead(request.UserID, request.CollectionID, workspaceIDs); err != nil {
		return ItemChangesResult{}, err
	}
	result := ItemChangesResult{ChangedItemIDs: []int{}, RemovedItemIDs: []int{}}
	if len(workspaceIDs) == 0 {
		return result, nil
	}
	if request.WorkspaceID > 0 {
		if err := s.require(request.UserID, request.WorkspaceID, models.PermissionItemView); err != nil {
			return ItemChangesResult{}, err
		}
	}
	changes := repository.NewItemChangeRepository(s.db)
	if request.CollectionID > 0 {
		exists, err := changes.CollectionExistsInWorkspace(request.CollectionID, request.WorkspaceID)
		if err != nil {
			return ItemChangesResult{}, err
		}
		if !exists {
			return ItemChangesResult{}, repository.ErrNotFound
		}
	}
	if request.Since < 0 || request.Through < 0 || (request.ThroughProvided && request.Through < request.Since) || request.Limit < 0 || request.Limit > 500 {
		return ItemChangesResult{}, &validation.ValidationError{Field: "since", Message: "invalid item change window"}
	}
	result.Watermark, err = changes.StableCurrentWatermark(workspaceIDs, request.WorkspaceID)
	if err != nil {
		return ItemChangesResult{}, err
	}
	result.NextCursor = result.Watermark
	if request.Since > result.Watermark || (request.ThroughProvided && request.Through > result.Watermark) {
		result.ResetRequired, result.RequiresFullReload, result.MembershipDirty = true, true, true
		return result, nil
	}
	if request.ThroughProvided {
		result.Watermark = request.Through
		result.NextCursor = request.Through
	}
	if !request.SinceProvided {
		return result, nil
	}
	limit := request.Limit
	if limit == 0 {
		limit = 500
	}
	entries, err := changes.QueryPage(workspaceIDs, request.WorkspaceID, request.Since, result.Watermark, limit+1)
	if err != nil {
		return ItemChangesResult{}, err
	}
	if len(entries) > limit {
		result.HasMore = true
		entries = entries[:limit]
		result.NextCursor = entries[len(entries)-1].Cursor
		// Existing clients omit limit and advance directly to watermark.
		if request.Limit == 0 {
			result.RequiresFullReload, result.MembershipDirty = true, true
			return result, nil
		}
	}
	removed := make(map[int]bool)
	changed := make(map[int]bool)
	candidates := make([]int, 0, len(entries))
	seenCandidate := make(map[int]bool, len(entries))
	for _, entry := range entries {
		if entry.ItemID == 0 {
			result.RequiresFullReload, result.MembershipDirty = true, true
			return result, nil
		}
		if entry.ChangeType == "delete" {
			removed[entry.ItemID] = true
			continue
		}
		if changed[entry.ItemID] || removed[entry.ItemID] || seenCandidate[entry.ItemID] {
			continue
		}
		seenCandidate[entry.ItemID] = true
		candidates = append(candidates, entry.ItemID)
	}
	// Resolve visibility for every changed item in one query. Sustained
	// activity can carry hundreds of entries, and a per-item list pipeline here
	// costs a count plus a hydrated-detail query per entry.
	visible, err := s.itemsVisibleInDelta(ctx, request, workspaceIDs, candidates)
	if err != nil {
		return ItemChangesResult{}, err
	}
	for _, id := range candidates {
		if visible[id] {
			changed[id] = true
		} else {
			removed[id] = true
		}
	}
	for id := range removed {
		result.RemovedItemIDs = append(result.RemovedItemIDs, id)
	}
	for id := range changed {
		if !removed[id] {
			result.ChangedItemIDs = append(result.ChangedItemIDs, id)
		}
	}
	slices.Sort(result.ChangedItemIDs)
	slices.Sort(result.RemovedItemIDs)
	result.MembershipDirty = len(result.RemovedItemIDs) > 0
	return result, nil
}

func (s *ItemApplicationService) BulkUpdate(ctx context.Context, actor AuditActor, itemIDs []int, fields map[string]any) (ItemBulkResult, error) {
	result, err := s.bulk.BulkUpdateItems(ctx, BulkUpdateItemsRequest{
		ItemIDs: itemIDs, Fields: fields, UserID: actor.UserID,
		AuthorizeWorkspace: func(workspaceID int) (bool, error) {
			err := s.require(actor.UserID, workspaceID, models.PermissionItemEdit)
			return err == nil, unwrapItemPermission(err)
		},
	})
	if err != nil {
		return ItemBulkResult{}, err
	}
	items := s.applyBulkEffects(actor, result.Results)
	fieldNames := make([]string, 0, len(fields))
	for name := range fields {
		fieldNames = append(fieldNames, name)
	}
	slices.Sort(fieldNames)
	emitServiceAudit(s.db, actor, logger.ActionItemBulkUpdate, logger.ResourceItem, nil, "", map[string]any{
		"requested": result.RequestedCount,
		"updated":   result.UpdatedCount,
		"fields":    fieldNames,
	})
	return ItemBulkResult{Atomic: true, RequestedCount: result.RequestedCount, UpdatedCount: result.UpdatedCount, UnchangedCount: result.UnchangedCount, Items: items}, nil
}

func (s *ItemApplicationService) BulkPatch(ctx context.Context, actor AuditActor, patches []BulkItemPatch) (ItemBulkResult, error) {
	result, err := s.bulk.BulkPatchItems(ctx, BulkPatchItemsRequest{
		Patches: patches, UserID: actor.UserID,
		AuthorizeWorkspace: func(workspaceID int) (bool, error) {
			err := s.require(actor.UserID, workspaceID, models.PermissionItemEdit)
			return err == nil, unwrapItemPermission(err)
		},
	})
	if err != nil {
		return ItemBulkResult{}, err
	}
	items := s.applyBulkEffects(actor, result.Results)
	return ItemBulkResult{Atomic: true, RequestedCount: result.RequestedCount, UpdatedCount: result.UpdatedCount, UnchangedCount: result.UnchangedCount, Items: items}, nil
}

func (s *ItemApplicationService) RoadmapHierarchyDates(ctx context.Context, userID int, rootIDs []int) (RoadmapHierarchyDatesResult, error) {
	rootWorkspaces, err := s.items.GetRoadmapHierarchyRootWorkspaceIDs(ctx, rootIDs)
	if err != nil {
		return RoadmapHierarchyDatesResult{}, err
	}
	seen := make(map[int]bool)
	permissions := make(map[int]bool)
	authorized := make([]int, 0, len(rootIDs))
	for _, id := range rootIDs {
		workspaceID, exists := rootWorkspaces[id]
		if id < 1 || seen[id] || !exists {
			continue
		}
		seen[id] = true
		allowed, known := permissions[workspaceID]
		if !known {
			allowed, err = s.perm.HasWorkspacePermission(userID, workspaceID, models.PermissionItemView)
			if err != nil {
				return RoadmapHierarchyDatesResult{}, err
			}
			permissions[workspaceID] = allowed
		}
		if allowed {
			authorized = append(authorized, id)
		}
	}
	items, truncated, err := s.items.GetRoadmapHierarchyDates(ctx, authorized)
	if err != nil {
		return RoadmapHierarchyDatesResult{}, err
	}
	filtered := items[:0]
	for _, item := range items {
		if permissions[item.WorkspaceID] {
			filtered = append(filtered, item)
		}
	}
	return RoadmapHierarchyDatesResult{Items: filtered, Truncated: truncated}, nil
}

type ItemReadOptions struct {
	TrackView       bool
	ExcludePersonal bool
}

func (s *ItemApplicationService) Get(ctx context.Context, userID, itemID int, trackView bool) (*models.Item, error) {
	return s.GetWithOptions(ctx, userID, itemID, ItemReadOptions{TrackView: trackView})
}

// ItemReference selects an item by numeric id or by workspace key plus item
// number. Exactly one form is set.
type ItemReference struct {
	ID           int
	WorkspaceKey string
	ItemNumber   int
}

// VisibleItem resolves an item reference and returns the item id and owning
// workspace id after applying the canonical item-read contract: view
// permission or active approver membership, plus workspace-admin authority
// when the workspace is inactive. Missing and hidden items both return
// repository.ErrNotFound so callers do not leak existence.
func (s *ItemApplicationService) VisibleItem(ctx context.Context, userID int, reference ItemReference) (itemID, workspaceID int, err error) {
	itemID = reference.ID
	if itemID == 0 {
		itemID, err = s.items.FindIDByKeyAndNumber(reference.WorkspaceKey, reference.ItemNumber)
		if err != nil {
			return 0, 0, err
		}
	}
	var workspaceActive bool
	workspaceID, workspaceActive, err = s.items.GetWorkspaceIDAndActive(itemID)
	if err != nil {
		return 0, 0, err
	}
	if err := s.requireItemVisible(ctx, userID, itemID, workspaceID, workspaceActive); err != nil {
		return 0, 0, err
	}
	return itemID, workspaceID, nil
}

// requireItemVisible applies the item-read visibility contract to an item
// whose workspace state is already loaded.
func (s *ItemApplicationService) requireItemVisible(ctx context.Context, userID, itemID, workspaceID int, workspaceActive bool) error {
	allowed, err := s.canView(ctx, userID, itemID, workspaceID)
	if err != nil {
		return err
	}
	if !allowed {
		return repository.ErrNotFound
	}
	if !workspaceActive {
		allowed, err = s.perm.HasWorkspacePermission(userID, workspaceID, models.PermissionWorkspaceAdmin)
		if err != nil {
			return err
		}
		if !allowed {
			return repository.ErrNotFound
		}
	}
	return nil
}

func (s *ItemApplicationService) GetWithOptions(ctx context.Context, userID, itemID int, options ItemReadOptions) (*models.Item, error) {
	result, err := s.crud.GetByIDWithWorkspaceStatus(ctx, itemID)
	if err != nil {
		return nil, err
	}
	if err := s.requireItemVisible(ctx, userID, result.ID, result.WorkspaceID, result.WorkspaceActive); err != nil {
		return nil, err
	}

	if options.ExcludePersonal {
		personal, err := repository.IsPersonalWorkspace(s.db, result.WorkspaceID)
		if err != nil {
			return nil, err
		}
		if personal {
			return nil, repository.ErrNotFound
		}
	}

	item := result.Item
	if err := s.crud.ApplyEffectiveProject(item); err != nil {
		return nil, err
	}
	items := []models.Item{*item}
	// FindByIDWithWorkspaceStatus already attached milestones to the authorized
	// item, so enrich must not repeat that lookup.
	if err := s.enrichWithMilestones(ctx, userID, items, false); err != nil {
		return nil, err
	}
	item = &items[0]
	item.DescriptionHTML, err = markdown.Render(item.Description)
	if err != nil {
		return nil, fmt.Errorf("render item description: %w", err)
	}
	if options.TrackView && s.activity != nil {
		_ = s.activity.TrackItemActivity(userID, itemID, ActivityView)
	}
	return item, nil
}

func (s *ItemApplicationService) GetByKey(ctx context.Context, userID int, workspaceKey string, itemNumber int) (*models.Item, error) {
	return s.GetByKeyWithOptions(ctx, userID, workspaceKey, itemNumber, ItemReadOptions{TrackView: true})
}

func (s *ItemApplicationService) GetByKeyWithOptions(ctx context.Context, userID int, workspaceKey string, itemNumber int, options ItemReadOptions) (*models.Item, error) {
	id, err := s.items.FindIDByKeyAndNumber(workspaceKey, itemNumber)
	if err != nil {
		return nil, err
	}
	return s.GetWithOptions(ctx, userID, id, options)
}

func (s *ItemApplicationService) Batch(ctx context.Context, userID int, ids []int, excludePersonal bool) ([]models.Item, error) {
	loaded, err := s.items.FindByIDsWithDetails(ids)
	if err != nil {
		return nil, err
	}
	loadedByID := make(map[int]*models.Item, len(loaded))
	for _, item := range loaded {
		loadedByID[item.ID] = item
	}
	// One batched personal-workspace lookup instead of a per-item query.
	shared := make(map[int]bool)
	if excludePersonal {
		workspaceIDs := make([]int, 0, len(loadedByID))
		for _, item := range loadedByID {
			workspaceIDs = append(workspaceIDs, item.WorkspaceID)
		}
		sharedIDs, err := repository.FilterSharedWorkspaceIDs(s.db, workspaceIDs)
		if err != nil {
			return nil, err
		}
		shared = make(map[int]bool, len(sharedIDs))
		for _, id := range sharedIDs {
			shared[id] = true
		}
	}
	items := make([]models.Item, 0, len(loaded))
	permissions := make(map[int]bool)
	for _, id := range ids {
		item, exists := loadedByID[id]
		if !exists {
			continue
		}
		if excludePersonal && !shared[item.WorkspaceID] {
			continue
		}
		allowed, ok := permissions[item.WorkspaceID]
		if !ok {
			allowed, err = s.perm.HasWorkspacePermission(userID, item.WorkspaceID, models.PermissionItemView)
			if err != nil {
				return nil, err
			}
			permissions[item.WorkspaceID] = allowed
		}
		if !allowed {
			// The single-item read also grants view to an approver with an active
			// pool membership on the item. Apply the same fallback here so batch
			// hydration does not drop rows the single read returns.
			allowed, err = s.canViewViaApproval(ctx, userID, item.ID)
			if err != nil {
				return nil, err
			}
		}
		if allowed {
			items = append(items, *item)
		}
	}
	if err := s.enrich(ctx, userID, items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *ItemApplicationService) Create(ctx context.Context, actor AuditActor, input ItemCreateInput) (*models.Item, error) {
	// Creation is gated by item.create (held by Editor, Administrator, and
	// Tester) — not item.edit, so Testers can file defects without broad
	// editing rights.
	if err := s.require(actor.UserID, input.WorkspaceID, models.PermissionItemCreate); err != nil {
		return nil, err
	}
	result, err := s.createItem(ctx, actor, input)
	if err != nil {
		return nil, err
	}
	items := []models.Item{*result.Item}
	// The post-commit joined read attached milestones. Only the snapshot
	// fallback (detail read failed) still needs the milestone lookup.
	if err := s.enrichWithMilestones(ctx, actor.UserID, items, !result.MilestonesLoaded); err != nil {
		// Enrichment masks project names and related-item metadata before the
		// label and milestone reads. Return the caller-facing copy either way so
		// a later read failure cannot discard those redactions.
		slog.Warn("enrich created item", slog.Int64("item_id", result.ID), slog.Any("error", err))
	}
	if rendered, err := markdown.Render(items[0].Description); err != nil {
		slog.Warn("render created item description", slog.Int64("item_id", result.ID), slog.Any("error", err))
	} else {
		items[0].DescriptionHTML = rendered
	}
	return &items[0], nil
}

func (s *ItemApplicationService) Patch(ctx context.Context, actor AuditActor, itemID int, fields map[string]json.RawMessage) (*models.Item, error) {
	allowed, err := s.update.CanUserEditItem(actor.UserID, itemID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrItemForbidden
	}
	result, err := s.patchItem(ctx, actor, itemID, fields)
	if err != nil {
		return nil, err
	}
	items := []models.Item{*result.Item}
	// The update pipeline returns the joined projection with milestones.
	if err := s.enrichWithMilestones(ctx, actor.UserID, items, false); err != nil {
		return nil, err
	}
	items[0].DescriptionHTML, err = markdown.Render(items[0].Description)
	if err != nil {
		return nil, fmt.Errorf("render item description: %w", err)
	}
	return &items[0], nil
}

// UpdateFieldsWithMetadata runs the shared update pipeline on an already-decoded
// field map while preserving explicit event provenance (agent actor/source/run).
// Agent adapters use it instead of the low-level update service so description
// mentions and hierarchy cache invalidation stay on the one path.
func (s *ItemApplicationService) UpdateFieldsWithMetadata(
	ctx context.Context,
	actor AuditActor,
	itemID int,
	fields map[string]any,
	metadata itemevents.Metadata,
) (*models.Item, error) {
	allowed, err := s.update.CanUserEditItem(actor.UserID, itemID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrItemForbidden
	}
	result, err := s.update.UpdateWithMetadata(actor.UserID, actor.Username, itemID, fields, metadata)
	if err != nil {
		return nil, err
	}
	items := []models.Item{*result.Item}
	// The update pipeline returns the joined projection with milestones.
	if err := s.enrichWithMilestones(ctx, actor.UserID, items, false); err != nil {
		return nil, err
	}
	items[0].DescriptionHTML, err = markdown.Render(items[0].Description)
	if err != nil {
		return nil, fmt.Errorf("render item description: %w", err)
	}
	return &items[0], nil
}

// createItem preserves execute_script cascade provenance when the call arrived
// through the script REST bridge, so a script-created item stays inside the
// action cascade budget instead of looking like a fresh user action.
func (s *ItemApplicationService) createItem(ctx context.Context, actor AuditActor, input ItemCreateInput) (*ItemCreateResult, error) {
	if prov, ok := ActionScriptProvenanceFrom(ctx); ok {
		return s.create.CreateWithContext(actor.UserID, actor.Username, input, prov.ActionContext())
	}
	return s.create.Create(actor.UserID, actor.Username, input)
}

func (s *ItemApplicationService) patchItem(ctx context.Context, actor AuditActor, itemID int, fields map[string]json.RawMessage) (*UpdateItemResult, error) {
	if prov, ok := ActionScriptProvenanceFrom(ctx); ok {
		return s.update.UpdateJSONFieldsWithContext(actor.UserID, actor.Username, itemID, fields, prov.ActionContext())
	}
	return s.update.UpdateJSONFields(actor.UserID, actor.Username, itemID, fields)
}

func (s *ItemApplicationService) Delete(actor AuditActor, itemID int) error {
	result, err := s.delete.Delete(ItemDeletionRequest{
		ItemID: itemID, ActorUserID: actor.UserID, ActorUsername: actor.Username, Mode: ItemDeletionSingle,
	})
	if err != nil {
		return err
	}
	emitServiceAudit(s.db, actor, logger.ActionItemDelete, logger.ResourceItem, &itemID, result.Item.Title, map[string]any{
		"workspace_id": result.Item.WorkspaceID, "item_type_id": result.Item.ItemTypeID,
		"parent_id": result.Item.ParentID, "status_id": result.Item.StatusID,
	})
	return nil
}

func (s *ItemApplicationService) DeleteInfo(userID, itemID int) (ItemDeleteInfo, error) {
	item, err := s.items.FindByID(itemID)
	if err != nil {
		return ItemDeleteInfo{}, err
	}
	if err := s.require(userID, item.WorkspaceID, models.PermissionItemEdit); err != nil {
		return ItemDeleteInfo{}, err
	}
	// Cross-workspace children exist by design, so the descendant count must be
	// scoped to workspaces the caller can view. The item's own workspace is
	// always allowed: the caller was just authorized on the item there.
	allowedWorkspaceIDs, err := s.allowedWorkspaceIDs(userID, item.WorkspaceID)
	if err != nil {
		return ItemDeleteInfo{}, err
	}
	descendants, err := s.items.GetDescendantIDsInWorkspaces(itemID, allowedWorkspaceIDs)
	if err != nil {
		return ItemDeleteInfo{}, err
	}
	var level sql.NullInt64
	if item.ItemTypeID != nil {
		if err := s.db.QueryRow("SELECT hierarchy_level FROM item_types WHERE id = ?", *item.ItemTypeID).Scan(&level); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ItemDeleteInfo{}, err
		}
	}
	var hierarchyLevel *int
	if level.Valid {
		value := int(level.Int64)
		hierarchyLevel = &value
	}
	return ItemDeleteInfo{
		HasChildren: len(descendants) > 0, DescendantCount: len(descendants), ParentID: item.ParentID,
		Title: item.Title, ItemTypeID: item.ItemTypeID, WorkspaceID: item.WorkspaceID, HierarchyLevel: hierarchyLevel,
	}, nil
}

func (s *ItemApplicationService) DeleteCascade(actor AuditActor, itemID int) (ItemMutationCount, error) {
	result, err := s.delete.Delete(ItemDeletionRequest{
		ItemID: itemID, ActorUserID: actor.UserID, ActorUsername: actor.Username, Mode: ItemDeletionCascade,
	})
	if err != nil {
		return ItemMutationCount{}, err
	}
	emitServiceAudit(s.db, actor, logger.ActionItemDeleteCascade, logger.ResourceItem, &itemID, result.Item.Title, map[string]any{
		"workspace_id": result.Item.WorkspaceID, "deleted_count": result.DeletedCount, "descendant_count": result.DescendantCount,
	})
	return ItemMutationCount{Count: result.DeletedCount}, nil
}

func (s *ItemApplicationService) ReparentChildren(ctx context.Context, actor AuditActor, itemID int, parentID *int) (ItemMutationCount, error) {
	item, err := s.items.FindByID(itemID)
	if err != nil {
		return ItemMutationCount{}, err
	}
	if err := s.require(actor.UserID, item.WorkspaceID, models.PermissionItemEdit); err != nil {
		return ItemMutationCount{}, err
	}
	if parentID != nil {
		parent, err := s.items.FindByID(*parentID)
		if err != nil {
			return ItemMutationCount{}, err
		}
		if parent.WorkspaceID != item.WorkspaceID {
			return ItemMutationCount{}, &validation.ValidationError{Field: "parent_id", Message: "parent must be in the same workspace"}
		}
	}
	children, err := s.items.GetChildren(itemID)
	if err != nil || len(children) == 0 {
		return ItemMutationCount{Count: len(children)}, err
	}
	// Cross-workspace children exist by design. Reparenting a child changes its
	// hierarchy, so require item.edit in every child's workspace and refuse the
	// whole operation otherwise, mirroring cascade deletion.
	for _, child := range children {
		if child.WorkspaceID == item.WorkspaceID {
			continue
		}
		if err := s.require(actor.UserID, child.WorkspaceID, models.PermissionItemEdit); err != nil {
			return ItemMutationCount{}, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ItemMutationCount{}, err
	}
	defer tx.Rollback()
	if parentID != nil {
		cycle, err := s.hierarchy.WouldCreateCycleTx(tx, itemID, *parentID)
		if err != nil {
			return ItemMutationCount{}, err
		}
		if cycle {
			return ItemMutationCount{}, &validation.ValidationError{Field: "parent_id", Message: "reparenting would create a hierarchy cycle"}
		}
	}
	records := make([]itemevents.UpdateRecord, 0, len(children))
	metadata := itemevents.User(actor.UserID, "application")
	metadata.OccurredAt = time.Now()
	for _, child := range children {
		if child.ItemTypeID != nil {
			if err := validation.ValidateParentForItemType(tx, *child.ItemTypeID, parentID); err != nil {
				return ItemMutationCount{}, err
			}
		}
		if err := s.items.UpdateParent(tx, child.ID, parentID); err != nil {
			return ItemMutationCount{}, err
		}
		updated := *child
		updated.ParentID = parentID
		// The parent change must be visible in item history, not only in the
		// domain event log.
		if err := s.items.RecordHistory(tx, historyEntryForChange(
			child.ID, "parent_id", intPtrToString(child.ParentID), intPtrToString(parentID),
			metadata.OccurredAt, metadata,
		)); err != nil {
			return ItemMutationCount{}, err
		}
		records = append(records, itemevents.UpdateRecord{Item: &updated, Changes: itemevents.Changes(child, &updated), Metadata: metadata})
	}
	if _, err := itemevents.NewRecorder(s.db).UpdatedBatch(ctx, tx, records); err != nil {
		return ItemMutationCount{}, err
	}
	if err := tx.Commit(); err != nil {
		return ItemMutationCount{}, err
	}
	if s.cache != nil {
		for _, child := range children {
			_ = s.cache.InvalidateItemHierarchy(child.ID, nil)
		}
	}
	return ItemMutationCount{Count: len(children)}, nil
}

func (s *ItemApplicationService) Copy(ctx context.Context, actor AuditActor, itemID int) (*models.Item, error) {
	item, err := s.items.FindByID(itemID)
	if err != nil {
		return nil, err
	}
	if err := s.require(actor.UserID, item.WorkspaceID, models.PermissionItemEdit); err != nil {
		return nil, err
	}
	titleRunes := []rune(fmt.Sprintf("COPY - %s", item.Title))
	if len(titleRunes) > validation.TitleMaxRunes {
		titleRunes = titleRunes[:validation.TitleMaxRunes]
	}
	title, err := validation.NormalizeTitle(string(titleRunes))
	if err != nil {
		return nil, err
	}
	result, err := s.crud.Copy(itemID, CopyOptions{NewTitle: title, CreatorID: actor.UserID})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, actor.UserID, result.NewItemID, false)
}

func (s *ItemApplicationService) MovePreview(userID, itemID int, input ItemWorkspaceMoveInput) (*ItemWorkspaceMovePreview, error) {
	if err := s.requireWorkspaceMove(userID, itemID, input.DestinationWorkspaceID); err != nil {
		return nil, err
	}
	return s.move.Preview(itemID, userID, input)
}

func (s *ItemApplicationService) MoveWorkspace(ctx context.Context, actor AuditActor, itemID int, input ItemWorkspaceMoveInput) (*ItemWorkspaceMoveResult, error) {
	if err := s.requireWorkspaceMove(actor.UserID, itemID, input.DestinationWorkspaceID); err != nil {
		return nil, err
	}
	result, err := s.move.MoveContext(ctx, itemID, actor.UserID, input)
	if err != nil {
		return nil, err
	}
	s.invalidateHierarchy(itemID)
	for _, childID := range result.DetachedChildIDs {
		s.invalidateHierarchy(childID)
	}
	emitServiceAudit(s.db, actor, logger.ActionItemMoveWorkspace, logger.ResourceItem, &itemID, result.Item.Title, map[string]any{
		"old_key": result.OldKey, "new_key": result.NewKey, "fields": result.Preview.Fields,
		"labels_kept": result.Preview.LabelsKept, "labels_dropped": result.Preview.LabelsDropped,
	})
	return result, nil
}

func (s *ItemApplicationService) UpdateRank(ctx context.Context, actor AuditActor, itemID int, input ItemRankInput) (*models.Item, error) {
	workspaceID, err := s.items.GetWorkspaceID(itemID)
	if err != nil {
		return nil, err
	}
	if err := s.require(actor.UserID, workspaceID, models.PermissionItemEdit); err != nil {
		return nil, err
	}
	var previous, next string
	for _, neighbor := range []struct {
		id    *int
		value *string
	}{{input.PreviousItemID, &previous}, {input.NextItemID, &next}} {
		if neighbor.id == nil {
			continue
		}
		value, err := s.items.GetFracIndex(*neighbor.id)
		if err != nil || value == nil {
			return nil, ErrItemConflict
		}
		*neighbor.value = *value
	}
	current, err := s.items.GetFracIndex(itemID)
	if err != nil {
		return nil, err
	}
	if previous != "" && next != "" && previous == next || current != nil && (previous == "" || *current > previous) && (next == "" || *current < next) {
		return s.Get(ctx, actor.UserID, itemID, false)
	}
	if _, err := repository.MoveItemBetween(s.db, itemID, input.PreviousItemID, input.NextItemID); err != nil {
		if repository.IsFracIndexUniqueViolation(err) {
			return nil, ErrItemConflict
		}
		return nil, err
	}
	return s.Get(ctx, actor.UserID, itemID, false)
}

func (s *ItemApplicationService) Transition(ctx context.Context, actor AuditActor, itemID, statusID int, fields map[string]any) (*ItemTransitionResult, error) {
	result, err := s.transitionItem(ctx, actor, itemID, statusID, fields)
	if err != nil {
		return nil, err
	}
	items := []models.Item{*result.Item}
	// A real transition returns the joined projection with milestones; the
	// no-op and loop paths return the base row and still need the lookup.
	if err := s.enrichWithMilestones(ctx, actor.UserID, items, result.NoOp); err != nil {
		return nil, err
	}
	result.Item = &items[0]
	return result, nil
}

// transitionItem runs one workflow transition without enriching the returned
// item, so bulk callers can reuse it without paying for N detail loads. The
// governing transition's screen is always enforced; callers that cannot
// collect field values (bulk) pass nil fields and receive a screen_required
// rejection per item.
func (s *ItemApplicationService) transitionItem(ctx context.Context, actor AuditActor, itemID, statusID int, fields map[string]any) (*ItemTransitionResult, error) {
	item, err := s.items.FindByID(itemID)
	if err != nil {
		return nil, err
	}
	if err := s.require(actor.UserID, item.WorkspaceID, models.PermissionItemEdit); err != nil {
		return nil, err
	}
	if s.activity != nil {
		_ = s.activity.TrackItemActivity(actor.UserID, itemID, ActivityEdit)
	}
	applyFields := func(ctx context.Context, tx database.Tx, locked *models.Item) error {
		if err := s.bulk.ApplyFieldsInTx(ctx, tx, locked.ID, screenUpdateData(fields), actor.UserID); err != nil {
			return err
		}
		return s.applyTransitionLabels(ctx, tx, locked, actor, fields)
	}
	result, err := NewWorkflowService(s.db).PerformTransition(ctx, PerformTransitionRequest{
		ItemID: itemID, ToStatusID: statusID, ActorUserID: actor.UserID, Modes: []string{"validator", "condition"},
		Fields: fields, EnforceScreen: true, ApplyFields: applyFields,
	}, s.items, s.conditions, s.approvals)
	if err != nil {
		return nil, err
	}
	if (!result.NoOp || result.Loop) && s.events != nil {
		if prov, ok := ActionScriptProvenanceFrom(ctx); ok {
			s.events.EmitStatusChangedWithContext(result.Item, result.OldStatusID, result.NewStatusID, actor.UserID, prov.ActionContext(), actor.Username)
		} else {
			s.events.EmitStatusChanged(result.Item, result.OldStatusID, result.NewStatusID, actor.UserID, actor.Username)
		}
	}
	s.syncStatus(ctx, result.Item.ID, result.NewStatusID, result.NoOp)
	s.recordTransitionComment(ctx, itemID, actor.UserID, fields)
	return &ItemTransitionResult{
		Item: result.Item, OldStatusID: result.OldStatusID, NewStatusID: result.NewStatusID, NoOp: result.NoOp,
	}, nil
}

// applyTransitionLabels replaces the item's label set inside the transition
// transaction when the screen submitted label_ids. The label-change fact is
// recorded in the same transaction so the swap and its history commit together.
func (s *ItemApplicationService) applyTransitionLabels(ctx context.Context, tx database.Tx, item *models.Item, actor AuditActor, fields map[string]any) error {
	labelIDs, present, err := transitionLabelIDs(fields)
	if err != nil {
		return err
	}
	if !present {
		return nil
	}
	labels := repository.NewLabelRepository(s.db)
	for _, labelID := range labelIDs {
		if _, err := labels.GetByID(labelID); err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return NewServiceError(400, fmt.Sprintf("label %d was not found", labelID))
			}
			return err
		}
	}
	before, err := labels.ListForItemTx(tx, item.ID)
	if err != nil {
		return err
	}
	if err := labels.ReplaceItemLabelsTx(ctx, tx, item.ID, labelIDs); err != nil {
		return err
	}
	after, err := labels.ListForItemTx(tx, item.ID)
	if err != nil {
		return err
	}
	if !labelSetsDiffer(before, after) {
		return nil
	}
	return recordLabelChangeFact(s.db, tx, item, before, after, actor)
}

// recordTransitionComment persists the optional comment collected by a
// transition screen. It forwards the request context so script provenance
// (private-trigger protection and comment-trigger suppression) reaches the
// comment service. The move already committed, so a comment failure is logged
// rather than reported as a failed transition.
func (s *ItemApplicationService) recordTransitionComment(ctx context.Context, itemID, authorID int, fields map[string]any) {
	if s.comments == nil {
		return
	}
	content, ok := fields["comment"].(string)
	if !ok || strings.TrimSpace(content) == "" {
		return
	}
	if _, err := s.comments.CreateContext(ctx, CreateCommentParams{
		ItemID: itemID, AuthorID: authorID, ActorUserID: authorID, Content: content,
	}); err != nil {
		slog.Error("failed to persist transition comment",
			slog.String("component", "items"), slog.Int("item_id", itemID), slog.Any("error", err))
	}
}

// ItemBulkTransitionFailure records one selected item a bulk transition could
// not move. Rejections and permission denials are reported per item so the
// rest of the batch can proceed; unexpected errors abort the whole request.
type ItemBulkTransitionFailure struct {
	ItemID  int    `json:"item_id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ItemBulkTransitionResult struct {
	RequestedCount    int                         `json:"requested_count"`
	TransitionedCount int                         `json:"transitioned_count"`
	UnchangedCount    int                         `json:"unchanged_count"`
	FailedCount       int                         `json:"failed_count"`
	Failures          []ItemBulkTransitionFailure `json:"failures"`
}

// BulkScreenBlockedItem names one item a bulk transition refused because its
// target transition carries a screen with unsatisfied required fields.
type BulkScreenBlockedItem struct {
	ItemID int    `json:"item_id"`
	Key    string `json:"key,omitempty"`
}

// BulkTransitionScreenRequiredError refuses an entire bulk transition when at
// least one selected item needs screen input a bulk caller cannot supply. A
// screen is a limitation of the bulk mechanism, not a per-item business rule,
// so the batch is refused instead of partially applied and the client may retry
// without the blocked items.
type BulkTransitionScreenRequiredError struct {
	Blocked []BulkScreenBlockedItem
}

func (e *BulkTransitionScreenRequiredError) Error() string {
	return "bulk transition requires transition screen input for some items"
}

// BulkTransition applies one target status to every requested item in a single
// server-side request, so the client never fans out one transition call per
// item. Workflow validity, conditions, and approvals are enforced per item,
// matching the single-item endpoint, and those rejections are best-effort:
// items that cannot transition are returned in Failures while the rest commit.
// A transition screen is different: the bulk caller cannot collect field values,
// so if any selected item needs screen input the whole request is refused with
// BulkTransitionScreenRequiredError and nothing is applied.
func (s *ItemApplicationService) BulkTransition(ctx context.Context, actor AuditActor, itemIDs []int, toStatusID int) (ItemBulkTransitionResult, error) {
	ids := uniquePositiveSortedIDs(itemIDs)
	if len(ids) == 0 {
		return ItemBulkTransitionResult{}, ErrBulkItemNotFound
	}
	if len(ids) > MaxBulkItemUpdates {
		return ItemBulkTransitionResult{}, ErrBulkItemLimit
	}
	if toStatusID <= 0 {
		return ItemBulkTransitionResult{}, &validation.ValidationError{Field: "to_status_id", Message: "to_status_id is required"}
	}
	blocked, err := s.screenBlockedItems(ids, toStatusID)
	if err != nil {
		return ItemBulkTransitionResult{}, err
	}
	if len(blocked) > 0 {
		return ItemBulkTransitionResult{}, &BulkTransitionScreenRequiredError{Blocked: blocked}
	}
	result := ItemBulkTransitionResult{RequestedCount: len(ids), Failures: []ItemBulkTransitionFailure{}}
	for _, id := range ids {
		transition, err := s.transitionItem(ctx, actor, id, toStatusID, nil)
		if err != nil {
			failure, expected := bulkTransitionFailure(id, err)
			if !expected {
				return ItemBulkTransitionResult{}, err
			}
			result.Failures = append(result.Failures, failure)
			continue
		}
		if transition.NoOp {
			result.UnchangedCount++
		} else {
			result.TransitionedCount++
		}
	}
	result.FailedCount = len(result.Failures)
	emitServiceAudit(s.db, actor, logger.ActionItemBulkTransition, logger.ResourceItem, nil, "", map[string]any{
		"requested":    result.RequestedCount,
		"transitioned": result.TransitionedCount,
		"unchanged":    result.UnchangedCount,
		"failed":       result.FailedCount,
		"to_status_id": toStatusID,
	})
	return result, nil
}

// screenBlockedItems reports the selected items whose target transition needs
// screen input, so BulkTransition can refuse the batch before applying any of
// it. A screen blocks only when a required field is unsatisfied by the item's
// stored state, matching per-item enforcement exactly: optional fields and
// already-satisfied required fields never block a bulk move.
func (s *ItemApplicationService) screenBlockedItems(itemIDs []int, toStatusID int) ([]BulkScreenBlockedItem, error) {
	workflow := NewWorkflowService(s.db)
	transitions := repository.NewTransitionRepository(s.db)
	var blocked []BulkScreenBlockedItem
	for _, id := range itemIDs {
		item, err := s.items.FindByIDWithDetails(id)
		if err != nil {
			// Missing items are reported per item by the apply loop.
			if errors.Is(err, repository.ErrNotFound) {
				continue
			}
			return nil, err
		}
		if item.StatusID == nil {
			continue
		}
		transitionID, err := workflow.resolveGoverningTransitionID(item.WorkspaceID, item.ItemTypeID, int64(*item.StatusID), int64(toStatusID))
		if err != nil {
			return nil, err
		}
		if transitionID == 0 {
			continue
		}
		fields, err := transitions.GetScreenFields(transitionID)
		if err != nil {
			return nil, err
		}
		if len(fields) == 0 {
			continue
		}
		missing, err := workflow.validateTransitionScreenFields(item, fields, nil)
		if err != nil {
			return nil, err
		}
		if len(missing) == 0 {
			continue
		}
		key := ""
		if item.WorkspaceKey != "" && item.WorkspaceItemNumber > 0 {
			key = fmt.Sprintf("%s-%d", item.WorkspaceKey, item.WorkspaceItemNumber)
		}
		blocked = append(blocked, BulkScreenBlockedItem{ItemID: id, Key: key})
	}
	return blocked, nil
}

func bulkTransitionFailure(itemID int, err error) (ItemBulkTransitionFailure, bool) {
	var rejection *TransitionRejection
	var validationErr *validation.ValidationError
	switch {
	case errors.As(err, &rejection):
		return ItemBulkTransitionFailure{ItemID: itemID, Code: rejection.Code, Message: rejection.Message}, true
	case errors.As(err, &validationErr):
		return ItemBulkTransitionFailure{ItemID: itemID, Code: "validation_failed", Message: validationErr.Error()}, true
	case errors.Is(err, ErrItemForbidden):
		return ItemBulkTransitionFailure{ItemID: itemID, Code: "forbidden", Message: "item access forbidden"}, true
	case errors.Is(err, repository.ErrNotFound):
		return ItemBulkTransitionFailure{ItemID: itemID, Code: "not_found", Message: "item not found"}, true
	default:
		return ItemBulkTransitionFailure{}, false
	}
}

// ItemBulkDeleteFailure records one selected item a bulk delete could not
// remove.
type ItemBulkDeleteFailure struct {
	ItemID  int    `json:"item_id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ItemBulkDeleteResult struct {
	RequestedCount int                     `json:"requested_count"`
	DeletedCount   int                     `json:"deleted_count"`
	FailedCount    int                     `json:"failed_count"`
	Failures       []ItemBulkDeleteFailure `json:"failures"`
}

// BulkDelete deletes every requested item in one server-side request instead
// of one DELETE per item from the client. Each deletion keeps the single-item
// history, side effects, and audit record; items that cannot be deleted are
// reported in Failures while the rest commit.
func (s *ItemApplicationService) BulkDelete(actor AuditActor, itemIDs []int) (ItemBulkDeleteResult, error) {
	ids := uniquePositiveSortedIDs(itemIDs)
	if len(ids) == 0 {
		return ItemBulkDeleteResult{}, ErrBulkItemNotFound
	}
	if len(ids) > MaxBulkItemUpdates {
		return ItemBulkDeleteResult{}, ErrBulkItemLimit
	}
	result := ItemBulkDeleteResult{RequestedCount: len(ids), Failures: []ItemBulkDeleteFailure{}}
	for _, id := range ids {
		if err := s.Delete(actor, id); err != nil {
			failure, expected := bulkDeleteFailure(id, err)
			if !expected {
				return ItemBulkDeleteResult{}, err
			}
			result.Failures = append(result.Failures, failure)
			continue
		}
		result.DeletedCount++
	}
	result.FailedCount = len(result.Failures)
	return result, nil
}

func bulkDeleteFailure(itemID int, err error) (ItemBulkDeleteFailure, bool) {
	switch {
	case errors.Is(err, ErrItemDeletionForbidden):
		return ItemBulkDeleteFailure{ItemID: itemID, Code: "forbidden", Message: "item deletion forbidden"}, true
	case errors.Is(err, repository.ErrNotFound):
		return ItemBulkDeleteFailure{ItemID: itemID, Code: "not_found", Message: "item not found"}, true
	default:
		return ItemBulkDeleteFailure{}, false
	}
}

func (s *ItemApplicationService) AvailableTransitions(ctx context.Context, userID, itemID int) (ItemTransitionSummary, error) {
	item, err := s.items.FindByID(itemID)
	if err != nil {
		return ItemTransitionSummary{}, err
	}
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return ItemTransitionSummary{}, err
	}
	workflow := NewWorkflowService(s.db)
	response := ItemTransitionSummary{AvailableTransitions: []ItemTransitionOption{}}
	if item.StatusID != nil {
		response.CurrentStatus, err = workflow.GetStatusName(int64(*item.StatusID))
		if err != nil {
			return ItemTransitionSummary{}, err
		}
	}
	workflowID, err := workflow.GetWorkflowIDForItem(item.WorkspaceID, item.ItemTypeID)
	if err != nil || workflowID == nil {
		return response, err
	}
	if item.StatusID == nil {
		return response, nil
	}
	if current, err := workflow.GetStatusTransitionOption(int64(*item.StatusID)); err != nil {
		return ItemTransitionSummary{}, err
	} else if current != nil {
		response.AvailableTransitions = append(response.AvailableTransitions, itemTransitionOption(*current))
	}
	options, err := workflow.ListAvailableTransitionOptions(*workflowID, int64(*item.StatusID))
	if err != nil {
		return ItemTransitionSummary{}, err
	}
	if s.approvals != nil {
		gatedIDs, summary, gateErr := s.approvals.GetGatedTransitionsForItem(ctx, itemID, userID)
		if gateErr == nil {
			gated := make(map[int]bool, len(gatedIDs))
			for _, id := range gatedIDs {
				gated[id] = true
			}
			kept := options[:0]
			for _, option := range options {
				if !gated[option.TransitionID] {
					kept = append(kept, option)
				}
			}
			options = kept
			response.PendingApproval = summary
		}
	}
	if s.conditions != nil {
		conditionSetID, conditionErr := s.conditions.GetConditionSetIDForItem(item.WorkspaceID, item.ItemTypeID)
		if conditionErr != nil {
			return ItemTransitionSummary{}, conditionErr
		}
		if conditionSetID != nil {
			candidates := make([]TransitionWithID, 0, len(options))
			for _, option := range options {
				color := ""
				if option.CategoryColor != nil {
					color = *option.CategoryColor
				}
				candidates = append(candidates, TransitionWithID{TransitionID: option.TransitionID, StatusID: option.StatusID, BuiltinKey: option.BuiltinKey, StatusName: option.StatusName, CategoryColor: color})
			}
			filtered, filterErr := s.conditions.FilterTransitionsByConditions(ctx, *conditionSetID, candidates, userID, BuildItemContextFromIDs(s.db, itemID, item.WorkspaceID, item.StatusID, item.ItemTypeID))
			if filterErr != nil {
				return ItemTransitionSummary{}, filterErr
			}
			options = options[:0]
			for _, option := range filtered {
				var color *string
				if option.CategoryColor != "" {
					value := option.CategoryColor
					color = &value
				}
				options = append(options, StatusTransitionOption{TransitionID: option.TransitionID, StatusID: option.StatusID, BuiltinKey: option.BuiltinKey, StatusName: option.StatusName, CategoryColor: color})
			}
		}
	}
	seen := map[int]bool{*item.StatusID: true}
	transitionIDs := make([]int, 0, len(options))
	for _, option := range options {
		transitionIDs = append(transitionIDs, option.TransitionID)
	}
	screens, err := repository.NewTransitionRepository(s.db).ScreensForTransitions(transitionIDs)
	if err != nil {
		return ItemTransitionSummary{}, err
	}
	for _, option := range options {
		if !seen[option.StatusID] {
			entry := itemTransitionOption(option)
			if screen, ok := screens[option.TransitionID]; ok {
				entry.Screen = &ItemTransitionScreen{ID: screen.ID, Name: screen.Name, FieldCount: screen.FieldCount, RequiredFieldCount: screen.RequiredFieldCount}
			}
			response.AvailableTransitions = append(response.AvailableTransitions, entry)
			seen[option.StatusID] = true
		}
	}
	return response, nil
}

func (s *ItemApplicationService) TransitionMatrix(ctx context.Context, userID, workspaceID int) (map[string][]ItemTransitionOption, error) {
	if err := s.require(userID, workspaceID, models.PermissionItemView); err != nil {
		return nil, err
	}
	matrix, err := s.matrix.Load(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]ItemTransitionOption)
	for itemTypeID, byStatus := range matrix.ByItemType {
		for statusID, options := range byStatus {
			key := strconv.Itoa(itemTypeID) + ":" + strconv.Itoa(statusID)
			result[key] = make([]ItemTransitionOption, 0, len(options))
			for _, option := range options {
				result[key] = append(result[key], itemTransitionOption(option))
			}
		}
	}
	return result, nil
}

func (s *ItemApplicationService) AnalyzeTypeChange(userID, itemID, targetTypeID int) (*ItemTypeChangeAnalysis, error) {
	item, err := s.items.FindByIDWithDetails(itemID)
	if err != nil {
		return nil, err
	}
	if err := s.require(userID, item.WorkspaceID, models.PermissionItemEdit); err != nil {
		return nil, err
	}
	return s.typeChangeService().Analyze(item, targetTypeID)
}

func (s *ItemApplicationService) ChangeType(ctx context.Context, actor AuditActor, itemID int, input ItemTypeChangeInput) (*models.Item, error) {
	original, err := s.items.FindByIDWithDetails(itemID)
	if err != nil {
		return nil, err
	}
	if err := s.require(actor.UserID, original.WorkspaceID, models.PermissionItemEdit); err != nil {
		return nil, err
	}
	service := s.typeChangeService()
	analysis, err := service.Analyze(original, input.TargetItemTypeID)
	if err != nil {
		return nil, err
	}
	if original.ItemTypeID != nil && *original.ItemTypeID == input.TargetItemTypeID && !analysis.RequiresMigration {
		return s.Get(ctx, actor.UserID, itemID, false)
	}
	var nextStatusID *int
	if analysis.RequiresMigration {
		if input.TargetStatusID == nil {
			return nil, ErrItemTypeMigrationRequired
		}
		if analysis.TargetWorkflowID != nil {
			allowed, err := service.IsStatusInWorkflow(*input.TargetStatusID, *analysis.TargetWorkflowID)
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, &validation.ValidationError{Field: "target_status_id", Message: "status is not part of the target workflow"}
			}
		}
		if err := service.ValidateStatusMapping(ctx, original, input.TargetItemTypeID, analysis.TargetWorkflowID, input.TargetStatusID); err != nil {
			return nil, err
		}
		nextStatusID = input.TargetStatusID
	}
	if s.activity != nil {
		_ = s.activity.TrackItemActivity(actor.UserID, itemID, ActivityEdit)
	}
	history, err := service.ApplyChange(itemID, actor.UserID, input.TargetItemTypeID, nextStatusID, original)
	if err != nil {
		return nil, err
	}
	updated, err := s.items.FindByIDWithDetails(itemID)
	if err != nil {
		return nil, err
	}
	statusChanged := nextStatusID != nil && !equalItemIntPointers(original.StatusID, updated.StatusID)
	if s.events != nil {
		s.events.EmitItemUpdated(original, updated, statusChanged, false, actor.UserID, history, actor.Username)
	}
	s.syncStatus(ctx, updated.ID, updated.StatusID, !statusChanged)
	return s.Get(ctx, actor.UserID, itemID, false)
}

func (s *ItemApplicationService) Children(ctx context.Context, userID, itemID int) ([]models.Item, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	// Cross-workspace children exist by design (see validateParentHierarchy),
	// so the child query must be scoped to workspaces the caller can view.
	// The parent's workspace is always allowed: the caller was just authorized
	// on the parent, which may be via an approval pool rather than membership.
	parentWorkspaceID, err := s.items.GetWorkspaceIDCtx(ctx, itemID)
	if err != nil {
		return nil, err
	}
	allowedWorkspaceIDs := []int{parentWorkspaceID}
	if s.perm != nil {
		accessible, err := s.perm.AccessibleWorkspaceIDs(userID)
		if err != nil {
			return nil, err
		}
		allowedWorkspaceIDs = append(allowedWorkspaceIDs, accessible...)
	}
	items, err := s.hierarchy.GetChildrenInWorkspacesContext(ctx, itemID, allowedWorkspaceIDs)
	if err != nil {
		return nil, err
	}
	if err := s.enrich(ctx, userID, items); err != nil {
		return nil, err
	}
	return items, nil
}

// filterViewableByWorkspace drops items whose workspace the caller cannot view.
// Workspaces in alwaysAllowed are kept without a permission lookup: the caller
// was already authorized on the starting item there, possibly through an
// approval pool rather than membership. Decisions are cached per workspace.
func (s *ItemApplicationService) filterViewableByWorkspace(userID int, items []models.Item, alwaysAllowed ...int) ([]models.Item, error) {
	if len(items) == 0 {
		return items, nil
	}
	allowed := make(map[int]bool, len(alwaysAllowed))
	for _, id := range alwaysAllowed {
		allowed[id] = true
	}
	permissions := make(map[int]bool)
	out := make([]models.Item, 0, len(items))
	for _, item := range items {
		if allowed[item.WorkspaceID] {
			out = append(out, item)
			continue
		}
		viewable, ok := permissions[item.WorkspaceID]
		if !ok {
			if s.perm == nil {
				viewable = false
			} else {
				var err error
				viewable, err = s.perm.HasWorkspacePermission(userID, item.WorkspaceID, models.PermissionItemView)
				if err != nil {
					return nil, err
				}
			}
			permissions[item.WorkspaceID] = viewable
		}
		if viewable {
			out = append(out, item)
		}
	}
	return out, nil
}

func (s *ItemApplicationService) Ancestors(ctx context.Context, userID, itemID int) ([]models.Item, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	items, err := s.hierarchy.GetAncestorsContext(ctx, itemID)
	if err != nil {
		return nil, err
	}
	// Cross-workspace ancestors exist by design; drop the ones the caller
	// cannot view instead of disclosing their content through a visible item.
	workspaceID, err := s.items.GetWorkspaceIDCtx(ctx, itemID)
	if err != nil {
		return nil, err
	}
	items, err = s.filterViewableByWorkspace(userID, items, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := s.enrich(ctx, userID, items); err != nil {
		return nil, err
	}
	return items, nil
}

// ItemAncestorsBatchEntry pairs one requested item with its ancestor chain
// (root -> parent, excluding the item itself).
type ItemAncestorsBatchEntry struct {
	ItemID    int           `json:"item_id"`
	Ancestors []models.Item `json:"ancestors"`
}

// BatchAncestors resolves ancestor chains for many items in one request,
// backing the tree view's hierarchy-gap filling. Ids the caller cannot view or
// that don't exist are silently omitted, matching Batch.
func (s *ItemApplicationService) BatchAncestors(ctx context.Context, userID int, ids []int) ([]ItemAncestorsBatchEntry, error) {
	loaded, err := s.items.FindByIDsWithDetails(ids)
	if err != nil {
		return nil, err
	}
	loadedByID := make(map[int]*models.Item, len(loaded))
	for _, item := range loaded {
		loadedByID[item.ID] = item
	}
	allowed := make([]int, 0, len(ids))
	permissions := make(map[int]bool)
	for _, id := range ids {
		item, exists := loadedByID[id]
		if !exists {
			continue
		}
		allowedFlag, ok := permissions[item.WorkspaceID]
		if !ok {
			allowedFlag, err = s.perm.HasWorkspacePermission(userID, item.WorkspaceID, models.PermissionItemView)
			if err != nil {
				return nil, err
			}
			permissions[item.WorkspaceID] = allowedFlag
		}
		if allowedFlag {
			allowed = append(allowed, id)
		}
	}

	chains, err := s.hierarchy.GetAncestorsForItemsContext(ctx, allowed)
	if err != nil {
		return nil, err
	}
	// Ancestor chains can cross into workspaces the caller cannot view; drop
	// those entries before enrichment so their content never leaves the service.
	for id, chain := range chains {
		filtered, err := s.filterViewableByWorkspace(userID, chain)
		if err != nil {
			return nil, err
		}
		chains[id] = filtered
	}
	// Enrich every distinct ancestor once, then index by id for regrouping.
	seen := make(map[int]struct{})
	flat := make([]models.Item, 0)
	for _, chain := range chains {
		for _, ancestor := range chain {
			if _, dup := seen[ancestor.ID]; dup {
				continue
			}
			seen[ancestor.ID] = struct{}{}
			flat = append(flat, ancestor)
		}
	}
	if err := s.enrich(ctx, userID, flat); err != nil {
		return nil, err
	}
	enrichedByID := make(map[int]models.Item, len(flat))
	for _, ancestor := range flat {
		enrichedByID[ancestor.ID] = ancestor
	}

	entries := make([]ItemAncestorsBatchEntry, 0, len(allowed))
	for _, id := range allowed {
		chain := chains[id]
		enriched := make([]models.Item, len(chain))
		for i, ancestor := range chain {
			enriched[i] = enrichedByID[ancestor.ID]
		}
		entries = append(entries, ItemAncestorsBatchEntry{ItemID: id, Ancestors: enriched})
	}
	return entries, nil
}

func (s *ItemApplicationService) Descendants(ctx context.Context, userID, itemID, maxDepth int) ([]models.Item, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	items, err := s.hierarchy.GetDescendantsContext(ctx, itemID, maxDepth)
	if err != nil {
		return nil, err
	}
	// Cross-workspace descendants exist by design; drop the ones the caller
	// cannot view instead of disclosing their content through a visible item.
	workspaceID, err := s.items.GetWorkspaceIDCtx(ctx, itemID)
	if err != nil {
		return nil, err
	}
	items, err = s.filterViewableByWorkspace(userID, items, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := s.enrich(ctx, userID, items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *ItemApplicationService) TimeRollup(ctx context.Context, userID, itemID, maxDepth int) (*models.TimeRollup, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	workspaceID, err := s.items.GetWorkspaceIDCtx(ctx, itemID)
	if err != nil {
		return nil, err
	}
	allowedWorkspaceIDs, err := s.allowedWorkspaceIDs(userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return s.items.GetTimeRollup(itemID, maxDepth, 0, allowedWorkspaceIDs)
}

// allowedWorkspaceIDs returns the caller's accessible workspaces plus
// alwaysAllowed. The alwaysAllowed entries skip the permission lookup because
// the caller was already authorized on an item there, possibly through an
// approval pool rather than membership.
func (s *ItemApplicationService) allowedWorkspaceIDs(userID int, alwaysAllowed ...int) ([]int, error) {
	ids := append([]int(nil), alwaysAllowed...)
	if s.perm == nil {
		return ids, nil
	}
	accessible, err := s.perm.AccessibleWorkspaceIDs(userID)
	if err != nil {
		return nil, err
	}
	return append(ids, accessible...), nil
}

func (s *ItemApplicationService) StatusDurations(ctx context.Context, userID, itemID int) (*models.ItemStatusDurations, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	return s.items.GetStatusDurations(ctx, itemID, time.Now())
}

func (s *ItemApplicationService) History(ctx context.Context, userID, itemID int) ([]models.ItemHistory, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	includeAgentOwner, _ := s.perm.IsSystemAdmin(userID)
	if !includeAgentOwner {
		includeAgentOwner, _ = s.perm.HasGlobalPermission(userID, models.PermissionUserList)
	}
	history, err := s.items.GetHistoryWithApprovals(itemID, includeAgentOwner)
	if err != nil {
		return nil, err
	}
	resolution := &historyResolution{
		userID:          userID,
		allowedProjects: s.allowedProjectIDs(userID),
		// One cache per history read: a long feed repeats the same workspace,
		// status, or user id across rows, and each miss is a database round trip.
		names: map[string]string{},
	}
	for i := range history {
		s.resolveHistory(&history[i], resolution)
	}
	return history, nil
}

func (s *ItemApplicationService) Watch(ctx context.Context, userID, itemID int, reason string) (ItemWatchStatus, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return ItemWatchStatus{}, err
	}
	if strings.TrimSpace(reason) == "" {
		reason = "User subscribed to item notifications"
	}
	if err := s.items.Watch(userID, itemID, reason); err != nil {
		return ItemWatchStatus{}, err
	}
	s.invalidateWatchCache(userID)
	return s.watchStatus(userID, itemID)
}

func (s *ItemApplicationService) Unwatch(ctx context.Context, userID, itemID int) (ItemWatchStatus, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return ItemWatchStatus{}, err
	}
	if err := s.items.Unwatch(userID, itemID); err != nil {
		return ItemWatchStatus{}, err
	}
	s.invalidateWatchCache(userID)
	return s.watchStatus(userID, itemID)
}

func (s *ItemApplicationService) WatchStatus(ctx context.Context, userID, itemID int) (ItemWatchStatus, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return ItemWatchStatus{}, err
	}
	return s.watchStatus(userID, itemID)
}

// Watchers lists every user watching the item. Anyone who can view the item
// may see who else is watching it.
func (s *ItemApplicationService) Watchers(ctx context.Context, userID, itemID int) ([]models.ItemWatcher, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	return s.items.ListWatchers(itemID)
}

// AddWatcher subscribes targetUserID to the item on the actor's behalf.
// Adding yourself only needs view access; adding someone else needs edit
// access, and the target must be an active user who can view the item.
func (s *ItemApplicationService) AddWatcher(ctx context.Context, actorID, itemID, targetUserID int) ([]models.ItemWatcher, error) {
	if targetUserID == actorID {
		if _, err := s.Watch(ctx, actorID, itemID, ""); err != nil {
			return nil, err
		}
		return s.items.ListWatchers(itemID)
	}
	workspaceID, err := s.requireManageWatchers(ctx, actorID, itemID)
	if err != nil {
		return nil, err
	}
	active, err := s.items.IsActiveUser(targetUserID)
	if err != nil {
		return nil, err
	}
	canView := false
	if active {
		if canView, err = s.canView(ctx, targetUserID, itemID, workspaceID); err != nil {
			return nil, err
		}
	}
	if !canView {
		return nil, &validation.ValidationError{Field: "user_id", Message: "user cannot view this item"}
	}
	reason := fmt.Sprintf("Added as watcher by user %d", actorID)
	if err := s.items.Watch(targetUserID, itemID, reason); err != nil {
		return nil, err
	}
	s.invalidateWatchCache(targetUserID)
	return s.items.ListWatchers(itemID)
}

// RemoveWatcher unsubscribes targetUserID from the item. Removing yourself
// only needs view access; removing someone else needs edit access.
func (s *ItemApplicationService) RemoveWatcher(ctx context.Context, actorID, itemID, targetUserID int) ([]models.ItemWatcher, error) {
	if targetUserID == actorID {
		if _, err := s.Unwatch(ctx, actorID, itemID); err != nil {
			return nil, err
		}
		return s.items.ListWatchers(itemID)
	}
	if _, err := s.requireManageWatchers(ctx, actorID, itemID); err != nil {
		return nil, err
	}
	if err := s.items.Unwatch(targetUserID, itemID); err != nil {
		return nil, err
	}
	s.invalidateWatchCache(targetUserID)
	return s.items.ListWatchers(itemID)
}

// requireManageWatchers hides the item from users who cannot view it and
// returns ErrItemWatcherForbidden for viewers without edit access.
func (s *ItemApplicationService) requireManageWatchers(ctx context.Context, actorID, itemID int) (int, error) {
	workspaceID, err := s.items.GetWorkspaceIDCtx(ctx, itemID)
	if err != nil {
		return 0, err
	}
	canView, err := s.canView(ctx, actorID, itemID, workspaceID)
	if err != nil {
		return 0, err
	}
	if !canView {
		return 0, repository.ErrNotFound
	}
	if err := s.require(actorID, workspaceID, models.PermissionItemEdit); err != nil {
		if errors.Is(err, ErrItemForbidden) {
			return 0, ErrItemWatcherForbidden
		}
		return 0, err
	}
	return workspaceID, nil
}

func (s *ItemApplicationService) watchStatus(userID, itemID int) (ItemWatchStatus, error) {
	watching, err := s.items.IsWatching(userID, itemID)
	if err != nil {
		return ItemWatchStatus{}, err
	}
	count, err := s.items.CountWatchers(itemID)
	if err != nil {
		return ItemWatchStatus{}, err
	}
	return ItemWatchStatus{ItemID: itemID, Watching: watching, WatcherCount: count}, nil
}

func (s *ItemApplicationService) invalidateWatchCache(userID int) {
	if s.activity != nil {
		_ = s.activity.InvalidateUserCache(userID)
	}
}

func (s *ItemApplicationService) PersonalTasks(ctx context.Context, userID, itemID int) ([]models.Item, error) {
	if err := s.requireView(ctx, userID, itemID); err != nil {
		return nil, err
	}
	workspaceID, err := repository.NewWorkspaceRepository(s.db).GetActivePersonalWorkspaceID(userID)
	if errors.Is(err, repository.ErrNotFound) {
		return []models.Item{}, nil
	}
	if err != nil {
		return nil, err
	}
	items, err := s.items.ListRelatedPersonalItems(itemID, workspaceID)
	if items == nil {
		items = []models.Item{}
	}
	return items, err
}

func (s *ItemApplicationService) UnlinkPersonalTask(userID, itemID int) error {
	ownership, err := s.items.GetItemWorkspaceOwnership(itemID)
	if err != nil {
		return err
	}
	if !ownership.IsPersonal || ownership.OwnerID == nil || *ownership.OwnerID != userID {
		return ErrItemForbidden
	}
	return s.items.ClearRelatedWorkItem(itemID)
}

func (s *ItemApplicationService) require(userID, workspaceID int, permission string) error {
	if s.perm == nil {
		return ErrItemForbidden
	}
	allowed, err := s.perm.HasWorkspacePermission(userID, workspaceID, permission)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrItemForbidden
	}
	return nil
}

func (s *ItemApplicationService) requireWorkspaceMove(userID, itemID, destinationWorkspaceID int) error {
	if destinationWorkspaceID < 1 {
		return &validation.ValidationError{Field: "destination_workspace_id", Message: "destination_workspace_id is required"}
	}
	sourceWorkspaceID, err := s.items.GetWorkspaceID(itemID)
	if err != nil {
		return err
	}
	if err := s.require(userID, sourceWorkspaceID, models.PermissionItemEdit); err != nil {
		return err
	}
	if err := s.require(userID, destinationWorkspaceID, models.PermissionItemCreate); err != nil {
		return err
	}
	// Moving an item detaches its direct children, including children in other
	// workspaces. Require item.edit in every child's workspace and refuse the
	// whole operation otherwise, mirroring ReparentChildren.
	children, err := s.items.GetChildren(itemID)
	if err != nil {
		return err
	}
	checked := map[int]bool{sourceWorkspaceID: true}
	for _, child := range children {
		if checked[child.WorkspaceID] {
			continue
		}
		if err := s.require(userID, child.WorkspaceID, models.PermissionItemEdit); err != nil {
			return err
		}
		checked[child.WorkspaceID] = true
	}
	return nil
}

func (s *ItemApplicationService) invalidateHierarchy(itemID int) {
	if s.cache == nil {
		return
	}
	_ = s.cache.InvalidateItemHierarchy(itemID, nil)
	descendantIDs, err := s.hierarchy.GetDescendantIDsContext(context.Background(), itemID, 0)
	if err != nil {
		return
	}
	for _, descendantID := range descendantIDs {
		_ = s.cache.InvalidateItemHierarchy(descendantID, nil)
	}
}

func (s *ItemApplicationService) typeChangeService() *ItemTypeChangeService {
	service := NewItemTypeChangeService(s.db)
	if s.conditions != nil {
		service = service.WithConditionService(s.conditions)
	}
	return service
}

func (s *ItemApplicationService) syncStatus(ctx context.Context, itemID int, statusID *int, skip bool) {
	if skip || statusID == nil || s.issueSync == nil {
		return
	}
	go func(status int) {
		syncContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		s.issueSync.PushStatusToGitHub(syncContext, itemID, status)
	}(*statusID)
}

func itemTransitionOption(option StatusTransitionOption) ItemTransitionOption {
	result := ItemTransitionOption{
		ID: option.StatusID, BuiltinKey: option.BuiltinKey, Name: option.StatusName,
		Value: strings.ToLower(strings.ReplaceAll(option.StatusName, " ", "_")),
	}
	if option.CategoryColor != nil {
		result.CategoryColor = *option.CategoryColor
	}
	return result
}

func equalItemIntPointers(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func unwrapItemPermission(err error) error {
	if errors.Is(err, ErrItemForbidden) {
		return nil
	}
	return err
}

// itemsVisibleInDelta resolves, for the given candidate ids, which are still
// visible under the caller's workspace and collection scope. One list query
// covers the whole batch.
func (s *ItemApplicationService) itemsVisibleInDelta(ctx context.Context, request ItemChangesRequest, workspaceIDs, itemIDs []int) (map[int]bool, error) {
	visible := make(map[int]bool, len(itemIDs))
	if len(itemIDs) == 0 {
		return visible, nil
	}
	items, _, err := s.crud.ListWithQLContext(ctx, ListWithQLParams{
		WorkspaceID: request.WorkspaceID, CollectionID: request.CollectionID, SubQLQuery: request.SubQL,
		WorkspaceIDs: workspaceIDs, UserID: request.UserID, Filters: ItemFilters{ItemIDs: itemIDs},
		Pagination: PaginationParams{Limit: len(itemIDs)},
	})
	if errors.Is(err, ErrCollectionNotFound) {
		return visible, nil
	}
	if err != nil {
		return nil, err
	}
	for i := range items {
		visible[items[i].ID] = true
	}
	return visible, nil
}

func (s *ItemApplicationService) applyBulkEffects(actor AuditActor, results []UpdateItemResult) []*models.Item {
	items := make([]models.Item, 0, len(results))
	for i := range results {
		result := &results[i]
		if result.OriginalItem == nil || result.Item == nil {
			continue
		}
		original, updated := result.OriginalItem, result.Item
		if s.activity != nil {
			_ = s.activity.TrackItemActivity(actor.UserID, updated.ID, ActivityEdit)
		}
		if s.cache != nil && (original.InheritProject != updated.InheritProject || !equalItemIntPointers(original.ProjectID, updated.ProjectID) || !equalItemIntPointers(original.ParentID, updated.ParentID)) {
			s.invalidateHierarchy(updated.ID)
		}
		if s.events != nil {
			s.events.EmitItemUpdated(original, updated, result.StatusChanged, !equalItemIntPointers(original.AssigneeID, updated.AssigneeID), actor.UserID, result.FieldChanges, actor.Username)
		}
		if s.mentions != nil && original.Description != updated.Description {
			_ = s.mentions.ProcessMentions(ProcessMentionsParams{
				SourceType: "item_description", SourceID: updated.ID, Content: updated.Description,
				ItemID: updated.ID, WorkspaceID: updated.WorkspaceID, ActorUserID: actor.UserID,
			})
		}
		items = append(items, *updated)
	}
	NewTimePermissionService(s.db, s.perm).MaskInaccessibleProjectNames(actor.UserID, items)
	MaskInaccessibleRelatedWorkItems(actor.UserID, items, s.perm)
	output := make([]*models.Item, len(items))
	for i := range items {
		output[i] = &items[i]
	}
	return output
}

func (s *ItemApplicationService) canView(ctx context.Context, userID, itemID, workspaceID int) (bool, error) {
	if err := s.require(userID, workspaceID, models.PermissionItemView); err == nil {
		return true, nil
	} else if !errors.Is(err, ErrItemForbidden) {
		return false, err
	}
	return s.canViewViaApproval(ctx, userID, itemID)
}

// canViewViaApproval grants view to a user with an active pool membership on
// the item, the approver-derived fallback the single-item read uses.
func (s *ItemApplicationService) canViewViaApproval(ctx context.Context, userID, itemID int) (bool, error) {
	if s.approvals == nil {
		return false, nil
	}
	return s.approvals.UserHasActivePoolMembershipOnItem(ctx, userID, itemID, nil)
}

func (s *ItemApplicationService) requireView(ctx context.Context, userID, itemID int) error {
	workspaceID, err := s.items.GetWorkspaceIDCtx(ctx, itemID)
	if err != nil {
		return err
	}
	allowed, err := s.canView(ctx, userID, itemID, workspaceID)
	if err != nil {
		return err
	}
	if !allowed {
		return repository.ErrNotFound
	}
	return nil
}

// CanReadCollection reports whether the user may read the collection, applying
// the same private-collection and home-workspace rule as the internal item
// reads. Board surfaces reuse it so staff see what they see internally.
func (s *ItemApplicationService) CanReadCollection(userID, collectionID int) (bool, error) {
	workspaceIDs, err := s.perm.AccessibleWorkspaceIDs(userID)
	if err != nil {
		return false, err
	}
	return s.requireCollectionRead(userID, collectionID, workspaceIDs) == nil, nil
}

// RequireViewItem returns nil when the user may view the item, using the same
// workspace and active-approver rules as the internal single-item read. It
// returns repository.ErrNotFound when the item is not visible.
func (s *ItemApplicationService) RequireViewItem(ctx context.Context, userID, itemID int) error {
	return s.requireView(ctx, userID, itemID)
}

func (s *ItemApplicationService) allowedProjectIDs(userID int) map[int]struct{} {
	projects, err := NewTimePermissionService(s.db, s.perm).GetAccessibleProjects(userID)
	if err != nil {
		return map[int]struct{}{}
	}
	if projects == nil {
		return nil
	}
	allowed := make(map[int]struct{}, len(projects))
	for _, id := range projects {
		allowed[id] = struct{}{}
	}
	return allowed
}

func (s *ItemApplicationService) resolveHistory(entry *models.ItemHistory, res *historyResolution) {
	if name := s.resolveHistoryFieldName(entry.FieldName, res); name != "" {
		entry.ResolvedFieldName = &name
	}
	if entry.OldValue != nil && *entry.OldValue != "" {
		if value := s.resolveHistoryValue(entry.FieldName, *entry.OldValue, res); value != "" {
			entry.ResolvedOldValue = &value
		}
	}
	if entry.NewValue != nil && *entry.NewValue != "" {
		if value := s.resolveHistoryValue(entry.FieldName, *entry.NewValue, res); value != "" {
			entry.ResolvedNewValue = &value
		}
	}
}

func (s *ItemApplicationService) resolveHistoryFieldName(field string, res *historyResolution) string {
	cacheKey := "name\x00" + field
	if name, ok := res.names[cacheKey]; ok {
		return name
	}
	name := s.resolveHistoryFieldNameUncached(field, res)
	res.names[cacheKey] = name
	return name
}

func (s *ItemApplicationService) resolveHistoryValue(field, value string, res *historyResolution) string {
	cacheKey := field + "\x00" + value
	if resolved, ok := res.names[cacheKey]; ok {
		return resolved
	}
	resolved := s.resolveHistoryValueUncached(field, value, res)
	res.names[cacheKey] = resolved
	return resolved
}

func (s *ItemApplicationService) resolveHistoryValueUncached(field, value string, res *historyResolution) string {
	if field == "milestones" {
		names := make([]string, 0)
		for _, part := range strings.Split(value, ",") {
			if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
				if name := s.resolver.ResolveMilestoneName(id); name != "" {
					names = append(names, name)
				}
			}
		}
		return strings.Join(names, ", ")
	}
	if name := s.resolveCustomFieldValue(field, value, res); name != "" {
		return name
	}
	if name := s.resolveVirtualFieldValue(field, value, res); name != "" {
		return name
	}
	id, err := strconv.Atoi(value)
	if err != nil {
		return ""
	}
	switch field {
	case "assignee_id", "creator_id", "reporter_id":
		return s.resolver.ResolveUserName(id)
	case "creator_portal_customer_id":
		return s.resolver.ResolvePortalCustomerName(id)
	case "workspace_id":
		return s.resolver.ResolveWorkspaceName(id)
	case "team_id":
		return s.resolver.ResolveTeamName(id)
	case "priority_id":
		return s.resolver.ResolvePriorityName(id)
	case "status_id":
		return s.resolver.ResolveStatusName(id)
	case "parent_id", "merged_into_item_id", "merged_item_id", "split_item_id":
		return s.resolver.ResolveItemKey(id)
	case "related_work_item_id":
		if !s.relatedItemVisible(res.userID, id) {
			return ""
		}
		return s.resolver.ResolveItemKey(id)
	case "project_id", "time_project_id":
		if res.allowedProjects != nil {
			if _, allowed := res.allowedProjects[id]; !allowed {
				return ""
			}
		}
		return s.resolver.ResolveProjectName(id)
	case "milestone_id":
		return s.resolver.ResolveMilestoneName(id)
	case "item_type_id":
		return s.resolver.ResolveItemTypeName(id)
	case "iteration_id":
		return s.resolver.ResolveIterationName(id)
	default:
		return ""
	}
}

// relatedItemVisible reports whether the viewer can see a related work item,
// so history never reveals the key of an item in an inaccessible workspace.
func (s *ItemApplicationService) relatedItemVisible(userID, itemID int) bool {
	workspaceID, err := s.items.GetWorkspaceID(itemID)
	if err != nil {
		return false
	}
	allowed, err := s.perm.HasWorkspacePermission(userID, workspaceID, models.PermissionItemView)
	if err != nil {
		return false
	}
	return allowed
}

func (s *ItemApplicationService) enrich(ctx context.Context, userID int, items []models.Item) error {
	return s.enrichWithMilestones(ctx, userID, items, true)
}

// enrichWithMilestones decorates items and, when loadMilestones is set, owns
// the milestone lookup. A caller whose items already carry milestones passes
// false so a single detail read loads them exactly once.
func (s *ItemApplicationService) enrichWithMilestones(ctx context.Context, userID int, items []models.Item, loadMilestones bool) error {
	NewTimePermissionService(s.db, s.perm).MaskInaccessibleProjectNamesContext(ctx, userID, items)
	MaskInaccessibleRelatedWorkItems(userID, items, s.perm)
	s.decorateItemKeys(ctx, userID, items)
	if err := repository.NewLabelRepository(s.db).LoadForItemsContext(ctx, items); err != nil {
		return err
	}
	if !loadMilestones {
		return nil
	}
	return repository.NewMilestoneAttachRepository(s.db).LoadForItemsContext(ctx, items)
}

// decorateItemKeys builds each item's display key and resolves its parent
// context. Parent resolution is delegated to HierarchyService so the
// cross-workspace permission gate has one implementation shared with AI reads.
func (s *ItemApplicationService) decorateItemKeys(ctx context.Context, userID int, items []models.Item) {
	refs := make([]ParentRef, 0, len(items))
	for i := range items {
		item := &items[i]
		if item.WorkspaceKey != "" && item.WorkspaceItemNumber > 0 {
			item.Key = fmt.Sprintf("%s-%d", item.WorkspaceKey, item.WorkspaceItemNumber)
		}
		if item.ParentID == nil || item.ParentWorkspaceItemNumber == nil {
			continue
		}
		refs = append(refs, ParentRef{
			ChildID:                   item.ID,
			ParentID:                  *item.ParentID,
			ChildWorkspaceID:          item.WorkspaceID,
			ChildWorkspaceKey:         item.WorkspaceKey,
			ParentWorkspaceItemNumber: *item.ParentWorkspaceItemNumber,
			ParentTitle:               item.ParentTitle,
		})
	}
	if len(refs) == 0 {
		return
	}

	summaries, err := s.hierarchy.ResolveParentSummaries(ctx, userID, refs)
	if err != nil {
		// Fail closed: withhold every parent rather than leak one on error.
		summaries = map[int]ParentSummary{}
	}
	for i := range items {
		item := &items[i]
		if item.ParentID == nil {
			continue
		}
		summary, ok := summaries[item.ID]
		if !ok {
			item.ParentTitle = ""
			item.ParentWorkspaceItemNumber = nil
			continue
		}
		item.ParentKey = summary.Key
		item.ParentTitle = summary.Title
		number := summary.ItemNumber
		item.ParentWorkspaceItemNumber = &number
	}
}
