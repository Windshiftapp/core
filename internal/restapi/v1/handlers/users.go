package handlers

import (
	"errors"
	"net/http"

	"windshift/internal/database"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/restapi"
	"windshift/internal/services"
)

// UserHandler handles public API requests for users
type UserHandler struct {
	BaseHandler
	userSvc        *services.UserReadService
	workspaceUsers *services.WorkspaceUserResolver
}

// NewUserHandler creates a new user handler
func NewUserHandler(db database.Database, permissionService *services.PermissionService) *UserHandler {
	return &UserHandler{
		BaseHandler:    NewBaseHandler(db, permissionService),
		userSvc:        services.NewUserReadService(db),
		workspaceUsers: services.NewWorkspaceUserResolver(db, permissionService),
	}
}

// UserResponse is the public API representation of a User.
// Warnings carries the user-facing strings the frontend surfaces at
// info severity for any field sanitize had to modify at decode time
// (only populated by admin Update today; List omits it via omitempty).
type UserResponse struct {
	ID            int      `json:"id"`
	Email         string   `json:"email"`
	Username      string   `json:"username"`
	FirstName     string   `json:"first_name"`
	LastName      string   `json:"last_name"`
	FullName      string   `json:"full_name"`
	IsActive      bool     `json:"is_active"`
	IsAgent       bool     `json:"is_agent,omitempty"`
	AgentPresence string   `json:"agent_presence,omitempty"`
	AvatarURL     string   `json:"avatar_url,omitempty"`
	Timezone      string   `json:"timezone,omitempty"`
	Language      string   `json:"language,omitempty"`
	CreatedAt     string   `json:"created_at"`
	Warnings      []string `json:"warnings,omitempty"`
}

// List handles GET /rest/api/v1/users
//
// @Summary      List users
// @Description  Requires the global `user.list` permission in addition to the users:read token scope. Non-admin callers receive a stripped response with sensitive fields (email, timezone, language) omitted.
// @Tags         users
// @Produce      json
// @Security     BearerAuth
// @Param        page   query     int     false  "Page number (1-based)"
// @Param        limit  query     int     false  "Items per page (max 100)"
// @Param        sort   query     string  false  "Sort field"
// @Param        order  query     string  false  "Sort order: asc or desc"
// @Success      200    {object}  handlers.PaginatedResponse{data=[]handlers.UserResponse}
// @Failure      401    {object}  handlers.ErrorResponse
// @Failure      403    {object}  handlers.ErrorResponse  "Token lacks users:read or caller lacks user.list"
// @Failure      500    {object}  handlers.ErrorResponse
// @Router       /users [get]
func (h *UserHandler) List(w http.ResponseWriter, r *http.Request) {
	user, ok := h.RequireAuth(w, r)
	if !ok {
		return
	}

	// Check user.list permission
	hasPermission, _ := h.PermissionService.HasGlobalPermission(user.ID, models.PermissionUserList)
	if !hasPermission {
		restapi.RespondError(w, r, restapi.NewAPIError(http.StatusForbidden, "FORBIDDEN", "user.list permission required"))
		return
	}

	pagination := h.ParsePagination(r)

	users, total, err := h.userSvc.List(services.PaginationParams{
		Limit:  pagination.Limit,
		Offset: pagination.Offset,
	})
	if err != nil {
		h.RespondInternalError(w, r)
		return
	}

	isAdmin, _ := h.PermissionService.IsSystemAdmin(user.ID)

	// Map to response DTOs
	response := make([]UserResponse, len(users))
	for i, u := range users {
		if isAdmin {
			response[i] = mapUserToResponse(&u)
		} else {
			response[i] = mapUserToLimitedResponse(&u)
		}
	}

	h.RespondPaginated(w, response, pagination, total)
}

