package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"windshift/internal/database"
	"windshift/internal/itemevents"
	"windshift/internal/models"
)

// ErrMissingItemType is returned by CreateItem when the caller did not
// supply an item_type_id and no workspace or global default could be
// resolved. The handler maps this to a 400 instead of a 500.
var ErrMissingItemType = errors.New("item_type_id is required: workspace has no default item type configured")

// ErrInvalidItemType is returned by CreateItem when the caller supplied an
// item_type_id that does not exist in the item_types table. Guards against
// dangling type references (e.g. `ws task create --type 999`). The handler
// maps this to a 400 instead of a 500.
var ErrInvalidItemType = errors.New("item_type_id does not reference a valid item type")

// mapTextStatusToID maps legacy text status values to status IDs
// Returns nil if the status cannot be mapped
// Default status IDs from database setup:
// 1: "Open", 2: "To Do", 3: "In Progress", 4: "Under Review", 5: "Done", 6: "Closed"
func mapTextStatusToID(status string) *int {
	normalized := strings.ToLower(strings.TrimSpace(status))
	normalized = strings.ReplaceAll(normalized, "_", " ") // Handle in_progress -> in progress

	switch normalized {
	case "open":
		id := 1
		return &id
	case "to do", "todo":
		id := 2
		return &id
	case "in progress", "inprogress", "in-progress":
		id := 3
		return &id
	case "under review", "review":
		id := 4
		return &id
	case "done", "completed":
		id := 5
		return &id
	case "closed":
		id := 6
		return &id
	default:
		return nil
	}
}

// priorityNameAliases maps legacy text priority values onto the canonical
// priority names used by the default catalog.
var priorityNameAliases = map[string]string{
	"urgent": "Critical",
}

// resolvePriorityIDByName maps a legacy text priority onto a catalog priority
// ID by name. Priorities are configurable, so the seeded IDs cannot be assumed;
// an unknown name returns nil so the caller can fall back to the default.
func resolvePriorityIDByName(db database.Database, priority string) (*int, error) {
	name := strings.TrimSpace(priority)
	if alias, ok := priorityNameAliases[strings.ToLower(name)]; ok {
		name = alias
	}
	var id int
	err := db.QueryRow(`SELECT id FROM priorities WHERE LOWER(name) = LOWER(?) ORDER BY id LIMIT 1`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve priority %q: %w", priority, err)
	}
	return &id, nil
}

