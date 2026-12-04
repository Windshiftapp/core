package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"windshift/internal/database"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/services"
)

const (
	setupWizardStepSourceControl = "source_control"
	setupWizardStepWorkspace     = "workspace"
	setupWizardStepDone          = "done"
)

type setupWizardProvider struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Slug         string `json:"slug"`
	HTMLURL      string `json:"html_url,omitempty"`
	AccountLogin string `json:"account_login,omitempty"`
	AppID        string `json:"github_app_id,omitempty"`
	Installed    bool   `json:"installed"`
}

type setupWizardState struct {
	Pending          bool                 `json:"pending"`
	Step             string               `json:"step"`
	WorkspaceID      int                  `json:"workspace_id,omitempty"`
	RepositoryIDs    []string             `json:"repository_ids,omitempty"`
	RepositoryIDsSet bool                 `json:"repository_ids_set"`
	GitHubProvider   *setupWizardProvider `json:"github_provider,omitempty"`
}

type setupWizardUpdate struct {
	NextStep      string   `json:"next_step"`
	RepositoryIDs []string `json:"repository_ids"`
}

// setupWorkspaceCreator is the workspace application service used by the
// setup assistant. It owns sanitization, permission checks, audit, and the
// creation transaction.
type setupWorkspaceCreator interface {
	Create(ctx context.Context, actor services.AuditActor, params services.CreateWorkspaceParams) (*models.Workspace, error)
}

// SetWorkspaceCreator wires the workspace application service used by the
// setup assistant's create operation.
func (h *SetupHandler) SetWorkspaceCreator(creator setupWorkspaceCreator) {
	h.workspaceCreator = creator
}

type setupWorkspaceRequest struct {
	Name        string `json:"name"`
	Key         string `json:"key"`
	Description string `json:"description"`
}

// errSetupWorkspaceClaimed tells a concurrent finish request that another
// request already owns the setup workspace; the loser rolls back its own
// creation and reports the winner's ID.
var errSetupWorkspaceClaimed = errors.New("setup workspace already claimed")

// writeSetupWorkspaceIDTx claims the wizard marker only while it is empty. A
// concurrent creation that loses the claim sees zero affected rows and rolls
// back its workspace instead of overwriting the winner.
func writeSetupWorkspaceIDTx(ctx context.Context, tx database.Tx, workspaceID int) error {
	result, err := tx.ExecContext(ctx, `
		INSERT INTO system_settings (key, value, value_type, description, category)
		VALUES ('setup_workspace_id', ?, 'string', 'Workspace created by the setup assistant', 'setup')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP
		WHERE system_settings.value IS NULL OR system_settings.value = ''
	`, strconv.Itoa(workspaceID))
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return errSetupWorkspaceClaimed
	}
	return nil
}

func (h *SetupHandler) setupWorkspaceID() (int, error) {
	raw, err := h.settingString("setup_workspace_id", "")
	if err != nil {
		return 0, err
	}
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid setup workspace id %q: %w", raw, err)
	}
	if id <= 0 {
		return 0, fmt.Errorf("invalid setup workspace id %q", raw)
	}
	return id, nil
}

func (h *SetupHandler) setupWorkspaceExists(id int) bool {
	var exists bool
	if err := h.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM workspaces WHERE id = ?)", id).Scan(&exists); err != nil {
		return false
	}
	return exists
}

// CreateSetupWizardWorkspace creates the setup assistant's workspace and
// records its ID in the same transaction. A retried request or one whose
// response was lost returns the wizard-owned workspace instead of creating
// another one. A duplicate key that has no wizard marker is refused rather
// than adopted.
func (h *SetupHandler) CreateSetupWizardWorkspace(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	if h.workspaceCreator == nil {
		respondInternalError(w, r, errors.New("setup workspace creator is not configured"))
		return
	}
	if id, err := h.setupWorkspaceID(); err != nil {
		respondInternalError(w, r, err)
		return
	} else if id > 0 && h.setupWorkspaceExists(id) {
		respondJSONOK(w, map[string]any{"id": id})
		return
	}

	req, ok := decodeJSON[setupWorkspaceRequest](w, r)
	if !ok {
		return
	}
	active := true
	workspace, err := h.workspaceCreator.Create(r.Context(), services.AuditActor{
		UserID: user.ID, Username: user.Username,
	}, services.CreateWorkspaceParams{
		Name: req.Name, Key: req.Key, Description: req.Description, Active: &active,
		AfterCreateTx: writeSetupWorkspaceIDTx,
	})
	if err != nil {
		if errors.Is(err, errSetupWorkspaceClaimed) {
			if id, readErr := h.setupWorkspaceID(); readErr == nil && id > 0 && h.setupWorkspaceExists(id) {
				respondJSONOK(w, map[string]any{"id": id})
				return
			}
			respondInternalError(w, r, err)
			return
		}
		if errors.Is(err, repository.ErrDuplicateEntry) {
			if id, readErr := h.setupWorkspaceID(); readErr == nil && id > 0 && h.setupWorkspaceExists(id) {
				respondJSONOK(w, map[string]any{"id": id})
				return
			}
			respondConflict(w, r, "A workspace with this key already exists")
			return
		}
		if errors.Is(err, services.ErrWorkspaceMutationForbidden) {
			respondForbidden(w, r)
			return
		}
		if errors.Is(err, services.ErrWorkspaceMutationInvalid) {
			respondValidationError(w, r, err.Error())
			return
		}
		respondInternalError(w, r, err)
		return
	}
	respondJSONCreated(w, workspace)
}

