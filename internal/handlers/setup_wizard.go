package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"windshift/internal/repository"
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
	WorkspaceID   int      `json:"workspace_id,omitempty"`
	RepositoryIDs []string `json:"repository_ids"`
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
	if req.WorkspaceID > 0 {
		if err := h.writeSetting("setup_workspace_id", strconv.Itoa(req.WorkspaceID)); err != nil {
			respondInternalError(w, r, err)
			return
		}
	}
	respondJSONOK(w, map[string]any{"success": true, "step": req.NextStep})
}
