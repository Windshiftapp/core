package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"windshift/internal/database"
	"windshift/internal/itemevents"
	"windshift/internal/models"
)

type ItemLinkService struct {
	db database.Database

	perm          WorkspacePermissionChecker
	pagePerm      PagePermissionChecker
	assetPerm     AssetPermissionChecker
	notifications ItemLinkNotificationEmitter
	actions       ItemLinkActionEmitter
}

func NewItemLinkService(db database.Database) *ItemLinkService {
	return &ItemLinkService{db: db}
}

type CreateItemLinkParams struct {
	LinkTypeID    int
	SourceType    string
	SourceID      int
	TargetType    string
	TargetID      int
	CreatedBy     *int
	CustomFieldID *int
}

type itemLinkQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	QueryRowWrite(query string, args ...any) *sql.Row
}

var ErrInvalidLinkTypeForEntities = errors.New("link type does not allow these entity types")

func (s *ItemLinkService) CreateLink(params CreateItemLinkParams) (int64, error) {
	return createItemLink(s.db, params)
}

func (s *ItemLinkService) CreateLinkWithMetadata(params CreateItemLinkParams, metadata itemevents.Metadata) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := createItemLink(tx, params)
	if err != nil || id == 0 {
		return id, err
	}
	link := models.ItemLink{
		ID: int(id), LinkTypeID: params.LinkTypeID,
		SourceType: params.SourceType, SourceID: params.SourceID,
		TargetType: params.TargetType, TargetID: params.TargetID,
		CreatedBy: params.CreatedBy, CustomFieldID: params.CustomFieldID,
	}
	if _, err := itemevents.NewRecorder(s.db).LinkChanged(context.Background(), tx, itemevents.Linked, link, metadata); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func createItemLink(db itemLinkQuerier, params CreateItemLinkParams) (int64, error) {
	var (
		active             bool
		allowedEntityTypes sql.NullString
	)
	err := db.QueryRow(
		"SELECT active, allowed_entity_types FROM link_types WHERE id = ?",
		params.LinkTypeID,
	).Scan(&active, &allowedEntityTypes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("link type %d not found", params.LinkTypeID)
	}
	if err != nil {
		return 0, fmt.Errorf("failed to check link type: %w", err)
	}
	if !active {
		return 0, fmt.Errorf("link type %d is not active", params.LinkTypeID)
	}

	if allowedEntityTypes.Valid && allowedEntityTypes.String != "" {
		var allowed []string
		if err := json.Unmarshal([]byte(allowedEntityTypes.String), &allowed); err != nil {
			return 0, fmt.Errorf("invalid allowed_entity_types on link type %d: %w", params.LinkTypeID, err)
		}
		if len(allowed) > 0 {
			budget := make(map[string]int, len(allowed))
			for _, t := range allowed {
				budget[t]++
			}
			need := map[string]int{params.SourceType: 1}
			need[params.TargetType]++
			for t, n := range need {
				if budget[t] < n {
					return 0, ErrInvalidLinkTypeForEntities
				}
			}
		}
	}

	var linkID int64
	err = db.QueryRowWrite(`
		INSERT INTO item_links (link_type_id, source_type, source_id, target_type, target_id, created_by, custom_field_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT DO NOTHING
		RETURNING id
	`, params.LinkTypeID, params.SourceType, params.SourceID, params.TargetType, params.TargetID, params.CreatedBy, params.CustomFieldID).Scan(&linkID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to create item link: %w", err)
	}

	return linkID, nil
}
