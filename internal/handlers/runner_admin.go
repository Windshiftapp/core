package handlers

import (
	"errors"
	"io"
	"net/http"
	"time"

	"windshift/internal/models"
	"windshift/internal/sanitize"
	"windshift/internal/services"
)

func (h *RunnerControlHandler) resolveRunnerPool(w http.ResponseWriter, r *http.Request) (int, bool) {
	if h.registry == nil || h.caps == nil {
		respondServiceUnavailable(w, r, "coding-agent harness is disabled on this server")
		return 0, false
	}
	poolID, ok := requireIDParam(w, r, "capabilityId")
	if !ok {
		return 0, false
	}
	capRow, err := h.caps.GetCapabilityByID(poolID)
	if err != nil || capRow == nil || capRow.CapabilityType != models.CapabilityRunnerPool {
		respondNotFound(w, r, "runner pool")
		return 0, false
	}
	return poolID, true
}

type mintRunnerTokenRequest struct {
	Description string `json:"description"`
	TTLHours    int    `json:"ttl_hours"`
}

const defaultRunnerTokenTTLHours = 24 * 30

type mintRunnerTokenResponse struct {
	Token          string `json:"token"`
	InstallCommand string `json:"install_command"`
	*models.RunnerRegistrationToken
}

// MintRunnerToken returns the newly minted plaintext token and install command.
func (h *RunnerControlHandler) MintRunnerToken(w http.ResponseWriter, r *http.Request) {
	poolID, ok := h.resolveRunnerPool(w, r)
	if !ok {
		return
	}
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	var req mintRunnerTokenRequest
	if err := newJSONDecoder(w, r).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		respondBadRequest(w, r, "invalid request body")
		return
	}
	sanitize.Apply(&req.Description, sanitize.PlainTextField)
	if req.TTLHours < 0 {
		respondBadRequest(w, r, "ttl_hours cannot be negative")
		return
	}
	ttlHours := req.TTLHours
	if ttlHours == 0 {
		ttlHours = defaultRunnerTokenTTLHours
	}
	createdBy := user.ID
	full, tok, err := h.registry.MintRegistrationToken(
		r.Context(), poolID, &createdBy, req.Description, time.Duration(ttlHours)*time.Hour,
	)
	if errors.Is(err, services.ErrRunnerPoolUnavailable) {
		respondConflict(w, r, "runner pool is disabled")
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONCreated(w, mintRunnerTokenResponse{
		Token:                   full,
		InstallCommand:          runnerInstallCommand(apiBaseURLFor(h.baseURL, r), full),
		RunnerRegistrationToken: tok,
	})
}

// ListRunnerTokens includes active, revoked, and expired tokens for the pool.
func (h *RunnerControlHandler) ListRunnerTokens(w http.ResponseWriter, r *http.Request) {
	poolID, ok := h.resolveRunnerPool(w, r)
	if !ok {
		return
	}
	tokens, err := h.registry.ListRegistrationTokens(r.Context(), poolID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if tokens == nil {
		tokens = []*models.RunnerRegistrationToken{}
	}
	respondJSONOK(w, tokens)
}

// RevokeRunnerToken revokes a registration token belonging to the pool.
func (h *RunnerControlHandler) RevokeRunnerToken(w http.ResponseWriter, r *http.Request) {
	poolID, ok := h.resolveRunnerPool(w, r)
	if !ok {
		return
	}
	tokenID, ok := requireIDParam(w, r, "tokenId")
	if !ok {
		return
	}
	tokens, err := h.registry.ListRegistrationTokens(r.Context(), poolID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !containsID(tokenIDs(tokens), tokenID) {
		respondNotFound(w, r, "registration token")
		return
	}
	if err := h.registry.RevokeRegistrationToken(r.Context(), tokenID); err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONOK(w, map[string]any{"id": tokenID, "revoked": true})
}

// ListRunnerInstances includes active and revoked instances for the pool.
func (h *RunnerControlHandler) ListRunnerInstances(w http.ResponseWriter, r *http.Request) {
	poolID, ok := h.resolveRunnerPool(w, r)
	if !ok {
		return
	}
	instances, err := h.registry.ListInstances(r.Context(), poolID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if instances == nil {
		instances = []*models.RunnerInstance{}
	}
	respondJSONOK(w, instances)
}

// RevokeRunnerInstance revokes an instance belonging to the pool.
func (h *RunnerControlHandler) RevokeRunnerInstance(w http.ResponseWriter, r *http.Request) {
	poolID, ok := h.resolveRunnerPool(w, r)
	if !ok {
		return
	}
	instanceID, ok := requireIDParam(w, r, "instanceId")
	if !ok {
		return
	}
	instances, err := h.registry.ListInstances(r.Context(), poolID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !containsID(instanceIDs(instances), instanceID) {
		respondNotFound(w, r, "runner instance")
		return
	}
	if err := h.registry.RevokeInstance(r.Context(), instanceID); err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONOK(w, map[string]any{"id": instanceID, "revoked": true})
}

func tokenIDs(tokens []*models.RunnerRegistrationToken) []int {
	ids := make([]int, len(tokens))
	for i, t := range tokens {
		ids[i] = t.ID
	}
	return ids
}

func instanceIDs(instances []*models.RunnerInstance) []int {
	ids := make([]int, len(instances))
	for i, inst := range instances {
		ids[i] = inst.ID
	}
	return ids
}

func containsID(ids []int, id int) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
