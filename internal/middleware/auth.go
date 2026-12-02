// Package middleware provides HTTP middleware components.
package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"windshift/internal/auth"
	"windshift/internal/database"
	"windshift/internal/utils"
)

// AuthMiddleware handles authentication for protected routes
type AuthMiddleware struct {
	sessionManager *auth.SessionManager
	tokenManager   *auth.TokenManager
	db             database.Database
	setupCompleted atomic.Bool       // Thread-safe cached value
	mu             sync.RWMutex      // Protects one-way state transitions
	trust          utils.TrustPolicy // Shared proxy trust policy
}

// NewAuthMiddleware creates a new authentication middleware
func NewAuthMiddleware(sessionManager *auth.SessionManager, tokenManager *auth.TokenManager, db database.Database, trust utils.TrustPolicy, setupCompleted bool) *AuthMiddleware {
	am := &AuthMiddleware{
		sessionManager: sessionManager,
		tokenManager:   tokenManager,
		db:             db,
		trust:          trust,
	}

	// Initialize setup status atomically
	am.setupCompleted.Store(setupCompleted)

	// Log security mode at initialization
	if setupCompleted {
		slog.Info("🔒 Authentication middleware initialized in PRODUCTION mode - authentication required")
	} else {
		slog.Warn("🔓 Authentication middleware initialized in SETUP mode - authentication disabled for initial configuration")
	}

	return am
}

// authResult represents the outcome of an authentication attempt
type authResult struct {
	ctx               context.Context // The context with auth info added (nil if not authenticated)
	authenticated     bool            // Whether authentication succeeded
	authPending       bool            // Valid but narrowly scoped pending-auth session
	errorMessage      string          // Error message (only for bearer token failures)
	shouldClearCookie bool            // Whether to clear the session cookie
}

// tryAuthenticate attempts to authenticate the request using all available methods.
// Returns an authResult indicating the outcome. This method does not write any HTTP response.
// sessionFailure maps a session validation error to the client-facing message
// and whether the session cookie must be discarded. Only a definitive rejection
// clears it: a transient failure (a canceled request or a database hiccup)
// leaves the session intact so the next request can succeed.
func sessionFailure(err error) (message string, clearCookie bool) {
	switch {
	case errors.Is(err, auth.ErrSessionNotFound):
		return "Session not found", true
	case errors.Is(err, auth.ErrSessionExpired):
		return "Session expired", true
	case errors.Is(err, auth.ErrInvalidSession):
		return "Invalid session", true
	}
	return "Authentication failed", false
}

func (am *AuthMiddleware) tryAuthenticate(r *http.Request) authResult {
	clientIP := am.clientIP(r)

	// Try X-Session-Token header (used by TUI/internal services)
	if sessionToken := r.Header.Get("X-Session-Token"); sessionToken != "" {
		session, err := am.sessionManager.ValidateSessionContext(r.Context(), sessionToken, clientIP)
		if err == nil {
			if session.EnrollmentRequired && !isPendingAuthEndpoint(r.URL.Path, session.AuthPendingType) {
				return authResult{authPending: true, errorMessage: "Passkey enrollment or verification required"}
			}
			ctx := context.WithValue(r.Context(), ContextKeySession, session)
			ctx = context.WithValue(ctx, ContextKeyUser, session.User)
			ctx = context.WithValue(ctx, ContextKeyAuthMethod, "session-header")
			ctx = context.WithValue(ctx, ContextKeyCSRFExempt, true)
			return authResult{ctx: ctx, authenticated: true}
		}
		// Fall through to try other auth methods
	}

	// Only bearer REST mounts accept crw_* tokens; accepting them here bypasses scopes.
	authHeader := r.Header.Get("Authorization")
	if strings.HasPrefix(authHeader, "Bearer ") {
		token := strings.TrimPrefix(authHeader, "Bearer ")
		if strings.HasPrefix(token, "crw_") {
			return authResult{errorMessage: "API tokens authenticate only on /rest/api/*"}
		}
	}

	// Cookie and session-header auth are the only session-token transports.
	token, err := am.sessionManager.GetSessionFromRequest(r)
	if err != nil {
		// No session found
		return authResult{}
	}

	session, err := am.sessionManager.ValidateSessionContext(r.Context(), token, clientIP)
	if err != nil {
		errMsg, shouldClearCookie := sessionFailure(err)
		return authResult{errorMessage: errMsg, shouldClearCookie: shouldClearCookie}
	}

	if session.EnrollmentRequired && !isPendingAuthEndpoint(r.URL.Path, session.AuthPendingType) {
		return authResult{authPending: true, errorMessage: "Passkey enrollment or verification required"}
	}

	ctx := context.WithValue(r.Context(), ContextKeySession, session)
	ctx = context.WithValue(ctx, ContextKeyUser, session.User)
	ctx = context.WithValue(ctx, ContextKeyAuthMethod, "session")
	return authResult{ctx: ctx, authenticated: true}
}

