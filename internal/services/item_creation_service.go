package services

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"windshift/internal/database"
	"windshift/internal/itemevents"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/validation"
)

// ItemCreatedEmitter receives the committed, fully hydrated item so every
// user-facing transport can trigger the same notification, automation, and
// webhook pipeline.
type ItemCreatedEmitter interface {
	EmitItemCreated(item *models.Item, actorUserID int, actorUsername ...string)
}

type contextualItemCreatedEmitter interface {
	EmitItemCreatedWithContext(item *models.Item, actorUserID int, actionContext ActionContext, actorUsername ...string)
}

// ItemCreateInput is the transport-neutral user-facing item-create payload.
type ItemCreateInput struct {
	WorkspaceID       int
	Title             string
	Description       string
	StatusID          *int
	PriorityID        *int
	ItemTypeID        *int
	DueDate           *time.Time
	StartDate         *time.Time
	EndDate           *time.Time
	IsTask            bool
	IterationID       *int
	ProjectID         *int
	InheritProject    bool
	TimeProjectID     *int
	AssigneeID        *int
	ReporterID        *int
	AfterRecorded     ItemCreateTransactionHook `json:"-"`
	TeamID            *int
	ParentID          *int
	RelatedWorkItemID *int
	StoryPoints       *float64
	EstimateMinutes   *int
	CustomFieldValues map[string]any
	MilestoneIDs      []int
	LabelIDs          []int
	// EventMetadata overrides the inferred actor/source provenance for the
	// canonical item.created fact. Import callers set it so durable consumers
	// and the SLA engine can recognize historical writes.
	EventMetadata itemevents.Metadata
	// SkipAssigneeTrigger suppresses the coding-agent assignee trigger for bulk
	// or import paths where a pre-assigned item must not start a run.
	SkipAssigneeTrigger bool
}

// ItemCreateResult contains the committed item and mandatory-template detail
// needed by transports that expose template enforcement metadata.
type ItemCreateResult struct {
	Item              *models.Item
	MandatoryTemplate MandatoryTemplateInfo
	// ID is the row created by the transaction. It is always set, even when the
	// post-commit detail read fails, so a caller can report and audit the stored
	// item instead of retrying and duplicating it.
	ID int64
	// MilestonesLoaded reports that Item came from the post-commit joined read,
	// which attaches milestones. A caller enriching the item can then skip the
	// duplicate milestone lookup; the snapshot fallback does not have them.
	MilestonesLoaded bool
}

// ItemCreationValidationError identifies validation performed before the
// low-level creation transaction. Handlers retain their own error envelopes.
type ItemCreationValidationError struct {
	Message string
}

func (e *ItemCreationValidationError) Error() string { return e.Message }

// ItemCreationService owns the shared user-facing item creation pipeline.
type ItemCreationService struct {
	db      database.Database
	perm    *PermissionService
	emitter ItemCreatedEmitter
}

func NewItemCreationService(db database.Database, perm *PermissionService) *ItemCreationService {
	return &ItemCreationService{db: db, perm: perm}
}

// EncodeCustomFieldValuesJSON validates and normalizes the supplied custom
// field values, then encodes them for ItemCreationParams.CustomFieldValuesJSON.
// Returns "" for a nil map so callers can skip the field entirely.
func EncodeCustomFieldValuesJSON(db database.Database, cfv map[string]any) (string, error) {
	if cfv == nil {
		return "", nil
	}
	if err := validation.ValidateAndNormalizeCustomFieldValues(db, cfv); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(cfv)
	if err != nil {
		return "", &ItemCreationValidationError{Message: "Invalid custom field values"}
	}
	return string(encoded), nil
}

func (s *ItemCreationService) SetEmitter(emitter ItemCreatedEmitter) {
	s.emitter = emitter
}

func (s *ItemCreationService) SetPermissionService(perm *PermissionService) {
	s.perm = perm
}

// resolveCreateItemType picks the item type for a create that omitted one. A
// child of a parent gets the next hierarchy level down (or the generic
// sub-task); a root gets the workspace's default type.
func resolveCreateItemType(db database.Database, workspaceID int, parentID *int) (*int, error) {
	if parentID != nil && *parentID != 0 {
		parent, err := repository.NewItemRepository(db).FindByID(*parentID)
		if errors.Is(err, repository.ErrNotFound) {
			// A missing parent is a client error, not a repository failure: the
			// create contract reports it as a parent_id validation error.
			return nil, &validation.ValidationError{Field: "parent_id", Message: "Parent item not found"}
		}
		if err != nil {
			return nil, err
		}
		return resolveChildItemType(db, parent, nil)
	}
	return resolveItemTypeForCreation(db, workspaceID, nil)
}

func (s *ItemCreationService) Create(actorUserID int, actorUsername string, input ItemCreateInput) (*ItemCreateResult, error) {
	return s.create(actorUserID, actorUsername, input, nil)
}

// CreateImported runs the same validation pipeline as Create but records the
// item as a historical import: the canonical fact carries import provenance,
// live notifications/webhooks/automation are suppressed, and no coding-agent
// assignee run starts.
func (s *ItemCreationService) CreateImported(actorUserID int, actorUsername string, input ItemCreateInput, sourceRef string) (*ItemCreateResult, error) {
	input.EventMetadata = mergeItemEventMetadata(input.EventMetadata, itemevents.Import(sourceRef))
	input.SkipAssigneeTrigger = true
	return s.create(actorUserID, actorUsername, input, nil)
}

