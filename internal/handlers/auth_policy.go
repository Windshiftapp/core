package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"windshift/internal/database"
	"windshift/internal/logger"
	"windshift/internal/services"
	"windshift/internal/utils"
)

// AuthPolicy represents the authentication policy configuration
type AuthPolicy string

const (
	// AuthPolicyPassword allows password authentication (default); configured SSO remains available.
	AuthPolicyPassword AuthPolicy = "password"
	// AuthPolicyPasswordPasskey2FA requires password + passkey 2FA (when no SSO configured)
	AuthPolicyPasswordPasskey2FA AuthPolicy = "password_passkey_2fa"
	// AuthPolicyPasskeyOnly is passkey-only, password becomes enrollment-only credential
	AuthPolicyPasskeyOnly AuthPolicy = "passkey_only"
	// AuthPolicySSOPrimary requires SSO, password disabled (requires SSO configured)
	AuthPolicySSOPrimary AuthPolicy = "sso_primary"
)

// AuthPolicyConfig represents the full authentication policy configuration
type AuthPolicyConfig struct {
	Policy           AuthPolicy `json:"policy"`
	PreviewMode      bool       `json:"preview_mode"`
	EnabledAt        *time.Time `json:"enabled_at,omitempty"`
	SSOConfigured    bool       `json:"sso_configured"`
	PasskeyRequired  bool       `json:"passkey_required"`   // Derived from policy
	FallbackEnabled  bool       `json:"fallback_enabled"`   // Whether admin fallback is enabled (via --enable-fallback)
	HidePasswordForm bool       `json:"hide_password_form"` // True if fallback disabled + restrictive policy
}

// AuthPolicyStats contains statistics for auth policy planning
type AuthPolicyStats struct {
	TotalUsers          int `json:"total_users"`
	UsersWithPasskey    int `json:"users_with_passkey"`
	UsersWithoutPasskey int `json:"users_without_passkey"`
	SSOUsers            int `json:"sso_users"`
	SystemAdmins        int `json:"system_admins"`
	AdminsWithPasskey   int `json:"admins_with_passkey"`
}

// AffectedUser represents a user who would be affected by the policy change
type AffectedUser struct {
	ID         int    `json:"id"`
	Email      string `json:"email"`
	Username   string `json:"username"`
	FullName   string `json:"full_name"`
	HasPasskey bool   `json:"has_passkey"`
	HasSSO     bool   `json:"has_sso"`
	IsAdmin    bool   `json:"is_admin"`
}

// AffectedUsersPage is one bounded page of the affected-users listing.
type AffectedUsersPage struct {
	Users      []AffectedUser `json:"users"`
	TotalCount int            `json:"total_count"`
	HasMore    bool           `json:"has_more"`
	NextCursor string         `json:"next_cursor"`
}

// AuthPolicyHandler handles authentication policy endpoints
type AuthPolicyHandler struct {
	db              database.Database
	fallbackEnabled bool // Whether admin fallback is enabled via --enable-fallback flag
	passkeyEnabled  bool // Whether WebAuthn ceremonies are configured for this installation
	userService     *services.UserReadService
	auditor         *logger.Auditor
}

// SetPasskeyEnabled records whether this installation can run WebAuthn
// ceremonies at all. Installations whose relying party cannot be derived run
// without a WebAuthn handler, and the login page must not offer passkeys there.
func (h *AuthPolicyHandler) SetPasskeyEnabled(enabled bool) {
	h.passkeyEnabled = enabled
}

// NewAuthPolicyHandlerWithFallback creates a new authentication policy handler with explicit fallback setting
func NewAuthPolicyHandlerWithFallback(db database.Database, fallbackEnabled bool, auditor *logger.Auditor) *AuthPolicyHandler {
	return &AuthPolicyHandler{db: db, fallbackEnabled: fallbackEnabled, userService: services.NewUserReadService(db), auditor: auditor}
}