// ItemCreationParams contains all parameters for creating an item
type ItemCreationParams struct {
	WorkspaceID int
	// WorkspaceKey is the workspace's display key. Callers that validate first
	// carry it from the validation result so the creation snapshot has the
	// item key without a second lookup.
	WorkspaceKey string
	// ItemTypeValidated is set by callers that already checked the item type's
	// parent boundary through ValidateItemCreation. The low-level creation path
	// can then skip the duplicate hierarchy lookup; callers that did not run the
	// shared validation leave it false.
	ItemTypeValidated       bool
	Title                   string
	Description             string
	Status                  string // Text status (legacy) - mapped to StatusID if StatusID is nil
	StatusID                *int   // Direct status ID - takes precedence over Status text
	ItemTypeID              *int
	Priority                string // Text priority (legacy) - mapped to PriorityID if PriorityID is nil
	PriorityID              *int   // Direct priority ID - takes precedence over Priority text
	IsTask                  bool
	ParentID                *int
	MilestoneIDs            []int
	LabelIDs                []int
	IterationID             *int
	ProjectID               *int
	InheritProject          bool
	TimeProjectID           *int
	AssigneeID              *int
	TeamID                  *int // Team assigned to own/handle the item
	ReporterID              *int // Reporter/submitter of the item
	CreatorID               *int
	CreatorPortalCustomerID *int
	// ContactEmail/ContactName carry an unverified inbound email sender that is
	// not yet a portal identity (WI-2365).
	ContactEmail          string
	ContactName           string
	ChannelID             *int       // Portal-specific: track portal/channel
	RequestTypeID         *int       // Portal-specific: track request type
	IntakeID              *int       // Email-specific: intake that created this item (WI-1644)
	PortalOrgShared       bool       // Portal-specific: creator shared the request with their organisation (WI-1139)
	DueDate               *time.Time // Due date for the item
	StartDate             *time.Time // Start date for the item
	EndDate               *time.Time // End date for the item
	RelatedWorkItemID     *int       // For personal tasks: related work item
	StoryPoints           *float64   // Story points for velocity tracking
	EstimateMinutes       *int       // Time estimate in minutes (compared against logged worklog time)
	CustomFieldValuesJSON string     // JSON string of custom field values
	VirtualFieldDataJSON  string     // JSON string of request-type virtual values
	// CreatedAt / UpdatedAt override the default `time.Now()` timestamps. Used
	// by the Jira importer to preserve the original issue chronology so audit
	// views, reports, and "recent" filters reflect Jira's history rather than
	// import time. Both fall back to time.Now() when nil.
	CreatedAt *time.Time
	UpdatedAt *time.Time
	// SkipAssigneeTrigger suppresses the coding-agent assignee trigger for
	// bulk paths (e.g. the Jira importer) where pre-assigned items must not
	// each start an agent run.
	SkipAssigneeTrigger bool
	// SkipPublish suppresses live item-change publication for callers that
	// explicitly defer or replace post-commit publication.
	SkipPublish bool
	// SkipMandatoryTemplate preserves source content for reconciliation and
	// import paths. User-facing creation keeps template enforcement enabled.
	SkipMandatoryTemplate bool
	// AfterCreate extends the canonical creation transaction with source-owned
	// records that must commit atomically with the item and its milestones.
	AfterCreate ItemCreateTransactionHook
	// AfterRecorded appends historical subresources after the item-created fact in the same transaction.
	AfterRecorded               ItemCreateTransactionHook
	AllowInactiveImportAssignee bool
	// AllowUnparentedGenericSubtask permits the Jira importer's two-phase
	// insert-then-link flow to stage a level -1 item before its source parent
	// has been imported. No interactive or automation caller should set it.
	AllowUnparentedGenericSubtask bool
	// ValidatingUserID marks user-facing creation. CreateItem uses it to reject
	// assignees who cannot act in the workspace. PermService also rejects a
	// ProjectID / TimeProjectID the user may not view (returning ErrProjectNotFound,
	// indistinguishable from a non-existent project to avoid ID enumeration).
	// Internal callers such as imports leave it zero to preserve imported identity.
	ValidatingUserID int
	PermService      *PermissionService
	// MandatoryTemplateOut, when non-nil, is populated by CreateItem with the
	// mandatory work item template (WI-438) the resolved item type enforces, if
	// any — and whether its body was applied. Lets non-UI callers (v1 REST, the
	// ws CLI) echo the enforced structure even when they supplied their own
	// description. TemplateID == 0 after the call means the type enforces none.
	MandatoryTemplateOut *MandatoryTemplateInfo
	// PinnedItemNumber requests a specific workspace item number instead of the
	// MAX+1 allocator. The Jira importer uses it to preserve the numeric suffix of
	// a source key so commit/PR mentions keep resolving. A number already in use
	// or retired falls back to the next free number rather than failing.
	PinnedItemNumber *int
	// PinnedItemNumberResult, when non-nil alongside PinnedItemNumber, receives
	// the requested and assigned numbers so the caller can report a fallback.
	PinnedItemNumberResult *PinnedItemNumberOutcome
	// EventMetadata overrides inferred actor/source provenance for the canonical
	// item.created fact. Empty fields receive safe defaults.
	EventMetadata itemevents.Metadata
}

// PinnedItemNumberOutcome reports how a requested item number resolved so an
// importer can record that a source key was not preserved verbatim.
type PinnedItemNumberOutcome struct {
	Requested int
	Assigned  int
	FellBack  bool
}

// ItemCreateTransactionHook extends the item creation transaction.
type ItemCreateTransactionHook func(context.Context, database.Tx, int) error

