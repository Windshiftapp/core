package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"windshift/internal/constants"
	"windshift/internal/database"
	"windshift/internal/itemevents"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/validation"
)

type itemCreation struct {
	ctx        context.Context
	db         database.Database
	params     ItemCreationParams
	now        time.Time
	createdAt  time.Time
	updatedAt  time.Time
	statusID   *int
	priorityID *int
	// eventMetadata is the merged provenance recorded with the creation fact.
	// finish() consults it so import-origin writes never start an agent run.
	eventMetadata itemevents.Metadata
	// snapshot is the row the creation transaction recorded. It is a guaranteed
	// creation result for callers that need a row or an event after commit,
	// independent of a later joined read.
	snapshot *models.Item
}

func prepareItemCreation(ctx context.Context, db database.Database, params ItemCreationParams) (*itemCreation, error) {
	if ctx == nil {
		return nil, fmt.Errorf("item creation requires a context")
	}
	if params.StoryPoints != nil && *params.StoryPoints < 0 {
		return nil, &validation.ValidationError{Field: "story_points", Message: "Story points cannot be negative"}
	}
	if params.EstimateMinutes != nil && *params.EstimateMinutes < 0 {
		return nil, &validation.ValidationError{Field: "estimate_minutes", Message: "Estimate cannot be negative"}
	}

	creation := &itemCreation{ctx: ctx, db: db, params: params}
	if err := creation.validateAssignments(); err != nil {
		return nil, err
	}
	if err := creation.resolveItemType(); err != nil {
		return nil, err
	}
	if err := creation.applyMandatoryTemplate(); err != nil {
		return nil, err
	}
	creation.resolveTimestamps()
	if err := creation.resolveStatus(); err != nil {
		return nil, err
	}
	if err := validation.ValidateTaskState(db, creation.params.WorkspaceID, creation.params.ValidatingUserID, creation.params.IsTask, creation.statusID); err != nil {
		return nil, err
	}
	if err := creation.resolvePriority(); err != nil {
		return nil, err
	}
	return creation, nil
}

func (c *itemCreation) validateAssignments() error {
	params := c.params
	if err := validation.ValidatePlanningAssignments(c.db, params.WorkspaceID, params.MilestoneIDs, params.IterationID); err != nil {
		return err
	}
	labels := repository.NewLabelRepository(c.db)
	for _, labelID := range params.LabelIDs {
		if _, err := labels.GetByID(labelID); errors.Is(err, repository.ErrNotFound) {
			return &validation.ValidationError{Field: "label_ids", Message: fmt.Sprintf("Label %d not found", labelID)}
		} else if err != nil {
			return fmt.Errorf("validate label %d: %w", labelID, err)
		}
	}
	if params.TeamID != nil {
		team, err := repository.NewTeamRepository(c.db).GetByID(*params.TeamID)
		if errors.Is(err, repository.ErrNotFound) {
			return &validation.ValidationError{Field: "team_id", Message: "Team not found"}
		} else if err != nil {
			return fmt.Errorf("validate team %d: %w", *params.TeamID, err)
		}
		if !team.IsActive {
			return &validation.ValidationError{Field: "team_id", Message: "Team is inactive"}
		}
	}
	if params.ValidatingUserID > 0 && params.AssigneeID != nil {
		actionable, err := c.assigneeCanAct()
		if err != nil {
			return fmt.Errorf("failed to validate assignee: %w", err)
		}
		if !actionable {
			return &validation.ValidationError{Field: "assignee_id", Message: "Assignee user not found"}
		}
	}
	if params.ValidatingUserID > 0 && params.PermService != nil {
		return validateProjectAssignmentAccess(
			c.db,
			params.PermService,
			params.ValidatingUserID,
			params.ProjectID,
			params.TimeProjectID,
		)
	}
	return nil
}

func (c *itemCreation) assigneeCanAct() (bool, error) {
	params := c.params
	// Historical attribution to a disabled account grants no access. Active
	// assignees still pass the usual workspace check.
	if params.AllowInactiveImportAssignee && itemevents.IsImportOrigin(params.EventMetadata.ActorKind, params.EventMetadata.SourceKind) {
		user, err := repository.NewUserRepository(c.db).GetByID(*params.AssigneeID)
		if err != nil {
			return false, err
		}
		if !user.IsActive {
			return true, nil
		}
	}
	if params.PermService != nil {
		return NewWorkspaceUserResolver(c.db, params.PermService).CanActInWorkspace(*params.AssigneeID, params.WorkspaceID)
	}
	return repository.NewUserRepository(c.db).ActiveExists(*params.AssigneeID)
}