// GetAuthPolicy returns the current authentication policy configuration
func (h *AuthPolicyHandler) GetAuthPolicy(w http.ResponseWriter, r *http.Request) {
	config := AuthPolicyConfig{
		Policy:      AuthPolicyPassword, // Default
		PreviewMode: false,
	}

	// Get auth_policy setting
	var value string
	err := h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy'").Scan(&value)
	if err == nil && value != "" {
		config.Policy = AuthPolicy(value)
	}

	// Get preview mode setting
	err = h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy_preview'").Scan(&value)
	if err == nil {
		config.PreviewMode = strings.EqualFold(value, "true")
	}

	// Get enabled_at timestamp
	err = h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy_enabled_at'").Scan(&value)
	if err == nil && value != "" {
		t, parseErr := time.Parse(time.RFC3339, value)
		if parseErr == nil {
			config.EnabledAt = &t
		}
	}

	// Check if SSO is configured
	config.SSOConfigured = h.isSSOConfigured()

	// Derive passkey requirement
	config.PasskeyRequired = config.Policy == AuthPolicyPasskeyOnly || config.Policy == AuthPolicyPasswordPasskey2FA

	// Set fallback status
	config.FallbackEnabled = h.fallbackEnabled

	// SSO-primary has no password-based bootstrap. Passkey-only keeps the form
	// visible because a user without a credential may use their password solely
	// to enter the server-restricted first-passkey enrollment flow.
	config.HidePasswordForm = !h.fallbackEnabled && config.Policy == AuthPolicySSOPrimary && !config.PreviewMode

	respondJSONOK(w, config)
}

// UpdateAuthPolicy updates the authentication policy
func (h *AuthPolicyHandler) UpdateAuthPolicy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Policy      AuthPolicy `json:"policy"`
		PreviewMode bool       `json:"preview_mode"`
	}

	if err := newJSONDecoder(w, r).Decode(&req); err != nil {
		respondBadRequest(w, r, "Invalid JSON")
		return
	}

	// Validate policy value
	validPolicies := map[AuthPolicy]bool{
		AuthPolicyPassword:           true,
		AuthPolicyPasswordPasskey2FA: true,
		AuthPolicyPasskeyOnly:        true,
		AuthPolicySSOPrimary:         true,
	}
	if !validPolicies[req.Policy] {
		respondBadRequest(w, r, "Invalid policy value")
		return
	}

	// Validate policy requirements
	ssoConfigured := h.isSSOConfigured()

	// password_passkey_2fa should not be used when SSO is configured (SSO provides 2FA)
	if req.Policy == AuthPolicyPasswordPasskey2FA && ssoConfigured {
		respondBadRequest(w, r, "Password+Passkey 2FA policy is not recommended when SSO is configured")
		return
	}

	// sso_primary requires SSO to be configured
	if req.Policy == AuthPolicySSOPrimary && !ssoConfigured {
		respondBadRequest(w, r, "SSO Primary policy requires SSO to be configured")
		return
	}

	// Verify that every administrator can use the selected login method when
	// emergency password fallback is unavailable.
	if !h.fallbackEnabled && !req.PreviewMode && (req.Policy == AuthPolicyPasskeyOnly || req.Policy == AuthPolicySSOPrimary) {
		adminsWithoutRequiredLogin, err := h.countAdminsWithoutRequiredLogin(req.Policy)
		if err != nil {
			respondInternalError(w, r, err)
			return
		}

		if adminsWithoutRequiredLogin > 0 {
			message := "Cannot enable this policy: some administrators do not have passkeys enrolled. Enable --enable-fallback flag or ensure all admins have passkeys."
			if req.Policy == AuthPolicySSOPrimary {
				message = "Cannot enable SSO Required: some administrators do not have an account linked to an enabled SSO provider. Ask every administrator to sign in with SSO once to link their account, or enable emergency administrator password fallback by restarting the server with --enable-fallback or ENABLE_ADMIN_FALLBACK=true."
			}
			respondBadRequest(w, r, message)
			return
		}
	}

	previousPolicy := h.GetCurrentPolicy()
	previousPreviewMode := h.IsPreviewMode()

	// Update or insert auth_policy
	_ = h.upsertSetting("auth_policy", string(req.Policy), "string", "Authentication policy", "auth")

	// Update preview mode
	previewValue := "false"
	if req.PreviewMode {
		previewValue = "true"
	}
	_ = h.upsertSetting("auth_policy_preview", previewValue, "boolean", "Preview mode for auth policy", "auth")

	// Set enabled_at if transitioning from preview to active or changing policy
	if !req.PreviewMode && req.Policy != AuthPolicyPassword {
		// Check if there's already an enabled_at time
		var existingEnabled string
		err := h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy_enabled_at'").Scan(&existingEnabled)
		if errors.Is(err, sql.ErrNoRows) || existingEnabled == "" {
			_ = h.upsertSetting("auth_policy_enabled_at", time.Now().UTC().Format(time.RFC3339), "string", "When policy was activated", "auth")
		}
	}

	if h.auditor != nil {
		if user := utils.GetCurrentUser(r); user != nil {
			h.auditor.LogWithDetails(r, user, logger.ActionAuthPolicyUpdate, logger.ResourceAuthPolicy, nil, string(req.Policy), map[string]any{
				"previous_policy":       previousPolicy,
				"new_policy":            req.Policy,
				"previous_preview_mode": previousPreviewMode,
				"new_preview_mode":      req.PreviewMode,
				"fallback_enabled":      h.fallbackEnabled,
				"sso_configured":        ssoConfigured,
			})
		}
	}

	// Return updated config
	h.GetAuthPolicy(w, r)
}

