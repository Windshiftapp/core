package services

import (
	"context"

	"windshift/internal/models"
	"windshift/internal/repository"
)

// SCMItemLinkService serves stored item source-control links to API clients.
// It reads committed state only: it never builds an SCM provider, refreshes
// OAuth credentials, or writes links.
type SCMItemLinkService struct {
	items *ItemApplicationService
	links *repository.SCMWorkspaceRepository
}

func NewSCMItemLinkService(items *ItemApplicationService, links *repository.SCMWorkspaceRepository) *SCMItemLinkService {
	return &SCMItemLinkService{items: items, links: links}
}

// ListForItem returns the stored links after resolving the item under the
// canonical item-read visibility contract. Missing and hidden items return
// repository.ErrNotFound. Links are limited to repositories in the item's
// current workspace; workspace moves clear item SCM links, and the filter
// keeps any stale row from reaching destination-workspace readers.
func (s *SCMItemLinkService) ListForItem(ctx context.Context, userID int, reference ItemReference) ([]models.ItemSCMLink, error) {
	itemID, workspaceID, err := s.items.VisibleItem(ctx, userID, reference)
	if err != nil {
		return nil, err
	}
	return s.links.ListItemSCMLinks(ctx, itemID, workspaceID)
}
