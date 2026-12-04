package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"windshift/internal/database"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/sanitize"
	"windshift/internal/scm"
	"windshift/internal/scmhooks"
	"windshift/internal/services"
	"windshift/internal/sso"
	"windshift/internal/utils"
)

// SCMItemLinksHandler handles item SCM link endpoints
type SCMItemLinksHandler struct {
	db                database.Database
	encryption        *sso.SecretEncryption
	syncService       *scm.SyncService
	webhookRepo       *repository.SCMWebhookRepository
	credResolver      *scm.CredentialResolver
	permissionService *services.PermissionService
	baseURL           string
	issueReconciler   *scmhooks.IssueReconciler
	issueSyncService  *scm.IssueSyncService
}

// Errors returned when a managed webhook cannot be provisioned.
var (
	// ErrManagedWebhookUnsupported marks providers whose hooks stay manual.
	ErrManagedWebhookUnsupported = errors.New("connection cannot manage repository webhooks")
	// ErrWebhookCallbackUnavailable marks a deployment without a public URL.
	ErrWebhookCallbackUnavailable = errors.New("no public callback URL is configured (BASE_URL)")
)

// getItemURL constructs the URL to an item based on the request context
func getItemURL(r *http.Request, workspaceID, itemID int) string {
	scheme := "https"
	if r.TLS == nil {
		if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
			scheme = proto
		} else {
			scheme = "http"
		}
	}
	host := r.Host
	if fwdHost := r.Header.Get("X-Forwarded-Host"); fwdHost != "" {
		host = fwdHost
	}
	return fmt.Sprintf("%s://%s%s/workspaces/%d/items/%d", scheme, host, requestContextPrefix(r), workspaceID, itemID)
}