// GetAuthPolicyStats returns statistics about users for policy planning
func (h *AuthPolicyHandler) GetAuthPolicyStats(w http.ResponseWriter, r *http.Request) {
	stats := AuthPolicyStats{}

	// Total active users
	if count, err := h.userService.CountActive(); err != nil {
		slog.Warn("failed to get total users count", slog.Any("error", err))
	} else {
		stats.TotalUsers = count
	}

	// Users with at least one active passkey (FIDO credential)
	if err := h.db.QueryRow(`
		SELECT COUNT(*) FROM users u
		WHERE u.is_active = true
		AND EXISTS(SELECT 1 FROM webauthn_credentials wc WHERE wc.user_id = u.id)
	`).Scan(&stats.UsersWithPasskey); err != nil {
		slog.Warn("failed to get passkey users count", slog.Any("error", err))
	}

	stats.UsersWithoutPasskey = stats.TotalUsers - stats.UsersWithPasskey

	// Users with SSO external account linked
	if err := h.db.QueryRow(`
		SELECT COUNT(DISTINCT user_id) FROM user_external_accounts
		WHERE user_id IS NOT NULL
	`).Scan(&stats.SSOUsers); err != nil {
		slog.Warn("failed to get SSO users count", slog.Any("error", err))
	}

	// System admins (users with system.admin global permission - direct OR via group)
	if err := h.db.QueryRow(`
		SELECT COUNT(DISTINCT admin_user_id) FROM (
			SELECT ugp.user_id as admin_user_id
			FROM user_global_permissions ugp
			JOIN permissions gp ON ugp.permission_id = gp.id
			WHERE gp.permission_key = 'system.admin'
			UNION
			SELECT gm.user_id as admin_user_id
			FROM group_members gm
			JOIN groups g ON gm.group_id = g.id
			JOIN group_global_permissions ggp ON gm.group_id = ggp.group_id
			JOIN permissions gp ON ggp.permission_id = gp.id
			WHERE gp.permission_key = 'system.admin'
			AND g.is_active = true
		) AS admins
	`).Scan(&stats.SystemAdmins); err != nil {
		slog.Warn("failed to get system admins count", slog.Any("error", err))
	}

	// Admins with passkeys
	if err := h.db.QueryRow(`
		SELECT COUNT(DISTINCT admin_user_id) FROM (
			SELECT ugp.user_id as admin_user_id
			FROM user_global_permissions ugp
			JOIN permissions gp ON ugp.permission_id = gp.id
			WHERE gp.permission_key = 'system.admin'
			AND EXISTS(SELECT 1 FROM webauthn_credentials wc WHERE wc.user_id = ugp.user_id)
			UNION
			SELECT gm.user_id as admin_user_id
			FROM group_members gm
			JOIN groups g ON gm.group_id = g.id
			JOIN group_global_permissions ggp ON gm.group_id = ggp.group_id
			JOIN permissions gp ON ggp.permission_id = gp.id
			WHERE gp.permission_key = 'system.admin'
			AND g.is_active = true
			AND EXISTS(SELECT 1 FROM webauthn_credentials wc WHERE wc.user_id = gm.user_id)
		) AS admins
	`).Scan(&stats.AdminsWithPasskey); err != nil {
		slog.Warn("failed to get admins with passkey count", slog.Any("error", err))
	}

	respondJSONOK(w, stats)
}

