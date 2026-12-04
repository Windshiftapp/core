package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"windshift/internal/logger"
	"windshift/internal/models"
	"windshift/internal/sanitize"
	"windshift/internal/scm"
	"windshift/internal/services"
)

// issueSyncWebhookProvisioner provisions the managed inbound webhook for a
// linked repository and refreshes its subscriptions. Implemented by
// SCMItemLinksHandler.
type issueSyncWebhookProvisioner interface {
	EnsureManagedWebhook(ctx context.Context, repoID int) error
	RefreshManagedWebhookEvents(ctx context.Context, repoID int) error
}

// IssueSyncHandler handles issue sync configuration endpoints.
type IssueSyncHandler struct {
	issueSyncService   *scm.IssueSyncService
	permissionService  *services.PermissionService
	auditor            *logger.Auditor
	syncConfigChanged  func()
	webhookProvisioner issueSyncWebhookProvisioner
}

// NewIssueSyncHandler creates a new IssueSyncHandler.
func NewIssueSyncHandler(issueSyncService *scm.IssueSyncService, permService *services.PermissionService, auditor *logger.Auditor) *IssueSyncHandler {
	return &IssueSyncHandler{
		issueSyncService:  issueSyncService,
		permissionService: permService,
		auditor:           auditor,
	}
}

func (h *IssueSyncHandler) SetSyncConfigChanged(callback func()) {
	h.syncConfigChanged = callback
}

// SetWebhookProvisioner connects managed-hook provisioning. A nil provisioner
// leaves issue sync on polling-only mode.
func (h *IssueSyncHandler) SetWebhookProvisioner(provisioner issueSyncWebhookProvisioner) {
	h.webhookProvisioner = provisioner
}

// validateSyncConfigRequest gates the user-supplied fields on a sync-config
// payload. The six mapping fields are JSON blobs unmarshaled downstream, so
// HTML stripping would corrupt valid payloads — bound them by size and
// require well-formed JSON instead. LabelSyncMode is enum-shaped; empty is
// allowed (create defaults to "none", update keeps the stored mode). Writes
// a validation error and returns false on the first offending field.
func validateSyncConfigRequest(w http.ResponseWriter, r *http.Request, req *models.IssueSyncConfigRequest) bool {
	blobs := []struct {
		name  string
		value string
	}{
		{"status_mapping", req.StatusMapping},
		{"reverse_status_mapping", req.ReverseStatusMapping},
		{"label_mappings", req.LabelMappings},
		{"filter_labels", req.FilterLabels},
		{"assignee_mappings", req.AssigneeMappings},
		{"milestone_mappings", req.MilestoneMappings},
	}
	for _, blob := range blobs {
		if blob.value == "" {
			continue
		}
		if len(blob.value) > sanitize.LongTextMaxBytes {
			respondValidationError(w, r, blob.name+" exceeds the maximum size")
			return false
		}
		if !json.Valid([]byte(blob.value)) {
			respondValidationError(w, r, blob.name+" must be valid JSON")
			return false
		}
	}

	switch req.LabelSyncMode {
	case "", models.IssueSyncLabelMirror, models.IssueSyncLabelMapped, models.IssueSyncLabelNone:
	default:
		respondValidationError(w, r, "label_sync_mode must be one of: mirror, mapped, none")
		return false
	}

	return true
}

// requireAuthWorkspaceID authenticates the request and parses the "id" path
// value as a workspace ID. Returns the user, workspace ID, and true on success;
// writes an error response and returns zero values/false on failure.
func (h *IssueSyncHandler) requireAuthWorkspaceID(w http.ResponseWriter, r *http.Request) (*models.User, int, bool) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return nil, 0, false
	}

	workspaceID, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		respondInvalidID(w, r, "id")
		return nil, 0, false
	}

	return user, workspaceID, true
}

// requireSyncConfig authenticates the request, parses the workspace ID, and loads
// the issue sync configuration. Returns the user, config and true on success;
// writes an error response and returns nil/false on failure.
func (h *IssueSyncHandler) requireSyncConfig(w http.ResponseWriter, r *http.Request) (*models.User, *models.IssueSyncConfig, bool) {
	user, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return nil, nil, false
	}

	config, err := h.issueSyncService.GetSyncConfigForWorkspace(r.Context(), workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return nil, nil, false
	}
	if config == nil {
		respondNotFound(w, r, "issue sync config")
		return nil, nil, false
	}

	return user, config, true
}