// MandatoryTemplateInfo reports the mandatory template a resolved item type
// enforces at create time and whether CreateItem applied its body (only when
// the incoming description was empty, per the "fill only when empty" rule).
type MandatoryTemplateInfo struct {
	TemplateID int    `json:"template_id"`
	Name       string `json:"name"`
	Applied    bool   `json:"applied"`
}

// ErrProjectNotFound is returned by CreateItem when a supplied project_id /
// time_project_id either does not exist or is not accessible to the validating
// user. The two cases share one error so callers cannot enumerate project IDs.
var ErrProjectNotFound = errors.New("project not found")

// validateProjectAssignmentAccess ensures the validating user may attach the
// given project IDs. Existence is checked first (CanViewProject treats an
// unrestricted non-existent project as viewable), then access.
func validateProjectAssignmentAccess(db database.Database, perm *PermissionService, userID int, projectIDs ...*int) error {
	ts := NewTimePermissionService(db, perm)
	for _, pid := range projectIDs {
		if pid == nil || *pid <= 0 {
			continue
		}
		var exists bool
		if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM time_projects WHERE id = ?)", *pid).Scan(&exists); err != nil {
			return fmt.Errorf("failed to validate project: %w", err)
		}
		if !exists {
			return ErrProjectNotFound
		}
		hasAccess, err := ts.CanViewProject(userID, *pid)
		if err != nil {
			return fmt.Errorf("failed to check project access: %w", err)
		}
		if !hasAccess {
			return ErrProjectNotFound
		}
	}
	return nil
}

func resolveItemTypeForCreation(db database.Database, workspaceID int, itemTypeID *int) (*int, error) {
	if itemTypeID != nil {
		if *itemTypeID <= 0 {
			return nil, ErrInvalidItemType
		}
		var exists bool
		if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM item_types WHERE id = ?)", *itemTypeID).Scan(&exists); err != nil {
			return nil, fmt.Errorf("failed to check item type existence: %w", err)
		}
		if !exists {
			return nil, ErrInvalidItemType
		}

		allowed, err := IsItemTypeAllowedInWorkspace(db, workspaceID, *itemTypeID)
		if err != nil {
			return nil, fmt.Errorf("failed to check item type restriction: %w", err)
		}
		if !allowed {
			return nil, fmt.Errorf("item type is not allowed in this workspace")
		}
		return itemTypeID, nil
	}

	// Prefer the workspace config set's default item type, but only when it is
	// actually part of the set. A set with a NULL or stale default would
	// otherwise resolve to a type the workspace does not allow.
	var defaultItemTypeID int
	err := db.QueryRow(`
		SELECT cs.default_item_type_id FROM configuration_sets cs
		INNER JOIN workspace_configuration_sets wcs ON cs.id = wcs.configuration_set_id
		INNER JOIN configuration_set_item_types csit
			ON csit.configuration_set_id = cs.id AND csit.item_type_id = cs.default_item_type_id
		WHERE wcs.workspace_id = ? AND cs.default_item_type_id IS NOT NULL
		ORDER BY cs.is_default DESC
		LIMIT 1
	`, workspaceID).Scan(&defaultItemTypeID)
	if err != nil {
		// Fall back to the first item type the workspace's config set allows.
		err = db.QueryRow(`
			SELECT csit.item_type_id FROM configuration_set_item_types csit
			INNER JOIN workspace_configuration_sets wcs ON wcs.configuration_set_id = csit.configuration_set_id
			WHERE wcs.workspace_id = ?
			ORDER BY csit.item_type_id
			LIMIT 1
		`, workspaceID).Scan(&defaultItemTypeID)
	}
	if err != nil {
		// No config set restriction (or an unrestricted empty set): use the
		// global default item type.
		err = db.QueryRow("SELECT id FROM item_types WHERE is_default = true LIMIT 1").Scan(&defaultItemTypeID)
	}
	if err != nil || defaultItemTypeID == 0 {
		return nil, ErrMissingItemType
	}
	return &defaultItemTypeID, nil
}

