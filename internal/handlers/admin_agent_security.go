package handlers

import (
	"net/http"
	"strconv"

	"windshift/internal/logger"
	"windshift/internal/repository"
	"windshift/internal/sanitize"
	"windshift/internal/services"
)

// AgentSecurityHandler serves the system-admin acting-identity settings.
type AgentSecurityHandler struct {
	repo              *repository.AgentSecurityRepository
	userSvc           *services.UserReadService
	permissionService *services.PermissionService
	auditor           *logger.Auditor
}

func NewAgentSecurityHandler(
	repo *repository.AgentSecurityRepository,
	userSvc *services.UserReadService,
	permissionService *services.PermissionService,
	auditor *logger.Auditor,
) *AgentSecurityHandler {
	return &AgentSecurityHandler{
		repo:              repo,
		userSvc:           userSvc,
		permissionService: permissionService,
		auditor:           auditor,
	}
}

type agentSecurityFlagResponse struct {
	AllowCentralizedServiceUsers bool `json:"allow_centralized_service_users"`
}

type agentSecurityFlagUpdate struct {
	AllowCentralizedServiceUsers bool   `json:"allow_centralized_service_users"`
	Reason                       string `json:"reason"`
}

func (h *AgentSecurityHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	if !RequireSystemAdmin(w, r, user.ID, h.permissionService) {
		return
	}
	enabled, err := h.repo.GetAllowCentralizedServiceUsers(r.Context())
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSON(w, http.StatusOK, agentSecurityFlagResponse{AllowCentralizedServiceUsers: enabled})
}

// UpdateSettings requires an operator reason for the audit trail.
func (h *AgentSecurityHandler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	if !RequireSystemAdmin(w, r, user.ID, h.permissionService) {
		return
	}
	var body agentSecurityFlagUpdate
	if err := newJSONDecoder(w, r).Decode(&body); err != nil {
		respondBadRequest(w, r, "invalid request body")
		return
	}
	sanitize.Apply(&body.Reason, sanitize.PlainTextField)
	if body.Reason == "" {
		respondBadRequest(w, r, "reason is required")
		return
	}
	if err := h.repo.SetAllowCentralizedServiceUsers(r.Context(), body.AllowCentralizedServiceUsers); err != nil {
		respondInternalError(w, r, err)
		return
	}
	h.auditor.LogWithDetails(r, user, logger.ActionAgentSecurityFlagSet, logger.ResourceAgentSecurityFlag, nil, "allow_centralized_service_users", map[string]any{
		"enabled": body.AllowCentralizedServiceUsers,
		"reason":  body.Reason,
	})
	respondJSON(w, http.StatusOK, agentSecurityFlagResponse{AllowCentralizedServiceUsers: body.AllowCentralizedServiceUsers})
}

type allowlistEntryResponse struct {
	UserID          int    `json:"user_id"`
	WorkspaceID     *int   `json:"workspace_id,omitempty"`
	Reason          string `json:"reason"`
	CreatedByUserID *int   `json:"created_by_user_id,omitempty"`
	CreatedAt       string `json:"created_at"`
}

type allowlistCreateRequest struct {
	UserID       int    `json:"user_id"`
	WorkspaceIDs []int  `json:"workspace_ids,omitempty"`
	Reason       string `json:"reason"`
}

func (h *AgentSecurityHandler) ListAllowlist(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	if !RequireSystemAdmin(w, r, user.ID, h.permissionService) {
		return
	}
	entries, err := h.repo.ListAllowlist(r.Context())
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	out := make([]allowlistEntryResponse, 0, len(entries))
	for _, e := range entries {
		out = append(out, allowlistEntryResponse{
			UserID:          e.UserID,
			WorkspaceID:     e.WorkspaceID,
			Reason:          e.Reason,
			CreatedByUserID: e.CreatedByUserID,
			CreatedAt:       e.CreatedAt,
		})
	}
	respondJSON(w, http.StatusOK, out)
}

// AddAllowlist creates a batch of grants. Empty workspace_ids grants all workspaces.
func (h *AgentSecurityHandler) AddAllowlist(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	if !RequireSystemAdmin(w, r, user.ID, h.permissionService) {
		return
	}
	var body allowlistCreateRequest
	if err := newJSONDecoder(w, r).Decode(&body); err != nil {
		respondBadRequest(w, r, "invalid request body")
		return
	}
	sanitize.Apply(&body.Reason, sanitize.PlainTextField)
	if body.UserID <= 0 {
		respondBadRequest(w, r, "user_id is required")
		return
	}
	if body.Reason == "" {
		respondBadRequest(w, r, "reason is required")
		return
	}
	isService, err := h.userSvc.IsCentralizedServiceUser(r.Context(), body.UserID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !isService {
		respondBadRequest(w, r, "user_id must reference a centralized service user (is_agent=true, no owner)")
		return
	}
	if err := h.repo.AddAllowlistEntries(r.Context(), body.UserID, body.WorkspaceIDs, &user.ID, body.Reason); err != nil {
		respondInternalError(w, r, err)
		return
	}
	h.auditor.LogWithDetails(r, user, logger.ActionAgentSecurityAllowlistAdd, logger.ResourceAgentSecurityAllowlist, &body.UserID, "", map[string]any{
		"workspace_ids": body.WorkspaceIDs,
		"reason":        body.Reason,
	})

	out := make([]allowlistEntryResponse, 0, max(1, len(body.WorkspaceIDs)))
	if len(body.WorkspaceIDs) == 0 {
		out = append(out, allowlistEntryResponse{
			UserID: body.UserID,
			Reason: body.Reason,
		})
	} else {
		for i := range body.WorkspaceIDs {
			ws := body.WorkspaceIDs[i]
			out = append(out, allowlistEntryResponse{
				UserID:      body.UserID,
				WorkspaceID: &ws,
				Reason:      body.Reason,
			})
		}
	}
	respondJSON(w, http.StatusCreated, out)
}

// RemoveAllowlist deletes exactly one scope; omission selects the global grant.
func (h *AgentSecurityHandler) RemoveAllowlist(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	if !RequireSystemAdmin(w, r, user.ID, h.permissionService) {
		return
	}
	userIDStr := r.PathValue("user_id")
	userID, err := strconv.Atoi(userIDStr)
	if err != nil || userID <= 0 {
		respondBadRequest(w, r, "user_id path param must be a positive integer")
		return
	}
	var workspaceID *int
	if v := r.URL.Query().Get("workspace_id"); v != "" {
		ws, convErr := strconv.Atoi(v)
		if convErr != nil || ws <= 0 {
			respondBadRequest(w, r, "workspace_id query param must be a positive integer")
			return
		}
		workspaceID = &ws
	}
	reason := r.URL.Query().Get("reason")
	sanitize.Apply(&reason, sanitize.PlainTextField)
	if reason == "" {
		respondBadRequest(w, r, "reason query param is required")
		return
	}
	n, err := h.repo.RemoveAllowlistEntry(r.Context(), userID, workspaceID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if n == 0 {
		respondNotFound(w, r, "allowlist entry")
		return
	}
	h.auditor.LogWithDetails(r, user, logger.ActionAgentSecurityAllowlistRemove, logger.ResourceAgentSecurityAllowlist, &userID, "", map[string]any{
		"workspace_id": workspaceID,
		"reason":       reason,
	})
	w.WriteHeader(http.StatusNoContent)
}