func (c *itemCreation) resolveItemType() error {
	itemTypeID, err := resolveItemTypeForCreation(c.db, c.params.WorkspaceID, c.params.ItemTypeID)
	if err != nil {
		return err
	}
	c.params.ItemTypeID = itemTypeID
	// ValidateItemCreation already checked this boundary for validated callers.
	// Keep the check for low-level callers and for the import allowance that the
	// shared validation does not model.
	if c.params.ItemTypeValidated && !c.params.AllowUnparentedGenericSubtask {
		return nil
	}
	return validation.ValidateGenericSubtaskBoundary(
		c.db,
		*itemTypeID,
		c.params.ParentID,
		c.params.AllowUnparentedGenericSubtask,
	)
}

func (c *itemCreation) applyMandatoryTemplate() error {
	params := &c.params
	if params.SkipMandatoryTemplate {
		return nil
	}
	mandatory, err := repository.NewTemplateRepository(c.db).GetMandatoryForType(params.WorkspaceID, *params.ItemTypeID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to resolve mandatory template: %w", err)
	}

	applied := false
	if strings.TrimSpace(params.Description) == "" {
		params.Description = mandatory.DescriptionBody
		applied = true
	}
	if params.MandatoryTemplateOut != nil {
		*params.MandatoryTemplateOut = MandatoryTemplateInfo{
			TemplateID: mandatory.ID,
			Name:       mandatory.Name,
			Applied:    applied,
		}
	}
	return nil
}

func (c *itemCreation) resolveTimestamps() {
	c.now = time.Now()
	c.createdAt = c.now
	if c.params.CreatedAt != nil {
		c.createdAt = *c.params.CreatedAt
	}
	c.updatedAt = c.now
	if c.params.UpdatedAt != nil {
		c.updatedAt = *c.params.UpdatedAt
	}
}

func (c *itemCreation) resolveStatus() error {
	params := c.params
	workflowService := NewWorkflowService(c.db)
	if params.StatusID != nil {
		if params.ValidatingUserID > 0 {
			if err := workflowService.ValidateCreateStatusOverride(c.ctx, params.WorkspaceID, params.ItemTypeID, *params.StatusID); err != nil {
				return err
			}
		}
		c.statusID = params.StatusID
	} else if params.Status != "" {
		c.statusID = mapTextStatusToID(params.Status)
	}
	if c.statusID == nil {
		c.statusID, _ = workflowService.GetInitialStatusIDCached(params.WorkspaceID, params.ItemTypeID)
	}
	if c.statusID != nil {
		return nil
	}

	isPersonal, err := repository.IsPersonalWorkspace(c.db, params.WorkspaceID)
	if err != nil {
		return fmt.Errorf("resolve personal workspace status: %w", err)
	}
	if isPersonal {
		c.statusID = intPtr(constants.StatusIDOpen)
	}
	return nil
}

func (c *itemCreation) resolvePriority() error {
	params := c.params
	if params.PriorityID != nil {
		c.priorityID = params.PriorityID
	} else if params.Priority != "" {
		resolved, err := resolvePriorityIDByName(c.db, params.Priority)
		if err != nil {
			return err
		}
		c.priorityID = resolved
	}
	if c.priorityID == nil {
		c.priorityID = c.defaultPriorityID()
	}
	if c.priorityID == nil {
		return nil
	}

	allowed, err := validation.IsPriorityAllowedInWorkspace(c.db, params.WorkspaceID, *c.priorityID)
	if err != nil {
		return fmt.Errorf("failed to validate workspace priority: %w", err)
	}
	if !allowed {
		return &validation.ValidationError{Field: "priority_id", Message: "Priority is not allowed in this workspace"}
	}
	return nil
}