// RequireAuth middleware that requires authentication for all routes except setup
func (am *AuthMiddleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientIP := am.clientIP(r)
		r = r.WithContext(context.WithValue(r.Context(), ContextKeyClientIP, clientIP))

		// Skip authentication for setup endpoints when setup is not completed
		if am.shouldSkipAuth(r) {
			next.ServeHTTP(w, r)
			return
		}

		// Check if OptionalAuth already authenticated the user (avoid duplicate validation)
		if user := r.Context().Value(ContextKeyUser); user != nil {
			next.ServeHTTP(w, r)
			return
		}

		result := am.tryAuthenticate(r)

		if result.shouldClearCookie {
			am.sessionManager.ClearSessionCookie(w, r)
		}

		if result.authenticated {
			next.ServeHTTP(w, r.WithContext(result.ctx))
			return
		}
		if result.authPending {
			am.handleAuthPendingError(w, r, result.errorMessage)
			return
		}

		// Authentication failed - return error
		errMsg := result.errorMessage
		if errMsg == "" {
			errMsg = "No session token found"
		}
		am.handleAuthError(w, r, errMsg)
	})
}

// OptionalAuth middleware that adds user context if authenticated but doesn't require it
func (am *AuthMiddleware) OptionalAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientIP := am.clientIP(r)
		r = r.WithContext(context.WithValue(r.Context(), ContextKeyClientIP, clientIP))

		result := am.tryAuthenticate(r)

		if result.shouldClearCookie {
			am.sessionManager.ClearSessionCookie(w, r)
		}

		if result.authenticated {
			next.ServeHTTP(w, r.WithContext(result.ctx))
			return
		}

		// Not authenticated - continue without user context (optional auth)
		next.ServeHTTP(w, r)
	})
}

// isPendingAuthEndpoint applies the narrow server-side capability granted to a
// password-verified session. Verification sessions cannot register a new
// authenticator (which would let a password thief replace the required factor);
// only first-passkey enrollment sessions may reach registration endpoints.
func isPendingAuthEndpoint(path, pendingType string) bool {
	if path == "/api/auth/me" || path == "/api/auth/logout" {
		return true
	}
	if pendingType != auth.AuthPendingEnrollment || !strings.HasPrefix(path, "/api/users/") {
		return false
	}
	return strings.HasSuffix(path, "/credentials/webauthn/register/start") ||
		strings.HasSuffix(path, "/credentials/webauthn/register/complete")
}

// shouldSkipAuth determines if authentication should be skipped for a request
func (am *AuthMiddleware) shouldSkipAuth(r *http.Request) bool {
	path := r.URL.Path

	// Always skip auth for setup endpoints
	if strings.HasPrefix(path, "/api/setup/") {
		return true
	}

	// Skip auth for public board endpoints
	if strings.HasPrefix(path, "/api/public/") {
		return true
	}

	// Explicit allowlist of public authentication endpoints (login only)
	publicAuthEndpoints := map[string]bool{
		"/api/auth/login":                   true,
		"/api/auth/webauthn/login/start":    true,
		"/api/auth/webauthn/login/complete": true,
		// Native SSO one-time-code redemption (WI-446): the desktop/iOS app
		// posts its code here before it holds any session.
		"/api/auth/native/exchange": true,
	}

	// Skip auth for static files
	if strings.HasPrefix(path, "/assets/") ||
		strings.HasPrefix(path, "/favicon.ico") ||
		strings.HasPrefix(path, "/manifest.json") {
		return true
	}

	// Check if setup is completed using cached atomic value (no database query)
	// This value is determined at startup and can only transition from false→true
	setupCompleted := am.setupCompleted.Load()

	if !setupCompleted {
		return true // Setup mode - skip authentication
	}

	// For completed setup, only skip auth for specific public endpoints
	publicEndpoints := []string{
		"/api/setup/status", // Always allow checking setup status
	}

	for _, endpoint := range publicEndpoints {
		if path == endpoint {
			return true
		}
	}

	// Allow listed auth endpoints (login flows) even after setup
	if publicAuthEndpoints[path] {
		slog.Debug("skipping auth for public endpoint", slog.String("path", path)) //nolint:gosec // G706: structured slog
		return true
	}

	return false
}

