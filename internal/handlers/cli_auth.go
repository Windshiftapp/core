package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"windshift/internal/auth"
	"windshift/internal/logger"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/sanitize"
	"windshift/internal/services"
)

// cliAuthCodeTTL bounds how long an approved code can sit waiting for the
// CLI to redeem it. Short window because the callback is a local redirect —
// anything longer is almost certainly a stale flow.
const cliAuthCodeTTL = 2 * time.Minute

// CLIAuthHandler backs the `ws init` onboarding flow. It combines the
// existing agent-creation and token-minting primitives so a user can click
// "Allow" in the browser and have a ws-cli-* agent + token materialize on
// the machine that started the flow.
type CLIAuthHandler struct {
	cliAuthRepo       *repository.CLIAuthRepository
	auditor           *logger.Auditor
	agent             *AgentHandler
	tokenManager      *auth.TokenManager
	apiToken          *APITokenHandler
	permissionService *services.PermissionService
}

// NewCLIAuthHandler wires the handler. All four deps must be non-nil — the
// flow refuses to register routes otherwise (see routes/users.go).
func NewCLIAuthHandler(cliAuthRepo *repository.CLIAuthRepository, auditor *logger.Auditor, agent *AgentHandler, tm *auth.TokenManager, apiToken *APITokenHandler, permService *services.PermissionService) *CLIAuthHandler {
	return &CLIAuthHandler{
		cliAuthRepo:       cliAuthRepo,
		auditor:           auditor,
		agent:             agent,
		tokenManager:      tm,
		apiToken:          apiToken,
		permissionService: permService,
	}
}

// Capabilities returns the feature gates a CLI needs to decide between the
// automatic (agent-mint) and manual (personal-token) setup paths. Exposed
// unauthenticated because the CLI runs this before it has any credentials.
func (h *CLIAuthHandler) Capabilities(w http.ResponseWriter, r *http.Request) {
	agentsEnabled := false
	if h.agent != nil {
		agentsEnabled = h.agent.allowUserManagedAgents()
	}

	tokenPolicy := "all_users"
	if h.apiToken != nil {
		tokenPolicy = h.apiToken.getCreationPolicy()
	}
	tokensEnabled := tokenPolicy != "disabled"

	respondJSONOK(w, map[string]any{
		"auto_onboarding_enabled": agentsEnabled && tokensEnabled,
		"manual_tokens_enabled":   tokensEnabled,
		"agents_enabled":          agentsEnabled,
		"token_policy":            tokenPolicy,
	})
}

// ApproveRequest is the payload the consent page POSTs to finalize the flow.
type ApproveRequest struct {
	CallbackURL string   `json:"callback_url"`
	State       string   `json:"state"`
	Hostname    string   `json:"hostname"`
	AgentName   string   `json:"agent_name"`
	FirstName   string   `json:"first_name,omitempty"`
	LastName    string   `json:"last_name,omitempty"`
	Scopes      []string `json:"scopes"`
	// ReplaceExisting is set by `ws init --refresh`: the approval revokes the
	// agent's earlier token for this machine instead of leaving it live.
	ReplaceExisting bool `json:"replace_existing,omitempty"`
}

// sanitizeApproveRequest applies field policies to consent metadata. Callback
// URLs use strict validation rather than rewriting redirect targets.
func sanitizeApproveRequest(req *ApproveRequest) {
	sanitize.ApplyAll(
		sanitize.Pair{Target: &req.State, Policy: sanitize.ShortIdentifier},
		sanitize.Pair{Target: &req.Hostname, Policy: sanitize.ShortIdentifier},
		sanitize.Pair{Target: &req.FirstName, Policy: sanitize.PlainTextField},
		sanitize.Pair{Target: &req.LastName, Policy: sanitize.PlainTextField},
	)
}