// Get handles GET /rest/api/v1/users/{id}
//
// @Summary      Get a user by ID
// @Description  Callers receive the full record for themselves or any user when system-admin; otherwise sensitive fields (email, timezone, language) are omitted.
// @Tags         users
// @Produce      json
// @Security     BearerAuth
// @Param        id   path      int  true  "User ID"
// @Success      200  {object}  handlers.UserResponse
// @Failure      400  {object}  handlers.ErrorResponse  "Invalid user ID"
// @Failure      401  {object}  handlers.ErrorResponse
// @Failure      403  {object}  handlers.ErrorResponse  "Token lacks the users:read scope"
// @Failure      404  {object}  handlers.ErrorResponse  "User not found"
// @Failure      500  {object}  handlers.ErrorResponse
// @Router       /users/{id} [get]
func (h *UserHandler) Get(w http.ResponseWriter, r *http.Request) {
	user, ok := h.RequireAuth(w, r)
	if !ok {
		return
	}

	id, ok := h.ParsePathID(w, r, "id", "user ID")
	if !ok {
		return
	}

	u, err := h.userSvc.GetByID(id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			h.RespondError(w, r, restapi.ErrUserNotFound)
			return
		}
		h.RespondInternalError(w, r)
		return
	}

	isAdmin, _ := h.PermissionService.IsSystemAdmin(user.ID)
	if user.ID == id || isAdmin {
		h.RespondOK(w, mapUserToResponse(u))
	} else {
		h.RespondOK(w, mapUserToLimitedResponse(u))
	}
}

// GetCurrent handles GET /rest/api/v1/users/me
//
// @Summary      Get the authenticated user
// @Description  Returns the full user record for the bearer-token's owning user.
// @Tags         users
// @Produce      json
// @Security     BearerAuth
// @Success      200  {object}  handlers.UserResponse
// @Failure      401  {object}  handlers.ErrorResponse
// @Failure      403  {object}  handlers.ErrorResponse  "Token lacks the users:read scope"
// @Failure      500  {object}  handlers.ErrorResponse
// @Router       /users/me [get]
func (h *UserHandler) GetCurrent(w http.ResponseWriter, r *http.Request) {
	user, ok := h.RequireAuth(w, r)
	if !ok {
		return
	}

	u, err := h.userSvc.GetByID(user.ID)
	if err != nil {
		h.RespondInternalError(w, r)
		return
	}

	h.RespondOK(w, mapUserToResponse(u))
}

// GetAssignableForWorkspace handles GET /rest/api/v1/workspaces/{id}/assignable-users
//
// @Summary      List assignable users for a workspace
// @Description  Returns active users who hold a workspace grant (an explicit user or group role, or the open-workspace Everyone fallback), plus only agents with a ready workspace binding. Bare system-admin reach is not a grant, so instance admins appear only where they hold a role. Unlike /users this needs no global user.list permission. Sensitive fields (email, timezone, language) are always stripped. Shared by assignment and mention pickers.
// @Tags         users
// @Produce      json
// @Security     BearerAuth
// @Param        id   path      int  true  "Workspace ID"
// @Success      200  {array}   handlers.UserResponse
// @Failure      401  {object}  handlers.ErrorResponse
// @Failure      403  {object}  handlers.ErrorResponse  "Token lacks the users:read scope"
// @Failure      404  {object}  handlers.ErrorResponse  "Workspace not found or not accessible"
// @Failure      500  {object}  handlers.ErrorResponse
// @Router       /workspaces/{id}/assignable-users [get]
func (h *UserHandler) GetAssignableForWorkspace(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.RequireWorkspaceViewAccess(w, r)
	if !ok {
		return
	}

	users, err := h.workspaceUsers.List(r.Context(), workspaceID)
	if err != nil {
		h.RespondInternalError(w, r)
		return
	}

	response := make([]UserResponse, len(users))
	for i := range users {
		response[i] = mapUserToLimitedResponse(&users[i])
	}
	h.RespondOK(w, response)
}

// mapUserToLimitedResponse converts a models.User to UserResponse with sensitive fields stripped
func mapUserToLimitedResponse(u *models.User) UserResponse {
	return UserResponse{
		ID:            u.ID,
		Username:      u.Username,
		FirstName:     u.FirstName,
		LastName:      u.LastName,
		FullName:      u.FullName,
		IsActive:      u.IsActive,
		IsAgent:       u.IsAgent,
		AgentPresence: u.AgentPresence,
		AvatarURL:     u.AvatarURL,
		CreatedAt:     u.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
}

// mapUserToResponse converts a models.User to UserResponse
func mapUserToResponse(u *models.User) UserResponse {
	return UserResponse{
		ID:        u.ID,
		Email:     u.Email,
		Username:  u.Username,
		FirstName: u.FirstName,
		LastName:  u.LastName,
		FullName:  u.FullName,
		IsActive:  u.IsActive,
		IsAgent:   u.IsAgent,
		AvatarURL: u.AvatarURL,
		Timezone:  u.Timezone,
		Language:  u.Language,
		CreatedAt: u.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
}