// CreateItem creates a new item with proper transaction handling and number generation
// This centralizes the item creation logic used by normal creation, portal submissions, and copying
func CreateItem(db database.Database, params ItemCreationParams) (int64, error) {
	return CreateItemContext(context.Background(), db, params)
}

// CreateItemContext is CreateItem with cancellation propagated into item
// creation. Email intake uses it so a mailbox budget also bounds the write.
func CreateItemContext(ctx context.Context, db database.Database, params ItemCreationParams) (int64, error) {
	return createItem(ctx, db, params)
}

func createItem(ctx context.Context, db database.Database, params ItemCreationParams) (int64, error) {
	itemID, _, err := createItemWithSnapshot(ctx, db, params)
	return itemID, err
}

// createItemWithSnapshot creates an item and returns the snapshot the creation
// transaction recorded. Callers that need a row or an event after commit use
// the snapshot instead of a second, fallible joined read.
func createItemWithSnapshot(ctx context.Context, db database.Database, params ItemCreationParams) (int64, *models.Item, error) {
	creation, err := prepareItemCreation(ctx, db, params)
	if err != nil {
		return 0, nil, err
	}

	itemID, err := creation.insert()
	if err != nil {
		return 0, nil, err
	}
	creation.finish(itemID)
	return int64(itemID), creation.snapshot, nil
}

// GetInitialStatusForItemType determines the initial status for an item type in
// a workspace by resolving the workspace's effective configuration set and then
// the item type's workflow inside that set. Uses a two-tier override system:
// 1. First checks for a workflow override on the set's configuration_set_item_types row
// 2. Falls back to the configuration set's default workflow if no override exists
// The junction is authoritative: a type the set deliberately excludes (for
// example Initiative in the simplified default set) resolves to the set default
// rather than to another set's workflow. Returns the status name of the first
// status in the workflow (where from_status_id IS NULL). Returns an error if the
// workspace, configuration set, workflow, or initial status cannot be found.
func GetInitialStatusForItemType(db database.Database, workspaceID, itemTypeID int) (string, error) {
	// Resolve the effective set the same way ItemTypeRepository.ListForWorkspace
	// does (assigned set, else the global default), then the item type's override.
	workflowQuery := `
		WITH effective AS (
			SELECT COALESCE(wcs.configuration_set_id,
			         (SELECT id FROM configuration_sets WHERE is_default = true ORDER BY id LIMIT 1)) AS configuration_set_id
			FROM workspaces w
			LEFT JOIN workspace_configuration_sets wcs ON wcs.workspace_id = w.id
			WHERE w.id = ?
		)
		SELECT COALESCE(csit.workflow_id, cs.workflow_id) as workflow_id
		FROM effective e
		LEFT JOIN configuration_sets cs ON cs.id = e.configuration_set_id
		LEFT JOIN configuration_set_item_types csit
			ON csit.configuration_set_id = cs.id AND csit.item_type_id = ?
		LIMIT 1
	`

	var workflowID *int
	err := db.QueryRow(workflowQuery, workspaceID, itemTypeID).Scan(&workflowID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("no configuration set or workflow found for item type %d", itemTypeID)
	}
	if err != nil {
		return "", fmt.Errorf("failed to query workflow: %w", err)
	}
	if workflowID == nil {
		return "", fmt.Errorf("no workflow assigned for item type %d", itemTypeID)
	}

	// Now get the initial status from the workflow
	// The initial status is identified by from_status_id IS NULL (and not a
	// from-all row) in workflow_transitions
	statusQuery := `
		SELECT s.name
		FROM workflow_transitions wt
		JOIN statuses s ON wt.to_status_id = s.id
		WHERE wt.workflow_id = ?
		  AND wt.from_status_id IS NULL
		  AND wt.from_all_statuses = FALSE
		ORDER BY wt.display_order ASC
		LIMIT 1
	`

	var statusName string
	err = db.QueryRow(statusQuery, *workflowID).Scan(&statusName)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("no initial status found for workflow %d (workflow may not be configured)", *workflowID)
	}
	if err != nil {
		return "", fmt.Errorf("failed to query initial status: %w", err)
	}

	return statusName, nil
}