func (h *SetupHandler) settingString(key, fallback string) (string, error) {
	value, ok, err := h.settings.GetValue(key)
	if err != nil {
		return "", err
	}
	if !ok {
		return fallback, nil
	}
	return value, nil
}

func (h *SetupHandler) writeSetting(key, value string) error {
	return h.settings.Upsert(key, value, "string", "Post-setup assistant state", "setup")
}

// GetSetupWizardState exposes the post-authentication continuation of the
// setup assistant. Upgraded installs have no pending state and get pending=false.
func (h *SetupHandler) GetSetupWizardState(w http.ResponseWriter, r *http.Request) {
	completedRaw, err := h.settingString("setup_wizard_completed", "true")
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	state := setupWizardState{Pending: !strings.EqualFold(completedRaw, "true"), Step: setupWizardStepSourceControl}
	if !state.Pending {
		respondJSONOK(w, state)
		return
	}

	if step, stepErr := h.settingString("setup_wizard_step", setupWizardStepSourceControl); stepErr == nil && step != "" {
		state.Step = step
	}
	if raw, ok, repoErr := h.settings.GetValue("setup_github_repo_ids"); repoErr == nil && ok {
		var ids []string
		if json.Unmarshal([]byte(raw), &ids) == nil {
			state.RepositoryIDs = ids
			state.RepositoryIDsSet = true
		}
	}
	if workspaceIDRaw, wsErr := h.settingString("setup_workspace_id", ""); wsErr == nil {
		if workspaceID, convErr := strconv.Atoi(workspaceIDRaw); convErr == nil && workspaceID > 0 {
			state.WorkspaceID = workspaceID
		}
	}

	providerIDRaw, err := h.settingString("setup_github_provider_id", "")
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	providerID, err := strconv.Atoi(providerIDRaw)
	if err != nil || providerID <= 0 {
		respondJSONOK(w, state)
		return
	}

	p, err := h.githubRepo.Get(r.Context(), providerID)
	if errors.Is(err, repository.ErrNotFound) {
		respondJSONOK(w, state)
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	state.GitHubProvider = &setupWizardProvider{
		ID:           p.ID,
		Name:         p.Name,
		Slug:         p.Slug,
		HTMLURL:      p.HTMLURL,
		AccountLogin: p.InstallationLogin,
		AppID:        p.AppID,
		Installed:    p.InstallationID != "",
	}
	respondJSONOK(w, state)
}

// UpdateSetupWizardState advances or completes the continuation wizard.
func (h *SetupHandler) UpdateSetupWizardState(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeJSON[setupWizardUpdate](w, r)
	if !ok {
		return
	}
	switch req.NextStep {
	case setupWizardStepSourceControl, setupWizardStepWorkspace, setupWizardStepDone:
	default:
		respondValidationError(w, r, "next_step must be source_control, workspace, or done")
		return
	}

	if req.NextStep == setupWizardStepDone {
		if err := h.writeSetting("setup_wizard_completed", "true"); err != nil {
			respondInternalError(w, r, err)
			return
		}
		if err := h.writeSetting("setup_wizard_step", setupWizardStepDone); err != nil {
			respondInternalError(w, r, err)
			return
		}
	} else {
		if err := h.writeSetting("setup_wizard_completed", "false"); err != nil {
			respondInternalError(w, r, err)
			return
		}
		if err := h.writeSetting("setup_wizard_step", req.NextStep); err != nil {
			respondInternalError(w, r, err)
			return
		}
	}
	if req.NextStep != setupWizardStepDone && req.RepositoryIDs != nil {
		raw, err := json.Marshal(req.RepositoryIDs)
		if err != nil {
			respondInternalError(w, r, err)
			return
		}
		if err := h.writeSetting("setup_github_repo_ids", string(raw)); err != nil {
			respondInternalError(w, r, err)
			return
		}
	}
	respondJSONOK(w, map[string]any{"success": true, "step": req.NextStep})
}