// GetSyncConfig returns the issue sync configuration for a workspace.
func (h *IssueSyncHandler) GetSyncConfig(w http.ResponseWriter, r *http.Request) {
	_, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return
	}

	config, err := h.issueSyncService.GetSyncConfigForWorkspace(r.Context(), workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	if config == nil {
		respondJSONOK(w, nil)
		return
	}

	respondJSONOK(w, config)
}

// CreateSyncConfig creates a new issue sync configuration.
func (h *IssueSyncHandler) CreateSyncConfig(w http.ResponseWriter, r *http.Request) {
	user, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return
	}

	var req models.IssueSyncConfigRequest
	if err := newJSONDecoder(w, r).Decode(&req); err != nil {
		respondBadRequest(w, r, "Invalid request body")
		return
	}

	if !validateSyncConfigRequest(w, r, &req) {
		return
	}

	if req.WorkspaceRepositoryID == 0 {
		respondValidationError(w, r, "workspace_repository_id is required")
		return
	}

	belongs, err := h.issueSyncService.VerifyRepositoryInWorkspace(r.Context(), req.WorkspaceRepositoryID, workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !belongs {
		respondNotFound(w, r, "repository")
		return
	}

	if _, err := h.issueSyncService.CreateSyncConfig(r.Context(), user.ID, req); err != nil {
		if errors.Is(err, scm.ErrSyncConfigExists) {
			respondConflict(w, r, "issue sync config already exists for this workspace")
			return
		}
		respondInternalError(w, r, err)
		return
	}

	// Fetch and return the created config
	config, err := h.issueSyncService.GetSyncConfigForWorkspace(r.Context(), workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	if h.syncConfigChanged != nil {
		h.syncConfigChanged()
	}
	h.afterSyncConfigSaved(r.Context(), config, true)
	h.audit(r, user, logger.ActionIssueSyncConfigCreate, config)
	respondJSONCreated(w, config)
}

// UpdateSyncConfig updates an existing issue sync configuration.
func (h *IssueSyncHandler) UpdateSyncConfig(w http.ResponseWriter, r *http.Request) {
	user, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return
	}

	var req models.IssueSyncConfigRequest
	if err := newJSONDecoder(w, r).Decode(&req); err != nil {
		respondBadRequest(w, r, "Invalid request body")
		return
	}

	if !validateSyncConfigRequest(w, r, &req) {
		return
	}

	// Find the existing config
	config, err := h.issueSyncService.GetSyncConfigForWorkspace(r.Context(), workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if config == nil {
		respondNotFound(w, r, "issue sync config")
		return
	}

	// Set defaults for empty values
	if req.StatusMapping == "" {
		req.StatusMapping = config.StatusMapping
	}
	if req.ReverseStatusMapping == "" {
		req.ReverseStatusMapping = config.ReverseStatusMapping
	}
	if req.LabelSyncMode == "" {
		req.LabelSyncMode = config.LabelSyncMode
	}
	if req.LabelMappings == "" {
		req.LabelMappings = config.LabelMappings
	}
	if req.FilterLabels == "" {
		req.FilterLabels = config.FilterLabels
	}
	if req.AssigneeMappings == "" {
		req.AssigneeMappings = config.AssigneeMappings
	}
	if req.MilestoneMappings == "" {
		req.MilestoneMappings = config.MilestoneMappings
	}

	if err := h.issueSyncService.UpdateSyncConfig(r.Context(), config.ID, req); err != nil {
		respondInternalError(w, r, err)
		return
	}

	updated, err := h.issueSyncService.GetSyncConfigForWorkspace(r.Context(), workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	if h.syncConfigChanged != nil {
		h.syncConfigChanged()
	}
	wasEnabled := config.SyncEnabled
	isEnabled := updated.SyncEnabled
	h.afterSyncConfigSaved(r.Context(), updated, !wasEnabled && isEnabled)
	if wasEnabled && !isEnabled {
		h.refreshWebhookEvents(r.Context(), updated)
	}
	h.audit(r, user, logger.ActionIssueSyncConfigUpdate, updated)
	respondJSONOK(w, updated)
}

// afterSyncConfigSaved provisions the managed webhook once when sync is
// enabled and starts the initial import. Provisioning failures do not fail the
// save: polling alone remains a valid mode and the error is surfaced in the
// sync status instead of being retried on every poll.
func (h *IssueSyncHandler) afterSyncConfigSaved(ctx context.Context, config *models.IssueSyncConfig, started bool) {
	if config == nil || !config.SyncEnabled {
		return
	}
	if h.webhookProvisioner != nil {
		err := h.webhookProvisioner.EnsureManagedWebhook(ctx, config.WorkspaceRepositoryID)
		switch {
		case err == nil:
		case errors.Is(err, ErrManagedWebhookUnsupported), errors.Is(err, ErrWebhookCallbackUnavailable):
			// Polling-only mode; not a failure and not retried automatically.
		default:
			slog.Warn("issue sync webhook provisioning failed",
				slog.Int("workspace_repository_id", config.WorkspaceRepositoryID), slog.Any("error", err))
		}
		recordedErr := err
		if errors.Is(err, ErrManagedWebhookUnsupported) {
			recordedErr = nil
		}
		if provisionErr := h.issueSyncService.RecordWebhookProvisioning(ctx, config.WorkspaceRepositoryID, recordedErr); provisionErr != nil {
			slog.Warn("record issue sync webhook provisioning", slog.Any("error", provisionErr))
		}
	}
	if started {
		// The import outlives the request but must keep its cancellation
		// values out of the scheduling decision; the timeout bounds the run.
		base := context.WithoutCancel(ctx)
		go h.runInitialImport(base, config.ID)
	}
}

// refreshWebhookEvents drops or restores issue subscriptions after a config is
// deleted or disabled. Failures are logged; the next rotation reconciles.
func (h *IssueSyncHandler) refreshWebhookEvents(ctx context.Context, config *models.IssueSyncConfig) {
	if h.webhookProvisioner == nil || config == nil {
		return
	}
	if err := h.webhookProvisioner.RefreshManagedWebhookEvents(ctx, config.WorkspaceRepositoryID); err != nil {
		slog.Warn("refresh issue sync webhook subscriptions",
			slog.Int("workspace_repository_id", config.WorkspaceRepositoryID), slog.Any("error", err))
	}
}

// recordWebhookHealth stores a successful provisioning state after a config is
// removed so a stale failure does not outlive the configuration.
func (h *IssueSyncHandler) recordWebhookHealth(ctx context.Context, config *models.IssueSyncConfig) {
	if config == nil {
		return
	}
	if err := h.issueSyncService.RecordWebhookProvisioning(ctx, config.WorkspaceRepositoryID, nil); err != nil {
		slog.Warn("record issue sync webhook health", slog.Any("error", err))
	}
}

func (h *IssueSyncHandler) runInitialImport(base context.Context, configID int) {
	ctx, cancel := context.WithTimeout(base, 10*time.Minute)
	defer cancel()
	if err := h.issueSyncService.TriggerSync(ctx, configID); err != nil && !errors.Is(err, scm.ErrSyncInProgress) {
		slog.Error("initial issue sync failed", slog.Int("config_id", configID), slog.Any("error", err))
	}
}

// DeleteSyncConfig deletes an issue sync configuration and unlinks items.
func (h *IssueSyncHandler) DeleteSyncConfig(w http.ResponseWriter, r *http.Request) {
	user, config, ok := h.requireSyncConfig(w, r)
	if !ok {
		return
	}

	if err := h.issueSyncService.DeleteSyncConfig(r.Context(), config.ID); err != nil {
		respondInternalError(w, r, err)
		return
	}

	if h.syncConfigChanged != nil {
		h.syncConfigChanged()
	}
	h.refreshWebhookEvents(r.Context(), config)
	h.recordWebhookHealth(r.Context(), config)
	h.audit(r, user, logger.ActionIssueSyncConfigDelete, config)
	w.WriteHeader(http.StatusNoContent)
}

// TriggerSync triggers an immediate sync for the workspace's issue sync config.
func (h *IssueSyncHandler) TriggerSync(w http.ResponseWriter, r *http.Request) {
	user, config, ok := h.requireSyncConfig(w, r)
	if !ok {
		return
	}

	if err := h.issueSyncService.TriggerSync(r.Context(), config.ID); err != nil {
		if errors.Is(err, scm.ErrSyncInProgress) {
			respondConflict(w, r, "Issue sync is already running for this workspace")
			return
		}
		respondInternalError(w, r, err)
		return
	}

	h.audit(r, user, logger.ActionIssueSyncTrigger, config)
	respondJSONOK(w, map[string]string{"status": "ok"})
}

func (h *IssueSyncHandler) audit(r *http.Request, user *models.User, action string, config *models.IssueSyncConfig) {
	if h.auditor == nil || user == nil || config == nil {
		return
	}
	h.auditor.LogWithDetails(r, user, action, logger.ResourceIssueSyncConfig, &config.ID, config.RepositoryName, map[string]any{
		"workspace_id":            config.WorkspaceID,
		"workspace_repository_id": config.WorkspaceRepositoryID,
		"sync_enabled":            config.SyncEnabled,
		"sync_comments":           config.SyncComments,
		"label_sync_mode":         config.LabelSyncMode,
		"default_item_type_id":    config.DefaultItemTypeID,
		"default_priority_id":     config.DefaultPriorityID,
	})
}

// GetSyncStatus returns the sync status for the workspace's config.
func (h *IssueSyncHandler) GetSyncStatus(w http.ResponseWriter, r *http.Request) {
	_, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return
	}

	config, err := h.issueSyncService.GetSyncConfigForWorkspace(r.Context(), workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if config == nil {
		respondJSONOK(w, map[string]any{"configured": false})
		return
	}

	response := map[string]any{
		"configured":               true,
		"sync_enabled":             config.SyncEnabled,
		"last_sync_at":             config.LastFullSyncAt,
		"last_sync_error":          config.LastSyncError,
		"synced_item_count":        config.SyncedItemCount,
		"polling_interval_seconds": int(scm.IssueSyncPollInterval.Seconds()),
		"sync_mode":                "polling",
	}
	if state, err := h.issueSyncService.GetWebhookState(r.Context(), config.WorkspaceRepositoryID); err == nil {
		response["provider_type"] = state.ProviderType
		response["webhook"] = state
		if state.Managed && state.Configured && state.Active && state.Subscribed {
			response["sync_mode"] = "webhook+polling"
		}
	} else {
		slog.Warn("load issue sync webhook state", slog.Any("error", err))
	}
	respondJSONOK(w, response)
}

// GetSyncedItems returns the list of synced items with GitHub links.
func (h *IssueSyncHandler) GetSyncedItems(w http.ResponseWriter, r *http.Request) {
	_, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return
	}

	config, err := h.issueSyncService.GetSyncConfigForWorkspace(r.Context(), workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if config == nil {
		respondJSONOK(w, []any{})
		return
	}

	items, err := h.issueSyncService.GetSyncedItems(r.Context(), config.ID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	respondJSONOK(w, items)
}

// requireRepoIDParam parses and returns the required "repository_id" query
// parameter. On failure it writes an error response and returns 0, false.
func requireRepoIDParam(w http.ResponseWriter, r *http.Request) (int, bool) {
	repoIDStr := r.URL.Query().Get("repository_id")
	if repoIDStr == "" {
		respondValidationError(w, r, "repository_id query parameter required")
		return 0, false
	}
	repoID, err := strconv.Atoi(repoIDStr)
	if err != nil {
		respondValidationError(w, r, "invalid repository_id")
		return 0, false
	}
	return repoID, true
}

// GetGitHubLabels fetches labels from the linked GitHub repo for the mapping UI.
func (h *IssueSyncHandler) GetGitHubLabels(w http.ResponseWriter, r *http.Request) {
	_, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return
	}

	repoID, ok := requireRepoIDParam(w, r)
	if !ok {
		return
	}

	labels, err := h.issueSyncService.GetGitHubLabels(r.Context(), workspaceID, repoID)
	if err != nil {
		if errors.Is(err, scm.ErrRepositoryNotInWorkspace) {
			respondNotFound(w, r, "repository")
			return
		}
		respondInternalError(w, r, err)
		return
	}

	respondJSONOK(w, labels)
}

// GetGitHubMilestones fetches milestones from the linked GitHub repo for the mapping UI.
func (h *IssueSyncHandler) GetGitHubMilestones(w http.ResponseWriter, r *http.Request) {
	_, workspaceID, ok := h.requireAuthWorkspaceID(w, r)
	if !ok {
		return
	}

	repoID, ok := requireRepoIDParam(w, r)
	if !ok {
		return
	}

	milestones, err := h.issueSyncService.GetGitHubMilestones(r.Context(), workspaceID, repoID)
	if err != nil {
		if errors.Is(err, scm.ErrRepositoryNotInWorkspace) {
			respondNotFound(w, r, "repository")
			return
		}
		respondInternalError(w, r, err)
		return
	}

	respondJSONOK(w, milestones)
}