// MarkSetupCompleted transitions the authentication middleware from setup mode to production mode.
// This is a ONE-WAY transition (false → true) that immediately enables authentication.
// This method is called after successful setup completion (admin user creation).
func (am *AuthMiddleware) MarkSetupCompleted() {
	am.mu.Lock()
	defer am.mu.Unlock()

	// ONE-WAY transition only: false → true
	// Never allow downgrading from production to setup mode
	if !am.setupCompleted.Load() {
		am.setupCompleted.Store(true)
		slog.Warn("🔒 Setup completed - transitioning to PRODUCTION mode - authentication now required for all protected endpoints")
	}
}

// authErrorResponse represents a JSON error response for authentication failures
type authErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// handleAuthPendingError distinguishes a valid restricted session from an
// invalid/expired login. Frontends must keep the session while directing the
// user to the required WebAuthn ceremony.
func (am *AuthMiddleware) handleAuthPendingError(w http.ResponseWriter, r *http.Request, message string) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		response := authErrorResponse{Error: message, Code: "AUTHENTICATION_PENDING"}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			slog.Error("failed to encode pending auth response", slog.Any("error", err))
		}
		return
	}
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(message))
}

// handleAuthError handles authentication errors
func (am *AuthMiddleware) handleAuthError(w http.ResponseWriter, r *http.Request, message string) {
	// For API requests, return JSON error
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		response := authErrorResponse{
			Error: message,
			Code:  "AUTHENTICATION_REQUIRED",
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			slog.Error("failed to encode auth error response", slog.Any("error", err))
		}
		return
	}

	// For web requests, return 401 (frontend will handle by showing login dialog)
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte("Authentication required"))
}

// getClientIP extracts the client IP address from request with proxy validation.
// See utils.ExtractClientIP for the forwarded-header rules; this must stay the
// same computation used for session validation and audit logging.
func (am *AuthMiddleware) getClientIP(r *http.Request) string {
	return am.trust.ExtractClientIP(r)
}

// clientIP returns the client IP already resolved for this request, if any, and
// otherwise resolves it once. Middleware earlier in the chain stores the value;
// reusing it keeps the trust observer to one observation per request instead of
// one per resolution (OptionalAuth used to resolve, then tryAuthenticate again).
func (am *AuthMiddleware) clientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(ContextKeyClientIP).(string); ok && ip != "" {
		return ip
	}
	return am.getClientIP(r)
}

// CleanupMiddleware periodically cleans up expired sessions
func (am *AuthMiddleware) CleanupMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Run cleanup occasionally (you might want to do this in a separate goroutine or cron job)
		// For now, we'll skip automatic cleanup to avoid performance impact
		next.ServeHTTP(w, r)
	})
}

// SessionCleanupService should be called periodically to clean up expired sessions
func (am *AuthMiddleware) SessionCleanupService() {
	_ = am.sessionManager.CleanupExpiredSessions()
}