// ItemSCMLinkResponse represents an SCM link for API responses
type ItemSCMLinkResponse struct {
	ID                    int       `json:"id"`
	ItemID                int       `json:"item_id"`
	WorkspaceRepositoryID int       `json:"workspace_repository_id"`
	LinkType              string    `json:"link_type"`
	ExternalID            string    `json:"external_id"`
	ExternalURL           string    `json:"external_url,omitempty"`
	Title                 string    `json:"title,omitempty"`
	State                 string    `json:"state,omitempty"`
	AuthorExternalID      string    `json:"author_external_id,omitempty"`
	AuthorName            string    `json:"author_name,omitempty"`
	DetectionSource       string    `json:"detection_source,omitempty"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
	// Joined fields
	RepositoryName string `json:"repository_name,omitempty"`
	RepositoryURL  string `json:"repository_url,omitempty"`
	ProviderType   string `json:"provider_type,omitempty"`
	AuthMethod     string `json:"auth_method,omitempty"`
}

// CreateItemSCMLinkRequest represents a request to create an SCM link
type CreateItemSCMLinkRequest struct {
	WorkspaceRepositoryID int    `json:"workspace_repository_id"`
	LinkType              string `json:"link_type"`
	ExternalID            string `json:"external_id"`
	ExternalURL           string `json:"external_url,omitempty"`
	Title                 string `json:"title,omitempty"`
	State                 string `json:"state,omitempty"`
	AuthorName            string `json:"author_name,omitempty"`
}

// CreateBranchForItemRequest represents a request to create a branch (and optionally PR) for an item
type CreateBranchForItemRequest struct {
	WorkspaceRepositoryID int    `json:"workspace_repository_id"`
	BranchName            string `json:"branch_name"`
	BaseBranch            string `json:"base_branch,omitempty"`
	CreatePR              bool   `json:"create_pr"`
	PRTitle               string `json:"pr_title,omitempty"`
	PRBody                string `json:"pr_body,omitempty"`
}

// CreateBranchForItemResponse represents the response from creating a branch
type CreateBranchForItemResponse struct {
	BranchURL string `json:"branch_url"`
	PRURL     string `json:"pr_url,omitempty"`
	PRNumber  int    `json:"pr_number,omitempty"`
	LinkID    int    `json:"link_id"`
	PRLinkID  int    `json:"pr_link_id,omitempty"`
}

// NewSCMItemLinksHandler creates a new item SCM links handler
func NewSCMItemLinksHandler(db database.Database, encryption *sso.SecretEncryption, permissionService *services.PermissionService, baseURL string, pools ...*scm.HTTPClientPool) *SCMItemLinksHandler {
	return &SCMItemLinksHandler{
		db:                db,
		encryption:        encryption,
		syncService:       scm.NewSyncService(db, encryption, pools...),
		webhookRepo:       repository.NewSCMWebhookRepository(db),
		credResolver:      scm.NewCredentialResolver(db, encryption, pools...),
		permissionService: permissionService,
		baseURL:           strings.TrimRight(baseURL, "/"),
	}
}

// SetIssueSync connects issue sync so inbound issue webhooks reconcile just
// the affected issue. Call before serving traffic; a nil service disables the
// issue-event path and leaves deliveries as accepted no-ops.
func (h *SCMItemLinksHandler) SetIssueSync(service *scm.IssueSyncService) {
	if service == nil {
		return
	}
	h.issueSyncService = service
	h.issueReconciler = scmhooks.NewIssueReconciler(scmhooks.IssueReconcilerOptions{
		SyncIssue: service.SyncIssueByNumber,
		Complete:  h.webhookRepo.CompleteDelivery,
	})
}

// StopIssueReconciler cancels pending issue bursts and waits for in-flight
// reconciliations during shutdown.
func (h *SCMItemLinksHandler) StopIssueReconciler() {
	if h.issueReconciler != nil {
		h.issueReconciler.Stop()
	}
}

// GetItemSCMLinks returns all SCM links for an item
func (h *SCMItemLinksHandler) GetItemSCMLinks(w http.ResponseWriter, r *http.Request) {
	itemID, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemView) {
		return
	}

	rows, err := h.db.Query(`
		SELECT
			isl.id, isl.item_id, isl.workspace_repository_id, isl.link_type,
			isl.external_id, isl.external_url, isl.title, isl.state,
			isl.author_external_id, isl.author_name, isl.detection_source,
			isl.created_at, isl.updated_at,
			wr.repository_name, wr.repository_url,
			sp.provider_type, sp.auth_method
		FROM item_scm_links isl
		JOIN workspace_repositories wr ON wr.id = isl.workspace_repository_id
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		WHERE isl.item_id = ?
		ORDER BY isl.created_at DESC
	`, itemID)
	if err != nil {
		slog.Error("failed to get links", slog.String("component", "scm_item_links"), slog.Any("error", err))
		respondInternalError(w, r, err)
		return
	}
	defer func() { _ = rows.Close() }()

	links := []ItemSCMLinkResponse{}
	hasOAuthPRLinks := false
	for rows.Next() {
		var link ItemSCMLinkResponse
		var externalURL, title, state, authorExternalID, authorName, detectionSource sql.NullString

		err := rows.Scan(
			&link.ID, &link.ItemID, &link.WorkspaceRepositoryID, &link.LinkType,
			&link.ExternalID, &externalURL, &title, &state,
			&authorExternalID, &authorName, &detectionSource,
			&link.CreatedAt, &link.UpdatedAt,
			&link.RepositoryName, &link.RepositoryURL,
			&link.ProviderType, &link.AuthMethod,
		)
		if err != nil {
			slog.Error("failed to scan link", slog.String("component", "scm_item_links"), slog.Any("error", err))
			continue
		}

		if externalURL.Valid {
			link.ExternalURL = externalURL.String
		}
		if title.Valid {
			link.Title = title.String
		}
		if state.Valid {
			link.State = state.String
		}
		if authorExternalID.Valid {
			link.AuthorExternalID = authorExternalID.String
		}
		if authorName.Valid {
			link.AuthorName = authorName.String
		}
		if detectionSource.Valid {
			link.DetectionSource = detectionSource.String
		}

		// Refresh non-merged OAuth PR links after the response completes.
		if link.AuthMethod == string(models.SCMAuthMethodOAuth) && link.LinkType == "pull_request" && link.State != "merged" {
			hasOAuthPRLinks = true
		}

		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		respondInternalError(w, r, err)
		return
	}

	respondJSONOK(w, links)

	// Preserve request values but detach cancellation so the OAuth refresh can finish after the response.
	if hasOAuthPRLinks {
		if user := utils.GetCurrentUser(r); user != nil {
			detached := context.WithoutCancel(r.Context())
			go func() {
				bgCtx, cancel := context.WithTimeout(detached, 30*time.Second)
				defer cancel()
				if err := h.syncService.RefreshOAuthLinksForItem(bgCtx, itemID, user.ID); err != nil {
					slog.Warn("Background OAuth link refresh failed", slog.String("component", "scm_item_links"), slog.Int("item_id", itemID), slog.Any("error", err))
				}
			}()
		}
	}
}

// CreateItemSCMLink creates a new SCM link for an item
func (h *SCMItemLinksHandler) CreateItemSCMLink(w http.ResponseWriter, r *http.Request) {
	itemID, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}

	var err error

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemEdit) {
		return
	}

	req, ok := decodeJSON[CreateItemSCMLinkRequest](w, r)
	if !ok {
		return
	}
	// Sanitize fields rendered in the item and SCM views; SCM identifiers stay raw.
	warnings := sanitize.ApplyAllWithWarnings(
		sanitize.Pair{Target: &req.Title, Policy: sanitize.PlainTextField, Label: "Title"},
		sanitize.Pair{Target: &req.AuthorName, Policy: sanitize.PlainTextField, Label: "Author name"},
		sanitize.Pair{Target: &req.State, Policy: sanitize.ShortIdentifier, Label: "State"},
	)

	if req.WorkspaceRepositoryID == 0 {
		respondValidationError(w, r, "workspace_repository_id is required")
		return
	}
	if req.LinkType == "" {
		respondValidationError(w, r, "link_type is required")
		return
	}
	if req.ExternalID == "" {
		respondValidationError(w, r, "external_id is required")
		return
	}

	linkType := models.SCMLinkType(req.LinkType)
	if linkType != models.SCMLinkTypePullRequest &&
		linkType != models.SCMLinkTypeCommit &&
		linkType != models.SCMLinkTypeBranch {
		respondValidationError(w, r, "Invalid link_type. Must be pull_request, commit, or branch")
		return
	}

	exists, err := repository.NewItemRepository(h.db).Exists(itemID)
	if err != nil {
		respondInternalError(w, r, fmt.Errorf("failed to verify item: %w", err))
		return
	}
	if !exists {
		respondNotFound(w, r, "item")
		return
	}

	var repoWorkspaceID, itemWorkspaceID int
	err = h.db.QueryRow(`
		SELECT wsc.workspace_id
		FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		WHERE wr.id = ?
	`, req.WorkspaceRepositoryID).Scan(&repoWorkspaceID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondNotFound(w, r, "repository")
		} else {
			respondInternalError(w, r, fmt.Errorf("failed to verify repository: %w", err))
		}
		return
	}

	itemWorkspaceID, err = repository.NewItemRepository(h.db).GetWorkspaceID(itemID)
	if err != nil {
		respondInternalError(w, r, fmt.Errorf("failed to verify item workspace: %w", err))
		return
	}

	if repoWorkspaceID != itemWorkspaceID {
		respondValidationError(w, r, "Repository does not belong to the item's workspace")
		return
	}

	var id int64
	err = h.db.QueryRowWrite(`
		INSERT INTO item_scm_links (
			item_id, workspace_repository_id, link_type, external_id,
			external_url, title, state, author_name, detection_source
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'manual') RETURNING id
	`, itemID, req.WorkspaceRepositoryID, linkType, req.ExternalID,
		nullString(req.ExternalURL), nullString(req.Title), nullString(req.State), nullString(req.AuthorName)).Scan(&id)
	if err != nil {
		slog.Error("failed to create link", slog.String("component", "scm_item_links"), slog.Any("error", err))
		// Duplicate links are reported as a conflict.
		respondConflict(w, r, "Failed to create SCM link. It may already exist.")
		return
	}

	link, err := h.getLinkByID(int(id))
	if err != nil {
		slog.Error("failed to get created link", slog.String("component", "scm_item_links"), slog.Any("error", err))
		respondInternalError(w, r, fmt.Errorf("link created but failed to retrieve: %w", err))
		return
	}

	// Live-update publish (WI-484): the SCM-links detail section is separate from
	// the generic linked-items section, so announce the change for both.
	services.PublishItemChange(itemID)

	respondJSONCreated(w, struct {
		*ItemSCMLinkResponse
		Warnings []string `json:"warnings,omitempty"`
	}{link, warnings})
}

// getItemIDForLink looks up the item_id for a given SCM link ID
func (h *SCMItemLinksHandler) getItemIDForLink(linkID int) (int, error) {
	var itemID int
	err := h.db.QueryRow("SELECT item_id FROM item_scm_links WHERE id = ?", linkID).Scan(&itemID)
	return itemID, err
}

// DeleteItemSCMLink deletes an SCM link
func (h *SCMItemLinksHandler) DeleteItemSCMLink(w http.ResponseWriter, r *http.Request) {
	linkID, ok := requireIDParam(w, r, "linkId")
	if !ok {
		return
	}

	itemID, err := h.getItemIDForLink(linkID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondNotFound(w, r, "link")
		} else {
			respondInternalError(w, r, fmt.Errorf("failed to verify link: %w", err))
		}
		return
	}

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemEdit) {
		return
	}

	_, err = h.db.ExecWrite("DELETE FROM item_scm_links WHERE id = ?", linkID)
	if err != nil {
		slog.Error("failed to delete link", slog.String("component", "scm_item_links"), slog.Any("error", err))
		respondInternalError(w, r, err)
		return
	}

	// Live-update publish (WI-484): itemID captured before the delete.
	services.PublishItemChange(itemID)

	w.WriteHeader(http.StatusNoContent)
}

// RefreshItemSCMLink refreshes the details of an SCM link from the provider
func (h *SCMItemLinksHandler) RefreshItemSCMLink(w http.ResponseWriter, r *http.Request) {
	linkID, ok := requireIDParam(w, r, "linkId")
	if !ok {
		return
	}

	itemID, err := h.getItemIDForLink(linkID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondNotFound(w, r, "link")
		} else {
			respondInternalError(w, r, fmt.Errorf("failed to get link: %w", err))
		}
		return
	}

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemView) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// OAuth links require the requesting user's SCM credentials.
	var authMethod string
	_ = h.db.QueryRow(`
		SELECT sp.auth_method
		FROM item_scm_links isl
		JOIN workspace_repositories wr ON wr.id = isl.workspace_repository_id
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		WHERE isl.id = ?
	`, linkID).Scan(&authMethod)

	if authMethod == string(models.SCMAuthMethodOAuth) {
		user, ok := RequireAuth(w, r)
		if !ok {
			return
		}

		err = h.syncService.RefreshItemSCMLinkForUser(ctx, linkID, user.ID)
		if err != nil {
			if errors.Is(err, scm.ErrUserSCMNotConnected) {
				respondJSON(w, http.StatusForbidden, map[string]any{
					"error":   "scm_not_connected",
					"message": "You need to connect your SCM account to refresh this link",
				})
				return
			}
			slog.Error("failed to refresh link for user", slog.String("component", "scm_item_links"), slog.Any("error", err))
			respondInternalError(w, r, fmt.Errorf("failed to refresh link: %w", err))
			return
		}
	} else {
		err = h.syncService.RefreshItemSCMLink(ctx, linkID)
		if err != nil {
			slog.Error("failed to refresh link", slog.String("component", "scm_item_links"), slog.Any("error", err))
			respondInternalError(w, r, fmt.Errorf("failed to refresh link: %w", err))
			return
		}
	}

	link, err := h.getLinkByID(linkID)
	if err != nil {
		respondInternalError(w, r, fmt.Errorf("failed to retrieve updated link: %w", err))
		return
	}

	// Live-update publish (WI-484): a refreshed link (e.g. PR state change) is a
	// visible SCM-section change.
	services.PublishItemChange(itemID)

	respondJSONOK(w, link)
}

// SyncWorkspaceRepository triggers a manual sync for a repository
func (h *SCMItemLinksHandler) SyncWorkspaceRepository(w http.ResponseWriter, r *http.Request) {
	repoID, ok := requireIDParam(w, r, "repoId")
	if !ok {
		return
	}

	var err error

	var workspaceID int
	err = h.db.QueryRow(`
		SELECT wsc.workspace_id FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wr.workspace_scm_connection_id = wsc.id
		WHERE wr.id = ?
	`, repoID).Scan(&workspaceID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondNotFound(w, r, "repository")
		} else {
			respondInternalError(w, r, fmt.Errorf("failed to verify repository: %w", err))
		}
		return
	}

	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	hasPermission, err := h.permissionService.HasWorkspacePermission(user.ID, workspaceID, models.PermissionWorkspaceAdmin)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !hasPermission {
		respondForbidden(w, r)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	err = h.syncService.SyncRepository(ctx, repoID)
	if err != nil {
		slog.Error("failed to sync repository", slog.String("component", "scm_item_links"), slog.Any("error", err))
		respondInternalError(w, r, fmt.Errorf("failed to sync repository: %w", err))
		return
	}

	respondJSONOK(w, map[string]any{
		"success": true,
		"message": "Repository sync completed",
	})
}

// ListReleaseCandidates returns tags/releases that can be attached to a milestone.
func (h *SCMItemLinksHandler) ListReleaseCandidates(w http.ResponseWriter, r *http.Request) {
	repoID, ok := requireIDParam(w, r, "repoId")
	if !ok {
		return
	}
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	var workspaceID int
	err := h.db.QueryRow(`
		SELECT wsc.workspace_id FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wr.workspace_scm_connection_id = wsc.id
		WHERE wr.id = ?
	`, repoID).Scan(&workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		respondNotFound(w, r, "repository")
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !RequireWorkspacePermission(w, r, user.ID, workspaceID, models.PermissionItemView, h.permissionService) {
		return
	}
	candidates, err := h.syncService.ListReleaseCandidates(r.Context(), repoID, user.ID)
	if err != nil {
		respondBadRequest(w, r, "Failed to load tags and releases: "+err.Error())
		return
	}
	respondJSONOK(w, candidates)
}

// GetWorkspaceRepositoriesForItem returns repositories available for linking to an item
func (h *SCMItemLinksHandler) GetWorkspaceRepositoriesForItem(w http.ResponseWriter, r *http.Request) {
	itemID, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}

	var err error

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemView) {
		return
	}

	workspaceID, err := repository.NewItemRepository(h.db).GetWorkspaceID(itemID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			respondNotFound(w, r, "item")
		} else {
			respondInternalError(w, r, fmt.Errorf("failed to get item: %w", err))
		}
		return
	}

	rows, err := h.db.Query(`
		SELECT
			wr.id, wr.repository_name, wr.repository_url, wr.default_branch,
			sp.provider_type, sp.name as provider_name
		FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		WHERE wsc.workspace_id = ? AND wr.is_active = true AND wsc.enabled = true
		ORDER BY wr.repository_name
	`, workspaceID)
	if err != nil {
		slog.Error("failed to get repositories", slog.String("component", "scm_item_links"), slog.Any("error", err))
		respondInternalError(w, r, err)
		return
	}
	defer func() { _ = rows.Close() }()

	type RepoInfo struct {
		ID             int    `json:"id"`
		RepositoryName string `json:"repository_name"`
		RepositoryURL  string `json:"repository_url"`
		DefaultBranch  string `json:"default_branch"`
		ProviderType   string `json:"provider_type"`
		ProviderName   string `json:"provider_name"`
	}

	repos := []RepoInfo{}
	for rows.Next() {
		var repo RepoInfo
		err := rows.Scan(&repo.ID, &repo.RepositoryName, &repo.RepositoryURL,
			&repo.DefaultBranch, &repo.ProviderType, &repo.ProviderName)
		if err != nil {
			slog.Error("failed to scan repository", slog.String("component", "scm_item_links"), slog.Any("error", err))
			continue
		}
		repos = append(repos, repo)
	}
	if err := rows.Err(); err != nil {
		respondInternalError(w, r, err)
		return
	}

	respondJSONOK(w, repos)
}

// CreateBranchForItem creates a branch (and optionally a draft PR) for an item
func (h *SCMItemLinksHandler) CreateBranchForItem(w http.ResponseWriter, r *http.Request) {
	itemID, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}

	var err error

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemEdit) {
		return
	}

	req, ok := decodeJSON[CreateBranchForItemRequest](w, r)
	if !ok {
		return
	}
	// Sanitize refs and user-authored PR content before sending it to the SCM API.
	warnings := sanitize.ApplyAllWithWarnings(
		sanitize.Pair{Target: &req.BranchName, Policy: sanitize.ShortIdentifier, Label: "Branch name"},
		sanitize.Pair{Target: &req.BaseBranch, Policy: sanitize.ShortIdentifier, Label: "Base branch"},
		sanitize.Pair{Target: &req.PRTitle, Policy: sanitize.PlainTextField, Label: "PR title"},
		sanitize.Pair{Target: &req.PRBody, Policy: sanitize.RichText, Label: "PR body"},
	)
	_ = warnings // CreateBranchForItemResponse predates WI-186 — sanitize lands; warnings surfacing is a follow-up.

	if req.WorkspaceRepositoryID == 0 {
		respondValidationError(w, r, "workspace_repository_id is required")
		return
	}
	if req.BranchName == "" {
		respondValidationError(w, r, "branch_name is required")
		return
	}

	item, err := repository.NewItemRepository(h.db).FindByIDWithDetails(itemID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			respondNotFound(w, r, "item")
		} else {
			slog.Error("failed to get item", slog.String("component", "scm_item_links"), slog.Any("error", err))
			respondInternalError(w, r, err)
		}
		return
	}
	itemKey := fmt.Sprintf("%s-%d", item.WorkspaceKey, item.WorkspaceItemNumber)
	itemTitle := item.Title
	itemWorkspaceID := item.WorkspaceID

	var repoWorkspaceID int
	err = h.db.QueryRow(`
		SELECT wsc.workspace_id
		FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		WHERE wr.id = ?
	`, req.WorkspaceRepositoryID).Scan(&repoWorkspaceID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondNotFound(w, r, "repository")
		} else {
			respondInternalError(w, r, fmt.Errorf("failed to verify repository: %w", err))
		}
		return
	}

	if repoWorkspaceID != itemWorkspaceID {
		respondValidationError(w, r, "Repository does not belong to the item's workspace")
		return
	}

	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	branchURL, err := h.syncService.CreateBranchForRepository(ctx, req.WorkspaceRepositoryID, req.BranchName, req.BaseBranch, user.ID)
	if err != nil {
		if errors.Is(err, scm.ErrUserSCMNotConnected) {
			respondJSON(w, http.StatusForbidden, map[string]any{
				"error":   "scm_not_connected",
				"message": "You need to connect your SCM account before creating branches or PRs",
			})
			return
		}
		slog.Error("failed to create branch", slog.String("component", "scm_item_links"), slog.Any("error", err))
		respondInternalError(w, r, fmt.Errorf("failed to create branch: %w", err))
		return
	}

	branchLinkID, err := h.syncService.CreateItemSCMLink(ctx, itemID, req.WorkspaceRepositoryID, "branch", req.BranchName, branchURL, req.BranchName)
	if err != nil {
		slog.Error("failed to create branch link", slog.String("component", "scm_item_links"), slog.Any("error", err))
		// Branch was created but link failed - return success with warning
	}

	response := CreateBranchForItemResponse{
		BranchURL: branchURL,
		LinkID:    branchLinkID,
	}

	if req.CreatePR {
		prTitle := req.PRTitle
		if prTitle == "" {
			prTitle = itemKey + ": " + itemTitle
		}

		prBody := req.PRBody
		if prBody == "" {
			itemURL := getItemURL(r, itemWorkspaceID, itemID)
			prBody = fmt.Sprintf("Linked to [%s](%s)", itemKey, itemURL)
		}

		pr, prURL, err := h.syncService.CreatePullRequestForRepository(ctx, req.WorkspaceRepositoryID, scm.CreatePROptions{
			Title:      prTitle,
			Body:       prBody,
			HeadBranch: req.BranchName,
			BaseBranch: req.BaseBranch,
			Draft:      true,
		}, user.ID)
		if err != nil {
			slog.Error("failed to create PR", slog.String("component", "scm_item_links"), slog.Any("error", err))
			// Branch was created but PR failed - return partial success
			errorMsg := "Branch created but failed to create pull request"
			if errors.Is(err, scm.ErrAlreadyExists) {
				errorMsg = "Branch created but a pull request already exists for this branch"
			}
			respondJSON(w, http.StatusPartialContent, map[string]any{
				"branch_url": branchURL,
				"link_id":    branchLinkID,
				"error":      errorMsg,
			})
			return
		}

		response.PRURL = prURL
		response.PRNumber = pr.Number

		prLinkID, err := h.syncService.CreateItemSCMLink(ctx, itemID, req.WorkspaceRepositoryID, "pull_request", strconv.Itoa(pr.Number), prURL, prTitle)
		if err != nil {
			slog.Error("failed to create PR link", slog.String("component", "scm_item_links"), slog.Any("error", err))
		} else {
			response.PRLinkID = prLinkID
		}
	}

	// Live-update publish (WI-484): a branch (and optional PR) link was added.
	services.PublishItemChange(itemID)

	respondJSONCreated(w, response)
}

// CreatePRFromBranchRequest represents a request to create a PR from an existing branch link
type CreatePRFromBranchRequest struct {
	PRTitle    string `json:"pr_title,omitempty"`
	PRBody     string `json:"pr_body,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
}