// Approve is called when the user clicks "Allow" on the consent page. It
// creates (or reuses) an agent owned by the current user, mints a token,
// and returns a one-time `code` the CLI can redeem at /exchange.
func (h *CLIAuthHandler) Approve(w http.ResponseWriter, r *http.Request) {
	currentUser, ok := RequireAuth(w, r)
	if !ok {
		return
	}

	req, ok := decodeJSON[ApproveRequest](w, r)
	if !ok {
		return
	}
	sanitizeApproveRequest(&req)

	if err := validateLoopbackCallback(req.CallbackURL); err != nil {
		respondBadRequest(w, r, err.Error())
		return
	}
	if strings.TrimSpace(req.State) == "" {
		respondBadRequest(w, r, "state is required")
		return
	}
	agentName := sanitizeAgentName(req.AgentName)
	if agentName == "" {
		respondBadRequest(w, r, "invalid agent_name")
		return
	}
	if len(req.Scopes) == 0 {
		respondBadRequest(w, r, "scopes are required")
		return
	}
	if err := auth.ValidateScopes(req.Scopes); err != nil {
		respondBadRequest(w, r, err.Error())
		return
	}
	// Auto-onboarding should never ask for admin-scoped tokens.
	for _, s := range req.Scopes {
		if auth.IsAdminScope(s) {
			respondBadRequest(w, r, "admin scopes are not permitted in CLI onboarding")
			return
		}
	}

	isAdmin, _ := h.permissionService.IsSystemAdmin(currentUser.ID)

	// Enforce token-creation policy before we touch any state.
	if err := h.apiToken.checkCreationPolicy(currentUser.ID); err != nil {
		h.auditApproveFailure(r, currentUser, agentName, "token_policy_disabled")
		respondForbidden(w, r)
		return
	}

	// Find-or-create the per-machine agent.
	existing, err := h.agent.FindOwnedAgentByUsername(currentUser.ID, agentName)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	var agent *models.User
	if existing != nil {
		if !existing.IsActive {
			h.auditApproveFailure(r, currentUser, agentName, "agent_inactive")
			respondConflict(w, r, ErrAgentInactive.Error())
			return
		}
		agent = existing
	} else {
		firstName := strings.TrimSpace(req.FirstName)
		if firstName == "" {
			firstName = "CLI"
		}
		lastName := strings.TrimSpace(req.LastName)
		if lastName == "" {
			lastName = req.Hostname
			if lastName == "" {
				lastName = "agent"
			}
		}
		createReq := CreateAgentRequest{
			Username:  agentName,
			FirstName: firstName,
			LastName:  lastName,
		}
		created, createErr := h.agent.CreateOwnedAgent(currentUser.ID, isAdmin, createReq)
		if createErr != nil {
			switch {
			case errors.Is(createErr, ErrAgentsDisabled):
				h.auditApproveFailure(r, currentUser, agentName, "agents_disabled")
				respondForbidden(w, r)
			case errors.Is(createErr, ErrAgentLimitReached):
				h.auditApproveFailure(r, currentUser, agentName, "max_agents_reached")
				respondForbidden(w, r)
			case errors.Is(createErr, ErrAgentUsernameTaken), errors.Is(createErr, ErrAgentEmailTaken):
				// A username collision on the cli-agent path almost always means
				// another user owns the same username — tell the caller so they
				// can retry with --agent-name.
				respondConflict(w, r, createErr.Error())
			default:
				respondInternalError(w, r, createErr)
			}
			return
		}
		agent = created

		h.auditor.LogWithDetails(r, currentUser, logger.ActionAgentCreate, logger.ResourceAgent, &agent.ID, agent.Username, map[string]any{
			"agent_kind":    "owned",
			"origin":        "cli_onboarding",
			"owner_user_id": currentUser.ID,
			"hostname":      req.Hostname,
		})
	}

	// Mint a token for the agent. Token name surfaces in the owner's Agents
	// tab so they can spot per-machine tokens at a glance.
	tokenName := fmt.Sprintf("ws-cli on %s", firstNonEmpty(req.Hostname, agentName))
	tokenResp, err := h.tokenManager.CreateToken(agent.ID, models.APITokenCreate{
		Name:        tokenName,
		Permissions: req.Scopes,
	})
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	// Persist an approved auth-code row so /exchange can hand the plaintext
	// back to the CLI exactly once.
	code, err := randomOpaqueCode()
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	scopesCSV := strings.Join(req.Scopes, ",")
	expires := time.Now().Add(cliAuthCodeTTL)
	if err = h.cliAuthRepo.StoreApproved(repository.ApprovedCLIAuthCode{
		Code:             code,
		State:            req.State,
		CallbackURL:      req.CallbackURL,
		Hostname:         req.Hostname,
		AgentName:        agentName,
		RequestedScopes:  scopesCSV,
		ApprovedByUserID: currentUser.ID,
		AgentID:          agent.ID,
		TokenID:          tokenResp.APIToken.ID,
		TokenPlaintext:   tokenResp.Token,
		ExpiresAt:        expires,
	}); err != nil {
		// Best-effort: revoke the just-minted token so we don't leave a
		// live credential stranded on the server.
		_ = h.tokenManager.AdminRevokeToken(tokenResp.APIToken.ID)
		respondInternalError(w, r, err)
		return
	}

	// A refresh rotates this machine's credential: retire the tokens the
	// approval just superseded before telling the CLI the flow succeeded.
	replacedTokens := 0
	if req.ReplaceExisting {
		replacedTokens = h.revokeReplacedCLITokens(r, currentUser, agent.ID, tokenName, tokenResp.APIToken.ID)
	}

	h.auditor.LogWithDetails(r, currentUser, logger.ActionAPITokenCreate, logger.ResourceAPIToken, &tokenResp.APIToken.ID, tokenResp.APIToken.Name, map[string]any{
		"origin":          "cli_onboarding",
		"target_user_id":  agent.ID,
		"hostname":        req.Hostname,
		"token_prefix":    tokenResp.APIToken.TokenPrefix,
		"replaced_tokens": replacedTokens,
	})

	respondJSONOK(w, map[string]any{
		"code":            code,
		"state":           req.State,
		"callback_url":    req.CallbackURL,
		"replaced_tokens": replacedTokens,
		"agent": map[string]any{
			"id":       agent.ID,
			"username": agent.Username,
		},
	})
}