// RequireVerifiedEmail middleware that blocks unverified users from accessing protected routes
// Users can still access verification-related endpoints even if not verified
func (am *AuthMiddleware) RequireVerifiedEmail(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Allow verification-related endpoints for unverified users
		path := r.URL.Path
		verificationEndpoints := []string{
			"/api/auth/verify-email",
			"/api/auth/resend-verification",
			"/api/auth/verification-status",
			"/api/auth/logout",
			"/api/auth/me", // Allow checking current user status
		}
		for _, endpoint := range verificationEndpoints {
			if path == endpoint {
				next.ServeHTTP(w, r)
				return
			}
		}

		// Get session from context
		session, ok := r.Context().Value(ContextKeySession).(*auth.Session)
		if !ok || session == nil {
			// No session - let RequireAuth handle it
			next.ServeHTTP(w, r)
			return
		}

		// Check if user is loaded in session
		if session.User == nil {
			slog.Error("session user is nil", slog.Int("user_id", session.UserID)) //nolint:gosec // G706: structured slog
			am.handleVerificationError(w, r, "Failed to verify email status", "VERIFICATION_CHECK_FAILED", http.StatusInternalServerError)
			return
		}

		// Check email verification status from cached session data
		if !session.User.EmailVerified {
			am.handleVerificationError(w, r, "Email verification required", "EMAIL_VERIFICATION_REQUIRED", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// handleVerificationError handles email verification errors with consistent formatting
func (am *AuthMiddleware) handleVerificationError(w http.ResponseWriter, r *http.Request, message, code string, statusCode int) {
	// For API requests, return JSON error
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		response := authErrorResponse{
			Error: message,
			Code:  code,
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			slog.Error("failed to encode verification error response", slog.Any("error", err))
		}
		return
	}

	// For web requests, return plain text
	w.WriteHeader(statusCode)
	_, _ = w.Write([]byte(message))
}

// PortalAuthMiddleware handles authentication for portal routes (accepts both session types)
type PortalAuthMiddleware struct {
	sessionManager       *auth.SessionManager
	portalSessionManager *auth.PortalSessionManager
	trust                utils.TrustPolicy
}

// NewPortalAuthMiddleware creates a new portal authentication middleware
func NewPortalAuthMiddleware(sessionManager *auth.SessionManager, portalSessionManager *auth.PortalSessionManager, trust utils.TrustPolicy) *PortalAuthMiddleware {
	return &PortalAuthMiddleware{
		sessionManager:       sessionManager,
		portalSessionManager: portalSessionManager,
		trust:                trust,
	}
}

// getClientIP extracts the client IP address from request with proxy validation.
// See utils.ExtractClientIP for the forwarded-header rules.
func (pam *PortalAuthMiddleware) getClientIP(r *http.Request) string {
	return pam.trust.ExtractClientIP(r)
}

// clientIP mirrors AuthMiddleware.clientIP for portal routes.
func (pam *PortalAuthMiddleware) clientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(ContextKeyClientIP).(string); ok && ip != "" {
		return ip
	}
	return pam.getClientIP(r)
}

// tryPortalAuthenticate resolves any valid session (internal header, internal cookie,
// or portal cookie) and returns a context populated with the matching context keys.
// Returns (nil, false) when no session can be resolved.
func (pam *PortalAuthMiddleware) tryPortalAuthenticate(r *http.Request) (context.Context, bool) {
	if session, ok := r.Context().Value(ContextKeyPortalSession).(*auth.PortalSession); ok && session != nil && session.PortalCustomerID > 0 {
		return r.Context(), true
	}
	clientIP := pam.clientIP(r)

	if sessionToken := r.Header.Get("X-Session-Token"); sessionToken != "" {
		if session, err := pam.sessionManager.ValidateSessionContext(r.Context(), sessionToken, clientIP); err == nil {
			ctx := context.WithValue(r.Context(), ContextKeySession, session)
			ctx = context.WithValue(ctx, ContextKeyUser, session.User)
			ctx = context.WithValue(ctx, ContextKeyAuthMethod, "session-header")
			return ctx, true
		}
	}

	if token, err := pam.sessionManager.GetSessionFromRequest(r); err == nil {
		if session, err := pam.sessionManager.ValidateSessionContext(r.Context(), token, clientIP); err == nil {
			ctx := context.WithValue(r.Context(), ContextKeySession, session)
			ctx = context.WithValue(ctx, ContextKeyUser, session.User)
			ctx = context.WithValue(ctx, ContextKeyAuthMethod, "session")
			return ctx, true
		}
	}

	if pam.portalSessionManager != nil {
		if token, err := pam.portalSessionManager.GetPortalSessionFromRequest(r); err == nil && token != "" {
			if portalSession, err := pam.portalSessionManager.ValidatePortalSession(token, clientIP); err == nil {
				ctx := context.WithValue(r.Context(), ContextKeyPortalSession, portalSession)
				ctx = context.WithValue(ctx, ContextKeyPortalCustomerID, portalSession.PortalCustomerID)
				ctx = context.WithValue(ctx, ContextKeyAuthMethod, "portal-session")
				return ctx, true
			}
		}
	}

	return nil, false
}

// RequirePortalAuth middleware accepts either internal session OR portal customer session
func (pam *PortalAuthMiddleware) RequirePortalAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientIP := pam.clientIP(r)
		r = r.WithContext(context.WithValue(r.Context(), ContextKeyClientIP, clientIP))

		if ctx, ok := pam.tryPortalAuthenticate(r); ok {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		response := authErrorResponse{
			Error: "Authentication required",
			Code:  "AUTHENTICATION_REQUIRED",
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			slog.Error("failed to encode auth error response", slog.Any("error", err))
		}
	})
}

// OptionalPortalAuth middleware populates session context if any valid session is
// present (internal or portal), but always proceeds — never returns 401. Use this
// for routes that need to attribute requests to a signed-in user when possible
// but must still serve anonymous callers.
func (pam *PortalAuthMiddleware) OptionalPortalAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientIP := pam.clientIP(r)
		r = r.WithContext(context.WithValue(r.Context(), ContextKeyClientIP, clientIP))

		if ctx, ok := pam.tryPortalAuthenticate(r); ok {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		next.ServeHTTP(w, r)
	})
}