// CreatePRFromBranchResponse represents the response from creating a PR from a branch
type CreatePRFromBranchResponse struct {
	PRURL    string               `json:"pr_url"`
	PRNumber int                  `json:"pr_number"`
	PRLink   *ItemSCMLinkResponse `json:"pr_link"`
}

// CreatePRFromBranch creates a pull request from an existing branch link
func (h *SCMItemLinksHandler) CreatePRFromBranch(w http.ResponseWriter, r *http.Request) {
	linkID, ok := requireIDParam(w, r, "linkId")
	if !ok {
		return
	}

	var err error

	req, ok := decodeJSON[CreatePRFromBranchRequest](w, r)
	if !ok {
		return
	}
	// Keep the same ref and content sanitization as CreateBranchForItem.
	sanitize.ApplyAll(
		sanitize.Pair{Target: &req.PRTitle, Policy: sanitize.PlainTextField},
		sanitize.Pair{Target: &req.PRBody, Policy: sanitize.RichText},
		sanitize.Pair{Target: &req.BaseBranch, Policy: sanitize.ShortIdentifier},
	)

	var itemID, workspaceRepoID, itemWorkspaceID int
	var branchName, linkType string
	var itemKey, itemTitle string
	err = h.db.QueryRow(`
		SELECT
			isl.item_id, isl.workspace_repository_id, isl.external_id, isl.link_type,
			w.key || '-' || i.workspace_item_number, i.title, i.workspace_id
		FROM item_scm_links isl
		JOIN items i ON i.id = isl.item_id
		JOIN workspaces w ON w.id = i.workspace_id
		WHERE isl.id = ?
	`, linkID).Scan(&itemID, &workspaceRepoID, &branchName, &linkType, &itemKey, &itemTitle, &itemWorkspaceID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondNotFound(w, r, "link")
		} else {
			slog.Error("failed to get link", slog.String("component", "scm_item_links"), slog.Any("error", err))
			respondInternalError(w, r, err)
		}
		return
	}

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemEdit) {
		return
	}

	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}

	if linkType != "branch" {
		respondValidationError(w, r, "Can only create PR from a branch link")
		return
	}

	baseBranch := req.BaseBranch
	if baseBranch == "" {
		err = h.db.QueryRow(`
			SELECT default_branch FROM workspace_repositories WHERE id = ?
		`, workspaceRepoID).Scan(&baseBranch)
		if err != nil {
			baseBranch = "main" // fallback
		}
	}

	prTitle := req.PRTitle
	if prTitle == "" {
		prTitle = itemKey + ": " + itemTitle
	}

	prBody := req.PRBody
	if prBody == "" {
		itemURL := getItemURL(r, itemWorkspaceID, itemID)
		prBody = fmt.Sprintf("Linked to [%s](%s)", itemKey, itemURL)
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	pr, prURL, err := h.syncService.CreatePullRequestForRepository(ctx, workspaceRepoID, scm.CreatePROptions{
		Title:      prTitle,
		Body:       prBody,
		HeadBranch: branchName,
		BaseBranch: baseBranch,
		Draft:      false,
	}, user.ID)
	if err != nil {
		if errors.Is(err, scm.ErrUserSCMNotConnected) {
			respondJSON(w, http.StatusForbidden, map[string]any{
				"error":   "scm_not_connected",
				"message": "You need to connect your SCM account before creating branches or PRs",
			})
			return
		}
		slog.Error("failed to create PR", slog.String("component", "scm_item_links"), slog.Any("error", err))
		if errors.Is(err, scm.ErrAlreadyExists) {
			respondConflict(w, r, "A pull request already exists for this branch")
			return
		}
		respondInternalError(w, r, fmt.Errorf("failed to create pull request: %w", err))
		return
	}

	prLinkID, err := h.syncService.CreateItemSCMLink(ctx, itemID, workspaceRepoID, "pull_request", strconv.Itoa(pr.Number), prURL, prTitle)
	if err != nil {
		slog.Error("failed to create PR link", slog.String("component", "scm_item_links"), slog.Any("error", err))
		// PR was created but link failed - return success with the PR info
	}

	var prLink *ItemSCMLinkResponse
	if prLinkID > 0 {
		prLink, _ = h.getLinkByID(prLinkID)
	}

	response := CreatePRFromBranchResponse{
		PRURL:    prURL,
		PRNumber: pr.Number,
		PRLink:   prLink,
	}

	// Live-update publish (WI-484): a PR link was added to the item.
	services.PublishItemChange(itemID)

	respondJSONCreated(w, response)
}

