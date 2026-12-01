package v2

import (
	"context"
	"net/http"
	"time"

	"windshift/internal/models"
	"windshift/internal/scm"
	"windshift/internal/services"
)

// scmItemLinkApplication is the read-only application surface for item SCM
// links. The concrete service reads stored rows only; it never constructs a
// provider or refreshes credentials.
type scmItemLinkApplication interface {
	ListForItem(ctx context.Context, userID int, reference services.ItemReference) ([]models.ItemSCMLink, error)
}

// scmItemLinkDTO is the allowlisted response projection. Provider
// credentials cannot enter it, and stored URLs pass through the shared SCM
// URL policy before they are echoed.
type scmItemLinkDTO struct {
	ID                    int                    `json:"id"`
	ItemID                int                    `json:"item_id"`
	WorkspaceRepositoryID int                    `json:"workspace_repository_id"`
	LinkType              models.SCMLinkType     `json:"link_type"`
	ExternalID            string                 `json:"external_id"`
	ExternalURL           string                 `json:"external_url,omitempty"`
	Title                 string                 `json:"title,omitempty"`
	State                 models.SCMLinkState    `json:"state,omitempty"`
	AuthorExternalID      string                 `json:"author_external_id,omitempty"`
	AuthorName            string                 `json:"author_name,omitempty"`
	DetectionSource       string                 `json:"detection_source,omitempty"`
	RepositoryName        string                 `json:"repository_name,omitempty"`
	RepositoryURL         string                 `json:"repository_url,omitempty"`
	ProviderType          models.SCMProviderType `json:"provider_type,omitempty"`
	CreatedAt             time.Time              `json:"created_at"`
	UpdatedAt             time.Time              `json:"updated_at"`
}

func registerSCMLinkRoutes(builder *routeBuilder, links scmItemLinkApplication) {
	builder.Read("/items/{item_id}/scm-links", AuthAuthenticated, []string{"items:read"}, listItemSCMLinks(links))
}

func listItemSCMLinks(links scmItemLinkApplication) readOperation[[]scmItemLinkDTO] {
	return func(r *http.Request) ([]scmItemLinkDTO, error) {
		user, err := principal(r)
		if err != nil {
			return nil, err
		}
		reference, err := parseItemReference(r.PathValue("item_id"))
		if err != nil {
			return nil, err
		}
		result, err := links.ListForItem(r.Context(), user.ID, services.ItemReference{
			ID:           reference.ID,
			WorkspaceKey: reference.WorkspaceKey,
			ItemNumber:   reference.ItemNumber,
		})
		if err != nil {
			return nil, itemError(err)
		}
		return scmItemLinkDTOs(result), nil
	}
}

func scmItemLinkDTOs(links []models.ItemSCMLink) []scmItemLinkDTO {
	result := make([]scmItemLinkDTO, 0, len(links))
	for _, link := range links {
		result = append(result, scmItemLinkDTO{
			ID:                    link.ID,
			ItemID:                link.ItemID,
			WorkspaceRepositoryID: link.WorkspaceRepositoryID,
			LinkType:              link.LinkType,
			ExternalID:            link.ExternalID,
			ExternalURL:           scm.SanitizeLinkURL(link.ExternalURL),
			Title:                 link.Title,
			State:                 link.State,
			AuthorExternalID:      link.AuthorExternalID,
			AuthorName:            link.AuthorName,
			DetectionSource:       link.DetectionSource,
			RepositoryName:        link.RepositoryName,
			RepositoryURL:         scm.SanitizeLinkURL(link.RepositoryURL),
			ProviderType:          link.ProviderType,
			CreatedAt:             link.CreatedAt,
			UpdatedAt:             link.UpdatedAt,
		})
	}
	return result
}