// GetAffectedUsers returns a bounded page of users who would be affected by
// the current policy. Query params: limit (default 50, max 500) and cursor
// (the last email of the previous page). The response carries total_count and
// next_cursor so admins can page through large sets without one unbounded
// response or scan.
func (h *AuthPolicyHandler) GetAffectedUsers(w http.ResponseWriter, r *http.Request) {
	const defaultAffectedLimit = 50
	const maxAffectedLimit = 500

	limit := defaultAffectedLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			limit = parsed
		}
	}
	limit = min(max(limit, 1), maxAffectedLimit)
	cursor := r.URL.Query().Get("cursor")

	// Get current policy
	var policy = AuthPolicyPassword
	var policyStr string
	err := h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy'").Scan(&policyStr)
	if err == nil && policyStr != "" {
		policy = AuthPolicy(policyStr)
	}

	// If policy is just password, no users are affected
	if policy == AuthPolicyPassword {
		respondJSONOK(w, AffectedUsersPage{Users: []AffectedUser{}})
		return
	}

	// Predicate selecting the users the policy would affect
	var affectedPredicate string
	switch policy {
	case AuthPolicyPasskeyOnly, AuthPolicyPasswordPasskey2FA:
		// Users without passkeys (excluding system admins who have fallback)
		affectedPredicate = `NOT EXISTS(SELECT 1 FROM webauthn_credentials wc WHERE wc.user_id = u.id)`
	case AuthPolicySSOPrimary:
		// Users without SSO linked (excluding system admins who have fallback)
		affectedPredicate = `NOT EXISTS(SELECT 1 FROM user_external_accounts sea WHERE sea.user_id = u.id)`
	default:
		respondJSONOK(w, AffectedUsersPage{Users: []AffectedUser{}})
		return
	}

	whereClause := "WHERE u.is_active = true AND " + affectedPredicate
	args := []any{}
	if cursor != "" {
		whereClause += " AND u.email > ?"
		args = append(args, cursor)
	}

	var totalCount int
	if err := h.db.QueryRow("SELECT COUNT(*) FROM users u "+whereClause, args...).Scan(&totalCount); err != nil {
		respondInternalError(w, r, fmt.Errorf("count affected users: %w", err))
		return
	}

	query := `
		SELECT u.id, u.email, u.username, u.first_name, u.last_name,
			EXISTS(SELECT 1 FROM webauthn_credentials wc WHERE wc.user_id = u.id) as has_passkey,
			EXISTS(SELECT 1 FROM user_external_accounts sea WHERE sea.user_id = u.id) as has_sso,
			(
				EXISTS(SELECT 1 FROM user_global_permissions ugp JOIN permissions gp ON ugp.permission_id = gp.id WHERE ugp.user_id = u.id AND gp.permission_key = 'system.admin')
				OR EXISTS(SELECT 1 FROM group_members gm JOIN groups g ON gm.group_id = g.id JOIN group_global_permissions ggp ON gm.group_id = ggp.group_id JOIN permissions gp ON ggp.permission_id = gp.id WHERE gm.user_id = u.id AND gp.permission_key = 'system.admin' AND g.is_active = true)
			) as is_admin
		FROM users u
		` + whereClause + `
		ORDER BY u.email
		LIMIT ?`
	args = append(args, limit)

	rows, err := h.db.Query(query, args...)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	defer func() { _ = rows.Close() }()

	users := []AffectedUser{}
	for rows.Next() {
		var u AffectedUser
		var firstName, lastName string
		if err := rows.Scan(&u.ID, &u.Email, &u.Username, &firstName, &lastName, &u.HasPasskey, &u.HasSSO, &u.IsAdmin); err != nil {
			respondInternalError(w, r, fmt.Errorf("scan affected user: %w", err))
			return
		}
		u.FullName = strings.TrimSpace(firstName + " " + lastName)
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		respondInternalError(w, r, err)
		return
	}

	hasMore := len(users) == limit
	nextCursor := ""
	if hasMore {
		nextCursor = users[len(users)-1].Email
	}
	respondJSONOK(w, AffectedUsersPage{
		Users:      users,
		TotalCount: totalCount,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	})
}