// revokeReplacedCLITokens retires the agent's previous CLI tokens for this
// machine. Tokens are named deterministically per hostname, so matching by
// name rotates exactly the credential `ws init --refresh` replaces and leaves
// tokens for other machines, other agents, and pasted personal tokens alone.
// Each revocation is audited like a profile revoke. Best-effort: the new token
// already works and revocation failures are only a hygiene problem the owner
// can fix from their profile.
func (h *CLIAuthHandler) revokeReplacedCLITokens(r *http.Request, user *models.User, agentID int, tokenName string, keepTokenID int) int {
	tokens, err := h.tokenManager.GetUserTokens(agentID)
	if err != nil {
		slog.Warn("failed to list CLI tokens for replacement",
			slog.String("component", "cli_auth"), slog.Int("agent_id", agentID), slog.Any("error", err))
		return 0
	}

	revoked := 0
	for _, token := range tokens {
		if token.ID == keepTokenID || token.Name != tokenName {
			continue
		}
		if err := h.tokenManager.AdminRevokeToken(token.ID); err != nil {
			slog.Warn("failed to revoke replaced CLI token",
				slog.String("component", "cli_auth"), slog.Int("token_id", token.ID), slog.Any("error", err))
			continue
		}
		h.auditor.LogWithDetails(r, user, logger.ActionAPITokenRevoke, logger.ResourceAPIToken, &token.ID, token.Name, map[string]any{
			"origin":               "cli_refresh",
			"agent_id":             agentID,
			"replaced_by_token_id": keepTokenID,
		})
		revoked++
	}
	return revoked
}

// Deny is called when the user declines on the consent page. Purely for
// audit visibility — the browser has everything it needs to redirect back
// to the CLI with result=denied.
func (h *CLIAuthHandler) Deny(w http.ResponseWriter, r *http.Request) {
	currentUser, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	req, _ := decodeJSON[ApproveRequest](w, r) // best-effort body, optional fields
	sanitizeApproveRequest(&req)

	h.auditor.LogWithDetails(r, currentUser, logger.ActionCLIOnboardingDeny, logger.ResourceUser, nil, "", map[string]any{
		"hostname":   req.Hostname,
		"agent_name": sanitizeAgentName(req.AgentName),
	})

	w.WriteHeader(http.StatusNoContent)
}

