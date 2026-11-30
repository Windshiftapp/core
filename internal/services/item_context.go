package services

import (
	"windshift/internal/database"
	"windshift/internal/models"
	"windshift/internal/repository"
)

// BuildItemContextFromItem builds a map of item fields for condition
// evaluation from an item the caller already loaded. currentStatusID overrides
// the stored status for callers that resolve a fallback (for example a personal
// item without a status); nil omits the key.
func BuildItemContextFromItem(item *models.Item, currentStatusID *int) map[string]any {
	ctx := map[string]any{
		"id":           item.ID,
		"workspace_id": item.WorkspaceID,
	}
	if currentStatusID != nil {
		ctx["status_id"] = *currentStatusID
	}
	if item.ItemTypeID != nil {
		ctx["item_type_id"] = *item.ItemTypeID
	}
	if item.CreatorID != nil {
		ctx["creator_id"] = *item.CreatorID
	}
	if item.AssigneeID != nil {
		ctx["assignee_id"] = *item.AssigneeID
	}
	if item.Title != "" {
		ctx["title"] = item.Title
	}
	if len(item.CustomFieldValues) > 0 {
		ctx["custom_fields"] = item.CustomFieldValues
	}
	return ctx
}

// BuildItemContextFromIDs builds item context from pointer IDs, avoiding SQL
// null types at handler call sites.
func BuildItemContextFromIDs(db database.Database, itemID, workspaceID int, currentStatusID, itemTypeID *int) map[string]any {
	ctx := map[string]any{
		"id":           itemID,
		"workspace_id": workspaceID,
	}
	if currentStatusID != nil {
		ctx["status_id"] = *currentStatusID
	}
	if itemTypeID != nil {
		ctx["item_type_id"] = *itemTypeID
	}

	if item, err := repository.NewItemRepository(db).FindByID(itemID); err == nil {
		if item.CreatorID != nil {
			ctx["creator_id"] = *item.CreatorID
		}
		if item.AssigneeID != nil {
			ctx["assignee_id"] = *item.AssigneeID
		}
		if item.Title != "" {
			ctx["title"] = item.Title
		}
		if len(item.CustomFieldValues) > 0 {
			ctx["custom_fields"] = item.CustomFieldValues
		}
	}

	return ctx
}