// isSSOConfigured checks if any SSO provider is configured and enabled
func (h *AuthPolicyHandler) isSSOConfigured() bool {
	var count int
	err := h.db.QueryRow("SELECT COUNT(*) FROM sso_providers WHERE enabled = true").Scan(&count)
	return err == nil && count > 0
}

func (h *AuthPolicyHandler) countAdminsWithoutRequiredLogin(policy AuthPolicy) (int, error) {
	const activeAdmins = `
		WITH active_admins AS (
			SELECT ugp.user_id
			FROM user_global_permissions ugp
			JOIN permissions p ON p.id = ugp.permission_id
			JOIN users u ON u.id = ugp.user_id
			WHERE p.permission_key = 'system.admin'
			AND u.is_active = true
			UNION
			SELECT gm.user_id
			FROM group_members gm
			JOIN groups g ON g.id = gm.group_id
			JOIN group_global_permissions ggp ON ggp.group_id = gm.group_id
			JOIN permissions p ON p.id = ggp.permission_id
			JOIN users u ON u.id = gm.user_id
			WHERE p.permission_key = 'system.admin'
			AND g.is_active = true
			AND u.is_active = true
		)
	`

	var query string
	switch policy {
	case AuthPolicyPasskeyOnly:
		query = activeAdmins + `
			SELECT COUNT(*)
			FROM active_admins a
			WHERE NOT EXISTS (
				SELECT 1 FROM webauthn_credentials wc WHERE wc.user_id = a.user_id
			)
		`
	case AuthPolicySSOPrimary:
		query = activeAdmins + `
			SELECT COUNT(*)
			FROM active_admins a
			WHERE NOT EXISTS (
				SELECT 1
				FROM user_external_accounts ea
				JOIN sso_providers sp ON sp.id = ea.provider_id
				WHERE ea.user_id = a.user_id
				AND sp.enabled = true
			)
		`
	default:
		return 0, nil
	}

	var count int
	err := h.db.QueryRow(query).Scan(&count)
	return count, err
}

// upsertSetting updates or inserts a system setting
func (h *AuthPolicyHandler) upsertSetting(key, value, valueType, description, category string) error {
	// Try UPDATE first
	result, err := h.db.ExecWrite(`
		UPDATE system_settings SET value = ?, updated_at = CURRENT_TIMESTAMP
		WHERE key = ?
	`, value, key)
	if err != nil {
		return err
	}

	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		// INSERT if row doesn't exist
		_, err = h.db.ExecWrite(`
			INSERT INTO system_settings (key, value, value_type, description, category, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		`, key, value, valueType, description, category)
		return err
	}
	return nil
}

// GetCurrentPolicy returns the current auth policy (for use by other handlers)
func (h *AuthPolicyHandler) GetCurrentPolicy() AuthPolicy {
	var value string
	err := h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy'").Scan(&value)
	if err != nil || value == "" {
		return AuthPolicyPassword
	}
	return AuthPolicy(value)
}