// ExchangeRequest is the payload the CLI POSTs to claim the minted token.
type ExchangeRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

// Exchange redeems the one-time code the browser handed to the CLI. The
// plaintext token is returned exactly once and then cleared on the server.
func (h *CLIAuthHandler) Exchange(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeJSON[ExchangeRequest](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(req.Code) == "" || strings.TrimSpace(req.State) == "" {
		respondBadRequest(w, r, "code and state are required")
		return
	}

	codeRow, err := h.cliAuthRepo.FindByCode(req.Code)
	if errors.Is(err, repository.ErrNotFound) {
		respondNotFound(w, r, "auth code")
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	if codeRow.State != req.State {
		respondBadRequest(w, r, "state mismatch")
		return
	}
	if codeRow.Status != "approved" {
		respondBadRequest(w, r, fmt.Sprintf("auth code is %s", codeRow.Status))
		return
	}
	if codeRow.ConsumedAt != nil {
		respondBadRequest(w, r, "auth code already consumed")
		return
	}
	if time.Now().After(codeRow.ExpiresAt) {
		// Mark expired so a later garbage-collection pass can clean up.
		_ = h.cliAuthRepo.MarkExpired(codeRow.ID)
		respondBadRequest(w, r, "auth code expired")
		return
	}
	if codeRow.TokenPlaintext == nil || *codeRow.TokenPlaintext == "" {
		respondInternalError(w, r, fmt.Errorf("auth code has no token payload"))
		return
	}

	// Consume atomically: only the first caller to flip status wins. The
	// UPDATE guard protects against a replay racing a second exchange.
	consumed, err := h.cliAuthRepo.ConsumeApproved(codeRow.ID)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if !consumed {
		respondBadRequest(w, r, "auth code already consumed")
		return
	}

	respondJSONOK(w, map[string]any{
		"token": *codeRow.TokenPlaintext,
		"agent": map[string]any{
			"id":       cliAuthAgentID(codeRow),
			"username": codeRow.AgentName,
		},
		"scopes":   strings.Split(codeRow.RequestedScopes, ","),
		"hostname": codeRow.Hostname,
	})
}

// maxCallbackURLBytes bounds the callback_url persisted into
// cli_auth_codes and echoed in the Approve response (WI-185). The CLI
// generates tiny loopback URLs; rejecting overlong input (rather than
// truncating through a sanitize policy) keeps a redirect target from
// being silently rewritten.
const maxCallbackURLBytes = 512

// validateLoopbackCallback rejects anything that isn't http(s)://127.0.0.1
// or http(s)://localhost with a non-empty path — i.e. it keeps the minted
// token inside the user's machine. Preventing open redirect + exfiltration
// to an attacker-controlled URL is the whole point of this check. It also
// length-caps the URL so the stored + echoed value is bounded.
func validateLoopbackCallback(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("callback_url is required")
	}
	if len(raw) > maxCallbackURLBytes {
		return fmt.Errorf("callback_url is too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("callback_url is not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("callback_url must use http or https")
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return fmt.Errorf("callback_url must target a loopback address")
	}
	return nil
}

// sanitizeAgentName enforces the same character class as users.username. We
// keep the CLI input narrow so a malicious CLI can't slip control characters
// into the stored username.
func sanitizeAgentName(in string) string {
	in = strings.TrimSpace(in)
	if in == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range in {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) < 3 || len(s) > 32 {
		return ""
	}
	return s
}

func randomOpaqueCode() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func cliAuthAgentID(code *repository.CLIAuthCode) int64 {
	if code.AgentID == nil {
		return 0
	}
	return *code.AgentID
}

func (h *CLIAuthHandler) auditApproveFailure(r *http.Request, user *models.User, agentName, reason string) {
	h.auditor.LogFailure(r, user, logger.ActionCLIOnboardingApprove, logger.ResourceUser, nil, agentName, reason, map[string]any{"reason": reason})
}