func (c *itemCreation) defaultPriorityID() *int {
	var priorityID int
	err := c.db.QueryRow(`
		SELECT p.id FROM priorities p
		INNER JOIN configuration_set_priorities csp ON p.id = csp.priority_id
		INNER JOIN workspace_configuration_sets wcs ON csp.configuration_set_id = wcs.configuration_set_id
		WHERE wcs.workspace_id = ?
		ORDER BY p.is_default DESC, p.sort_order, p.id
		LIMIT 1
	`, c.params.WorkspaceID).Scan(&priorityID)
	if err != nil {
		err = c.db.QueryRow("SELECT id FROM priorities WHERE is_default = true LIMIT 1").Scan(&priorityID)
	}
	if err != nil {
		return nil
	}
	return &priorityID
}

func (c *itemCreation) insert() (int, error) {
	return repository.WithItemCreateTransaction(c.ctx, c.db, func(tx database.Tx) (int, error) {
		fracIndex, err := repository.GenerateFracIndexForNewItem(tx, c.db.GetDriverName())
		if err != nil {
			return 0, fmt.Errorf("failed to generate frac_index: %w", err)
		}
		itemNumber, err := c.resolveItemNumber(tx)
		if err != nil {
			return 0, err
		}
		itemID, err := c.insertRow(tx, itemNumber, fracIndex)
		if err != nil {
			return 0, err
		}
		if err := c.extendTransaction(tx, itemID); err != nil {
			return 0, err
		}
		if err := c.recordCreation(tx, itemID, itemNumber); err != nil {
			return 0, err
		}
		if c.params.AfterRecorded != nil {
			if err := c.params.AfterRecorded(c.ctx, tx, itemID); err != nil {
				return 0, err
			}
		}
		return itemID, nil
	})
}

// resolveItemNumber honors a pinned number while it is free and otherwise
// falls back to the MAX+1 allocator. The availability check runs inside the
// creation transaction, so a concurrent create that takes the same number
// pushes the retry onto the fallback path instead of failing the import.
func (c *itemCreation) resolveItemNumber(tx database.Tx) (int, error) {
	repo := repository.NewItemRepository(c.db)
	if c.params.PinnedItemNumber == nil {
		number, err := repo.GetNextWorkspaceItemNumber(tx, c.params.WorkspaceID)
		if err != nil {
			return 0, fmt.Errorf("failed to generate workspace item number: %w", err)
		}
		return number, nil
	}

	requested := *c.params.PinnedItemNumber
	taken, err := repo.IsWorkspaceItemNumberTaken(tx, c.params.WorkspaceID, requested)
	if err != nil {
		return 0, fmt.Errorf("failed to check pinned workspace item number: %w", err)
	}
	if !taken {
		c.recordPinnedItemNumber(requested, requested, false)
		return requested, nil
	}

	number, err := repo.GetNextWorkspaceItemNumber(tx, c.params.WorkspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to allocate fallback workspace item number: %w", err)
	}
	c.recordPinnedItemNumber(requested, number, true)
	return number, nil
}

func (c *itemCreation) recordPinnedItemNumber(requested, assigned int, fellBack bool) {
	if c.params.PinnedItemNumberResult == nil {
		return
	}
	*c.params.PinnedItemNumberResult = PinnedItemNumberOutcome{
		Requested: requested,
		Assigned:  assigned,
		FellBack:  fellBack,
	}
}

func (c *itemCreation) insertRow(tx database.Tx, itemNumber int, fracIndex string) (int, error) {
	item, err := c.eventItem(0, itemNumber)
	if err != nil {
		return 0, err
	}
	item.FracIndex = &fracIndex
	return repository.NewItemRepository(c.db).Create(tx, item)
}

func (c *itemCreation) extendTransaction(tx database.Tx, itemID int) error {
	if len(c.params.MilestoneIDs) > 0 {
		if err := repository.NewMilestoneAttachRepository(c.db).ReplaceItemMilestonesTx(c.ctx, tx, itemID, c.params.MilestoneIDs); err != nil {
			return err
		}
	}
	if len(c.params.LabelIDs) > 0 {
		if err := repository.NewLabelRepository(c.db).ReplaceItemLabelsTx(c.ctx, tx, itemID, c.params.LabelIDs); err != nil {
			return err
		}
	}
	if c.params.AfterCreate != nil {
		return c.params.AfterCreate(c.ctx, tx, itemID)
	}
	return nil
}