// getLinkByID retrieves a single SCM link by ID
func (h *SCMItemLinksHandler) getLinkByID(id int) (*ItemSCMLinkResponse, error) {
	var link ItemSCMLinkResponse
	var externalURL, title, state, authorExternalID, authorName, detectionSource sql.NullString

	err := h.db.QueryRow(`
		SELECT
			isl.id, isl.item_id, isl.workspace_repository_id, isl.link_type,
			isl.external_id, isl.external_url, isl.title, isl.state,
			isl.author_external_id, isl.author_name, isl.detection_source,
			isl.created_at, isl.updated_at,
			wr.repository_name, wr.repository_url,
			sp.provider_type
		FROM item_scm_links isl
		JOIN workspace_repositories wr ON wr.id = isl.workspace_repository_id
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		WHERE isl.id = ?
	`, id).Scan(
		&link.ID, &link.ItemID, &link.WorkspaceRepositoryID, &link.LinkType,
		&link.ExternalID, &externalURL, &title, &state,
		&authorExternalID, &authorName, &detectionSource,
		&link.CreatedAt, &link.UpdatedAt,
		&link.RepositoryName, &link.RepositoryURL,
		&link.ProviderType,
	)
	if err != nil {
		return nil, err
	}

	if externalURL.Valid {
		link.ExternalURL = externalURL.String
	}
	if title.Valid {
		link.Title = title.String
	}
	if state.Valid {
		link.State = state.String
	}
	if authorExternalID.Valid {
		link.AuthorExternalID = authorExternalID.String
	}
	if authorName.Valid {
		link.AuthorName = authorName.String
	}
	if detectionSource.Valid {
		link.DetectionSource = detectionSource.String
	}

	return &link, nil
}