// CreateWithContext runs the standard creation pipeline while preserving the
// automation chain that caused the mutation.
func (s *ItemCreationService) CreateWithContext(
	actorUserID int,
	actorUsername string,
	input ItemCreateInput,
	actionContext ActionContext,
) (*ItemCreateResult, error) {
	return s.create(actorUserID, actorUsername, input, &actionContext)
}

func (s *ItemCreationService) create(
	actorUserID int,
	actorUsername string,
	input ItemCreateInput,
	actionContext *ActionContext,
) (*ItemCreateResult, error) {
	var err error
	input.Title, err = validation.NormalizeTitle(input.Title)
	if err != nil {
		return nil, err
	}
	if err := validation.ValidateMarkdownSource("description", input.Description, validation.MarkdownMaxBytes, false); err != nil {
		return nil, err
	}

	// Resolve an omitted item type before validation. CreateItem resolves it
	// later, but the parent-hierarchy check runs here and needs the real type;
	// without this, an omitted type skipped the adjacent-level rule and the
	// workspace default top-level type was parented under anything.
	if input.ItemTypeID == nil {
		resolved, err := resolveCreateItemType(s.db, input.WorkspaceID, input.ParentID)
		if err != nil {
			return nil, err
		}
		input.ItemTypeID = resolved
	}

	validationResult := ValidateItemCreation(s.db, ItemValidationParams{
		WorkspaceID:       input.WorkspaceID,
		Title:             input.Title,
		ItemTypeID:        input.ItemTypeID,
		ParentID:          input.ParentID,
		RelatedWorkItemID: input.RelatedWorkItemID,
		UserID:            actorUserID,
		PermService:       s.perm,
	})
	if !validationResult.Valid {
		return nil, &ItemCreationValidationError{Message: validationResult.Error}
	}

	if input.ParentID != nil && *input.ParentID == 0 {
		input.ParentID = nil
	}
	if input.ProjectID == nil && !input.InheritProject && input.ParentID != nil {
		input.InheritProject = true
	}

	customFieldValuesJSON, err := EncodeCustomFieldValuesJSON(s.db, input.CustomFieldValues)
	if err != nil {
		return nil, err
	}

	var mandatoryTemplate MandatoryTemplateInfo
	metadata := mergeItemEventMetadata(input.EventMetadata, itemEventMetadata(actorUserID, "application", actionContext))
	itemID, snapshot, err := createItemWithSnapshot(context.Background(), s.db, ItemCreationParams{
		WorkspaceID:                 input.WorkspaceID,
		WorkspaceKey:                validationResult.WorkspaceKey,
		ItemTypeValidated:           true,
		Title:                       input.Title,
		Description:                 input.Description,
		StatusID:                    input.StatusID,
		PriorityID:                  input.PriorityID,
		ItemTypeID:                  input.ItemTypeID,
		IsTask:                      input.IsTask,
		ParentID:                    input.ParentID,
		MilestoneIDs:                input.MilestoneIDs,
		LabelIDs:                    input.LabelIDs,
		IterationID:                 input.IterationID,
		ProjectID:                   input.ProjectID,
		InheritProject:              input.InheritProject,
		TimeProjectID:               input.TimeProjectID,
		AssigneeID:                  input.AssigneeID,
		ReporterID:                  input.ReporterID,
		AfterRecorded:               input.AfterRecorded,
		AllowInactiveImportAssignee: itemevents.IsImportOrigin(metadata.ActorKind, metadata.SourceKind),
		TeamID:                      input.TeamID,
		CreatorID:                   &actorUserID,
		DueDate:                     input.DueDate,
		StartDate:                   input.StartDate,
		EndDate:                     input.EndDate,
		RelatedWorkItemID:           input.RelatedWorkItemID,
		StoryPoints:                 input.StoryPoints,
		EstimateMinutes:             input.EstimateMinutes,
		CustomFieldValuesJSON:       customFieldValuesJSON,
		ValidatingUserID:            actorUserID,
		PermService:                 s.perm,
		MandatoryTemplateOut:        &mandatoryTemplate,
		EventMetadata:               metadata,
		SkipAssigneeTrigger:         input.SkipAssigneeTrigger,
	})
	if err != nil {
		return nil, err
	}

	// The transaction's ID and snapshot are the create result. The joined read
	// only decorates the response, so a failure must not turn a committed create
	// into an error a caller would retry or leave callers without a row.
	result := &ItemCreateResult{ID: itemID, Item: snapshot, MandatoryTemplate: mandatoryTemplate}
	item, err := repository.NewItemRepository(s.db).FindByIDWithDetails(int(itemID))
	if err != nil {
		slog.Error("load created item after commit", slog.Int64("item_id", itemID), slog.Any("error", err))
	} else {
		result.Item = item
		result.MilestonesLoaded = true
	}
	// Imported facts are historical: skip the live notification/webhook/automation
	// pipeline even though validation and persistence used the canonical path.
	if !itemevents.IsImportOrigin(metadata.ActorKind, metadata.SourceKind) {
		if contextual, ok := s.emitter.(contextualItemCreatedEmitter); ok && actionContext != nil {
			contextual.EmitItemCreatedWithContext(result.Item, actorUserID, *actionContext, actorUsername)
		} else if s.emitter != nil {
			s.emitter.EmitItemCreated(result.Item, actorUserID, actorUsername)
		}
	}
	return result, nil
}