func (c *itemCreation) recordCreation(tx database.Tx, itemID, itemNumber int) error {
	item, err := c.eventItem(itemID, itemNumber)
	if err != nil {
		return err
	}
	c.snapshot = item
	metadata := itemCreateEventMetadata(c.params, c.createdAt)
	c.eventMetadata = metadata
	creatorUserID := 0
	if c.params.CreatorID != nil {
		creatorUserID = *c.params.CreatorID
	}
	if err := RecordItemCreationHistory(c.db, tx, item, creatorUserID, c.params.CreatorPortalCustomerID, metadata); err != nil {
		return fmt.Errorf("record item creation history: %w", err)
	}
	if err := RecordItemCreationMilestonesHistory(c.db, tx, itemID, c.params.MilestoneIDs, creatorUserID, c.params.CreatorPortalCustomerID, metadata); err != nil {
		return fmt.Errorf("record item creation milestones history: %w", err)
	}
	_, err = itemevents.NewRecorder(c.db).Created(c.ctx, tx, item, c.params.MilestoneIDs, metadata)
	return err
}

func (c *itemCreation) eventItem(itemID, itemNumber int) (*models.Item, error) {
	customFields, err := decodeItemEventFields(c.params.CustomFieldValuesJSON, "custom fields")
	if err != nil {
		return nil, err
	}
	virtualFields, err := decodeItemEventFields(c.params.VirtualFieldDataJSON, "virtual fields")
	if err != nil {
		return nil, err
	}
	p := c.params
	return &models.Item{
		ID: itemID, WorkspaceID: p.WorkspaceID, WorkspaceKey: p.WorkspaceKey, WorkspaceItemNumber: itemNumber,
		ItemTypeID: p.ItemTypeID, Title: p.Title, Description: p.Description,
		StatusID: c.statusID, PriorityID: c.priorityID, IsTask: p.IsTask,
		AssigneeID: p.AssigneeID, TeamID: p.TeamID, ReporterID: p.ReporterID, CreatorID: p.CreatorID,
		CreatorPortalCustomerID: p.CreatorPortalCustomerID, ChannelID: p.ChannelID,
		ContactEmail: p.ContactEmail, ContactName: p.ContactName,
		RequestTypeID: p.RequestTypeID, IntakeID: p.IntakeID, PortalOrgShared: p.PortalOrgShared,
		ParentID: p.ParentID, IterationID: p.IterationID,
		ProjectID: p.ProjectID, InheritProject: p.InheritProject, TimeProjectID: p.TimeProjectID,
		RelatedWorkItemID: p.RelatedWorkItemID, DueDate: p.DueDate, StartDate: p.StartDate,
		EndDate: p.EndDate, StoryPoints: p.StoryPoints, EstimateMinutes: p.EstimateMinutes,
		CustomFieldValues: customFields, VirtualFieldData: virtualFields,
		CreatedAt: c.createdAt, UpdatedAt: c.updatedAt,
	}, nil
}

func decodeItemEventFields(raw, name string) (map[string]any, error) {
	if raw == "" {
		return nil, nil
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return nil, fmt.Errorf("decode item event %s: %w", name, err)
	}
	return fields, nil
}

func (c *itemCreation) finish(itemID int) {
	p := c.params
	maybeRecordPortalThreadAnchor(c.db, int64(itemID), p.ChannelID, p.CreatorPortalCustomerID, p.Title)
	// A bulk import of pre-assigned items must not start one agent run per row.
	// The import marker on the creation fact is authoritative, so a caller that
	// forgets SkipAssigneeTrigger is still safe.
	if !p.SkipAssigneeTrigger && p.AssigneeID != nil &&
		!itemevents.IsImportOrigin(c.eventMetadata.ActorKind, c.eventMetadata.SourceKind) {
		triggeredBy := p.ValidatingUserID
		if triggeredBy == 0 && p.CreatorID != nil {
			triggeredBy = *p.CreatorID
		}
		maybeTriggerAssigneeRun(p.WorkspaceID, itemID, nil, p.AssigneeID, triggeredBy)
	}
	repository.InvalidateItemListCountCache(c.db, p.WorkspaceID)
	if p.SkipPublish {
		return
	}
	PublishItemChange(itemID)
	PublishWorkspaceChange(p.WorkspaceID)
	if p.ParentID != nil {
		PublishItemChange(*p.ParentID)
	}
}