// IsPreviewMode returns whether preview mode is enabled
func (h *AuthPolicyHandler) IsPreviewMode() bool {
	var value string
	err := h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy_preview'").Scan(&value)
	if err != nil {
		return false
	}
	return strings.EqualFold(value, "true")
}

// PublicPolicyStatus represents the public auth policy status for the login page
type PublicPolicyStatus struct {
	PasswordFirstRequired bool `json:"password_first_required"`
	HidePasswordForm      bool `json:"hide_password_form"` // True if password form should be hidden
	SSOEnabled            bool `json:"sso_enabled"`        // True if SSO is configured
	PasskeyRequired       bool `json:"passkey_required"`   // True if passkey authentication is required
	// PasskeyAvailable reports whether offering passkey sign-in can lead
	// anywhere: WebAuthn must be configured and at least one account must
	// have a passkey enrolled. Login is user-agnostic, so this is the most
	// the page can know before a credential identifies its owner.
	PasskeyAvailable bool `json:"passkey_available"`
}

// GetPublicPolicyStatus returns the auth policy status for the login page (no auth required)
// This endpoint only exposes minimal information needed by the login UI
func (h *AuthPolicyHandler) GetPublicPolicyStatus(w http.ResponseWriter, r *http.Request) {
	status := PublicPolicyStatus{}

	// Get current policy
	var policyStr string
	err := h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy'").Scan(&policyStr)
	policy := AuthPolicyPassword
	if err == nil && policyStr != "" {
		policy = AuthPolicy(policyStr)
	}

	// Check preview mode
	var previewValue string
	err = h.db.QueryRow("SELECT value FROM system_settings WHERE key = 'auth_policy_preview'").Scan(&previewValue)
	previewMode := err == nil && strings.EqualFold(previewValue, "true")

	// Determine if SSO is enabled
	status.SSOEnabled = h.isSSOConfigured()

	// Derive passkey requirement
	status.PasskeyRequired = policy == AuthPolicyPasskeyOnly || policy == AuthPolicyPasswordPasskey2FA
	status.PasswordFirstRequired = policy == AuthPolicyPasswordPasskey2FA && !previewMode

	// Passkey-only retains password solely as a first-passkey enrollment
	// credential, so its form remains available; SSO-primary hides it.
	status.HidePasswordForm = !h.fallbackEnabled && policy == AuthPolicySSOPrimary && !previewMode

	// Discoverable passkey sign-in can only resolve a credential that exists,
	// so the login page suppresses the passkey option until one does.
	status.PasskeyAvailable = h.passkeyEnabled && h.hasAnyEnrolledPasskey()

	respondJSONOK(w, status)
}

// hasAnyEnrolledPasskey reports whether any account that can sign in has a
// passkey on this installation.
func (h *AuthPolicyHandler) hasAnyEnrolledPasskey() bool {
	var exists bool
	err := h.db.QueryRow(`
		SELECT EXISTS(
			SELECT 1
			FROM webauthn_credentials wc
			JOIN users u ON u.id = wc.user_id
			WHERE u.is_active = true AND u.is_agent = false
		)
	`).Scan(&exists)
	if err != nil {
		slog.Warn("failed to check for enrolled passkeys", "error", err)
		return false
	}
	return exists
}

// LogAuditEvent logs an auth policy related event
func (h *AuthPolicyHandler) LogAuditEvent(userID int, eventType, ipAddress, userAgent string, details map[string]any) error {
	policy := h.GetCurrentPolicy()

	// details is JSONB on Postgres / TEXT on SQLite. Empty string isn't valid
	// JSON, so when there's no details we send a Go nil interface (→ NULL).
	var detailsArg any
	if details != nil {
		detailsJSON, err := json.Marshal(details)
		if err == nil {
			detailsArg = string(detailsJSON)
		}
	}

	_, err := h.db.ExecWrite(`
		INSERT INTO auth_policy_audit (user_id, event_type, policy_at_time, ip_address, user_agent, details, created_at)
		VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	`, userID, eventType, string(policy), ipAddress, userAgent, detailsArg)
	return err
}