// GetSCMConnectionStatus returns the user's SCM connection status for an item's workspace
func (h *SCMItemLinksHandler) GetSCMConnectionStatus(w http.ResponseWriter, r *http.Request) {
	itemID, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}

	var err error

	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}

	if !CheckItemPermission(w, r, repository.NewItemRepository(h.db), h.permissionService, itemID, models.PermissionItemView) {
		return
	}

	// Get the workspace for this item
	workspaceID, err := repository.NewItemRepository(h.db).GetWorkspaceID(itemID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			respondNotFound(w, r, "item")
		} else {
			respondInternalError(w, r, fmt.Errorf("failed to get item: %w", err))
		}
		return
	}

	// Get all OAuth SCM providers connected to this workspace and user's connection status
	rows, err := h.db.Query(`
		SELECT
			sp.id, sp.name, sp.provider_type, sp.slug, sp.auth_method,
			CASE WHEN ut.id IS NOT NULL THEN 1 ELSE 0 END as user_connected,
			ut.scm_username
		FROM workspace_scm_connections wsc
		JOIN scm_providers sp ON sp.id = wsc.scm_provider_id
		LEFT JOIN user_scm_oauth_tokens ut ON ut.scm_provider_id = sp.id AND ut.user_id = ?
		WHERE wsc.workspace_id = ? AND wsc.enabled = true AND sp.enabled = true
		ORDER BY sp.name
	`, user.ID, workspaceID)
	if err != nil {
		respondInternalError(w, r, fmt.Errorf("failed to get connection status: %w", err))
		return
	}
	defer func() { _ = rows.Close() }()

	type ProviderConnectionStatus struct {
		ProviderID    int                    `json:"provider_id"`
		ProviderName  string                 `json:"provider_name"`
		ProviderType  models.SCMProviderType `json:"provider_type"`
		ProviderSlug  string                 `json:"provider_slug"`
		AuthMethod    models.SCMAuthMethod   `json:"auth_method"`
		UserConnected bool                   `json:"user_connected"`
		SCMUsername   string                 `json:"scm_username,omitempty"`
	}

	providers := []ProviderConnectionStatus{}
	allConnected := true
	hasOAuthProvider := false

	for rows.Next() {
		var p ProviderConnectionStatus
		var userConnected int
		var scmUsername sql.NullString

		err := rows.Scan(
			&p.ProviderID, &p.ProviderName, &p.ProviderType, &p.ProviderSlug, &p.AuthMethod,
			&userConnected, &scmUsername,
		)
		if err != nil {
			continue
		}

		p.UserConnected = userConnected == 1
		p.SCMUsername = scmUsername.String

		// For OAuth providers, track if user is connected
		if p.AuthMethod == models.SCMAuthMethodOAuth {
			hasOAuthProvider = true
			if !p.UserConnected {
				allConnected = false
			}
		}

		providers = append(providers, p)
	}
	if err := rows.Err(); err != nil {
		respondInternalError(w, r, err)
		return
	}

	// Check if any repositories are linked to this workspace
	var repoCount int
	_ = h.db.QueryRow(`
		SELECT COUNT(*) FROM workspace_repositories wr
		JOIN workspace_scm_connections wsc ON wsc.id = wr.workspace_scm_connection_id
		WHERE wsc.workspace_id = ? AND wr.is_active = true AND wsc.enabled = true
	`, workspaceID).Scan(&repoCount)

	// Extract provider info for the OAuth connect prompt
	var providerSlug, providerName string
	for _, p := range providers {
		if p.AuthMethod == models.SCMAuthMethodOAuth && !p.UserConnected {
			providerSlug = p.ProviderSlug
			providerName = p.ProviderName
			break
		}
	}
	// Fallback to first provider if all connected
	if providerSlug == "" && len(providers) > 0 {
		providerSlug = providers[0].ProviderSlug
		providerName = providers[0].ProviderName
	}

	connected := allConnected || !hasOAuthProvider

	respondJSONOK(w, map[string]any{
		"providers":          providers,
		"user_connected":     connected,
		"connected":          connected,
		"has_oauth_provider": hasOAuthProvider,
		"has_repositories":   repoCount > 0,
		"provider_slug":      providerSlug,
		"provider_name":      providerName,
	})
}
