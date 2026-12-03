package handlers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"windshift/internal/logger"
	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/scm"
	"windshift/internal/utils"
)

const (
	githubAppSetupFlow    = "setup"
	githubAppSettingsFlow = "settings"

	githubAppManifestStateTTL    = 60 * time.Minute
	githubAppInstallStateTTL     = 60 * time.Minute
	githubAppStateActionManifest = "manifest"
	githubAppStateActionInstall  = "install"
)

type githubAppManifestRequest struct {
	Organization string `json:"organization"`
	Flow         string `json:"flow"`
}

type githubAppManifestResponse struct {
	ProviderID int            `json:"provider_id"`
	ActionURL  string         `json:"action_url"`
	Manifest   map[string]any `json:"manifest"`
}

type githubAppInstallRequest struct {
	Flow string `json:"flow"`
}

type githubAppInstallResponse struct {
	InstallURL string `json:"install_url"`
}

type githubManifestConversion struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
	Owner         struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"owner"`
}

func normalizeGitHubAppFlow(flow string) string {
	if flow == githubAppSetupFlow {
		return githubAppSetupFlow
	}
	return githubAppSettingsFlow
}

func randomURLToken(bytesCount int) (string, error) {
	raw := make([]byte, bytesCount)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func randomSlugToken(length int) (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	raw := make([]byte, length)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	out := make([]byte, length)
	for i, b := range raw {
		out[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(out), nil
}

func hashSetupState(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

func validGitHubOrgLogin(org string) bool {
	if org == "" || len(org) > 39 {
		return false
	}
	for i, r := range org {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			if i == 0 && r == '-' || i == len(org)-1 && r == '-' {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// webBaseURL returns the validated browser-visible origin used in GitHub
// callbacks. We never derive it from request headers: a Host header is
// attacker-controlled and would turn the callback into an open redirect.
func (h *SCMProviderHandler) webBaseURL() (string, error) {
	base := strings.TrimRight(h.baseURL, "/")
	if base == "" {
		return "", errors.New("BASE_URL is not configured; set it to the URL users open to reach Windshift")
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("BASE_URL is not a valid absolute URL")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return "", errors.New("BASE_URL must use HTTPS (HTTP is allowed for localhost only)")
	}
	return base, nil
}

func (h *SCMProviderHandler) setupWizardPending() bool {
	value, ok, err := h.settings.GetValue("setup_wizard_completed")
	if err != nil || !ok {
		return false
	}
	return !strings.EqualFold(value, "true")
}

func (h *SCMProviderHandler) unauthorizedLanding() string {
	if h.setupWizardPending() {
		return "/?setup=github&error=not_authorized"
	}
	return "/admin/scm-providers?github_app=error&code=not_authorized"
}

func (h *SCMProviderHandler) callbackAdmin(userID int) bool {
	if h.permissions == nil {
		return false
	}
	ok, err := h.permissions.IsSystemAdmin(userID)
	return err == nil && ok
}

func (h *SCMProviderHandler) setupLandingForInvalidState() string {
	if h.setupWizardPending() {
		return "/?setup=github&error=state_invalid"
	}
	return "/admin/scm-providers?github_app=error&code=state_invalid"
}

func githubAppLanding(flow, outcome, code string, providerID int) string {
	params := url.Values{}
	if flow == githubAppSetupFlow {
		params.Set("setup", "github")
		if providerID > 0 {
			params.Set("provider", strconv.Itoa(providerID))
		}
		switch outcome {
		case "connected", "pending":
			params.Set(outcome, "1")
		default:
			params.Set("error", code)
		}
		return "/?" + params.Encode()
	}

	params.Set("github_app", outcome)
	if code != "" {
		params.Set("code", code)
	}
	if providerID > 0 {
		params.Set("provider", strconv.Itoa(providerID))
	}
	return "/admin/scm-providers?" + params.Encode()
}

func (h *SCMProviderHandler) setSetupProviderID(providerID int) {
	if providerID <= 0 {
		return
	}
	if err := h.settings.Upsert("setup_github_provider_id", strconv.Itoa(providerID), "string", "SCM provider created by the setup assistant", "setup"); err != nil {
		slog.Warn("failed to record setup GitHub provider", slog.String("component", "scm"), slog.Any("error", err))
	}
}

func (h *SCMProviderHandler) createDraftGitHubProvider(ctx context.Context) (int, error) {
	for attempt := 0; attempt < 3; attempt++ {
		suffix, err := randomSlugToken(8)
		if err != nil {
			return 0, err
		}
		slug := "github-app-" + suffix
		id, err := h.githubRepo.CreateDraft(ctx, slug, "GitHub App")
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, repository.ErrDuplicateEntry) {
			return 0, err
		}
	}
	return 0, errors.New("could not allocate a unique provider slug")
}

// buildGitHubAppManifest emits the permissions and URLs for a provisioned
// app. "repository_hooks" is GitHub's permission key for repository webhooks;
// the display name "Webhooks" is not a valid manifest key.
func buildGitHubAppManifest(baseURL, name string) map[string]any {
	return map[string]any{
		"name":                     name,
		"url":                      baseURL,
		"description":              "Windshift source control integration",
		"redirect_url":             baseURL + "/api/scm/github-app/callback",
		"setup_url":                baseURL + "/api/scm/github-app/install",
		"setup_on_update":          true,
		"public":                   false,
		"request_oauth_on_install": false,
		"default_permissions": map[string]string{
			"metadata":         "read",
			"contents":         "write",
			"issues":           "write",
			"pull_requests":    "write",
			"repository_hooks": "write",
		},
	}
}

// StartGitHubAppManifest creates a draft provider and a manifest state. The
// browser POSTs the returned manifest to GitHub's app-registration page.
func (h *SCMProviderHandler) StartGitHubAppManifest(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}

	req, ok := decodeJSON[githubAppManifestRequest](w, r)
	if !ok {
		return
	}
	flow := normalizeGitHubAppFlow(req.Flow)
	if req.Organization != "" && !validGitHubOrgLogin(req.Organization) {
		respondValidationError(w, r, "Organization must be a GitHub organization login, not a URL")
		return
	}

	base, err := h.webBaseURL()
	if err != nil {
		respondServiceUnavailable(w, r, err.Error())
		return
	}

	providerID := 0
	if flow == githubAppSetupFlow {
		// A failed manifest exchange leaves the draft behind; reuse it so a
		// retry does not accumulate orphan provider rows.
		if existingRaw, ok, settingErr := h.settings.GetValue("setup_github_provider_id"); settingErr == nil && ok {
			if existingID, convErr := strconv.Atoi(existingRaw); convErr == nil && existingID > 0 {
				if existing, loadErr := h.githubRepo.Get(r.Context(), existingID); loadErr == nil && existing.AppID == "" {
					providerID = existing.ID
					_ = h.githubStateRepo.DeleteForProvider(r.Context(), providerID)
				}
			}
		}
	}
	if providerID == 0 {
		providerID, err = h.createDraftGitHubProvider(r.Context())
		if err != nil {
			respondInternalError(w, r, err)
			return
		}
	}

	state, err := randomURLToken(32)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if err := h.githubStateRepo.Create(r.Context(), hashSetupState(state), providerID, user.ID, githubAppStateActionManifest, flow, time.Now().Add(githubAppManifestStateTTL)); err != nil {
		respondInternalError(w, r, err)
		return
	}

	nameSuffix, err := randomSlugToken(8)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	name := "Windshift-" + nameSuffix
	if len(name) > 34 {
		name = name[:34]
	}

	manifest := buildGitHubAppManifest(base, name)
	actionURL := h.githubWebBaseURL + "/settings/apps/new"
	if req.Organization != "" {
		actionURL = h.githubWebBaseURL + "/organizations/" + url.PathEscape(req.Organization) + "/settings/apps/new"
	}
	actionURL += "?state=" + url.QueryEscape(state)

	if flow == githubAppSetupFlow {
		h.setSetupProviderID(providerID)
	}
	logAudit(h.db, r, user, logger.ActionSCMProviderCreate, logger.ResourceSCMProvider, &providerID, "GitHub App (pending)")

	respondJSONCreated(w, githubAppManifestResponse{
		ProviderID: providerID,
		ActionURL:  actionURL,
		Manifest:   manifest,
	})
}

func (h *SCMProviderHandler) exchangeManifestCode(ctx context.Context, code string) (*githubManifestConversion, error) {
	exchangeURL := h.githubAPIBaseURL + "/app-manifests/" + url.PathEscape(code) + "/conversions"
	// #nosec G704 -- URL is the configured GitHub API base plus a path-escaped one-time code.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, exchangeURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	client := h.httpClients
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("GitHub manifest exchange failed with status %d", resp.StatusCode)
	}

	var conversion githubManifestConversion
	if err := json.Unmarshal(body, &conversion); err != nil {
		return nil, fmt.Errorf("decode GitHub manifest response: %w", err)
	}
	if conversion.ID <= 0 || conversion.Slug == "" || conversion.HTMLURL == "" || conversion.PEM == "" || conversion.Owner.Login == "" {
		return nil, errors.New("GitHub manifest response is missing required fields")
	}
	if err := scm.ValidateGitHubAppPrivateKey(conversion.PEM); err != nil {
		return nil, fmt.Errorf("GitHub returned an invalid private key: %w", err)
	}
	if err := h.validateGitHubAppHTMLURL(conversion.HTMLURL); err != nil {
		return nil, err
	}
	return &conversion, nil
}

func (h *SCMProviderHandler) validateGitHubAppHTMLURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("GitHub returned an invalid app URL")
	}
	expected, err := url.Parse(h.githubWebBaseURL)
	if err != nil {
		return errors.New("GitHub web base URL is invalid")
	}
	if u.Scheme != expected.Scheme || !strings.EqualFold(u.Host, expected.Host) {
		return errors.New("GitHub returned an app URL on an unexpected host")
	}
	if !strings.HasPrefix(u.Path, "/apps/") {
		return errors.New("GitHub returned an unexpected app URL path")
	}
	return nil
}

// GitHubAppCallback completes the manifest handshake, stores the app
// credentials, and redirects the browser to GitHub's install page.
func (h *SCMProviderHandler) GitHubAppCallback(w http.ResponseWriter, r *http.Request) {
	user := utils.GetCurrentUser(r)
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	state := strings.TrimSpace(r.URL.Query().Get("state"))

	if user == nil {
		http.Redirect(w, r, "/?setup=github&error=sign_in_required", http.StatusFound)
		return
	}
	if !h.callbackAdmin(user.ID) {
		http.Redirect(w, r, h.unauthorizedLanding(), http.StatusFound)
		return
	}
	if code == "" || state == "" {
		http.Redirect(w, r, "/?setup=github&error=missing_code", http.StatusFound)
		return
	}

	setupState, err := h.githubStateRepo.Consume(r.Context(), hashSetupState(state), user.ID, githubAppStateActionManifest)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			http.Redirect(w, r, h.setupLandingForInvalidState(), http.StatusFound)
			return
		}
		respondInternalError(w, r, err)
		return
	}
	flow := setupState.Flow

	provider, err := h.githubRepo.Get(r.Context(), setupState.ProviderID)
	if err != nil {
		http.Redirect(w, r, githubAppLanding(flow, "error", "provider_not_found", setupState.ProviderID), http.StatusFound)
		return
	}
	if provider.AppID != "" {
		http.Redirect(w, r, githubAppLanding(flow, "error", "already_configured", provider.ID), http.StatusFound)
		return
	}

	conversion, err := h.exchangeManifestCode(r.Context(), code)
	if err != nil {
		slog.Warn("GitHub App manifest exchange failed", slog.String("component", "scm"), slog.Int("provider_id", provider.ID), slog.Any("error", err))
		http.Redirect(w, r, githubAppLanding(flow, "error", "manifest_exchange_failed", provider.ID), http.StatusFound)
		return
	}

	clientSecretEnc := ""
	if conversion.ClientSecret != "" {
		clientSecretEnc, err = h.encryption.Encrypt(conversion.ClientSecret)
		if err != nil {
			respondInternalError(w, r, err)
			return
		}
	}
	webhookSecretEnc := ""
	if conversion.WebhookSecret != "" {
		webhookSecretEnc, err = h.encryption.Encrypt(conversion.WebhookSecret)
		if err != nil {
			respondInternalError(w, r, err)
			return
		}
	}
	privateKeyEnc, err := h.encryption.Encrypt(conversion.PEM)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	name := "GitHub (" + conversion.Owner.Login + ")"
	if err := h.githubRepo.UpdateManifest(r.Context(), provider.ID, repository.SCMGitHubAppManifestUpdate{
		Name: name, AppID: strconv.FormatInt(conversion.ID, 10),
		AppSlug: conversion.Slug, HTMLURL: conversion.HTMLURL,
		OwnerLogin: conversion.Owner.Login, OwnerID: conversion.Owner.ID,
		PrivateKeyEncrypted: privateKeyEnc,
		OAuthClientID:       conversion.ClientID, OAuthClientSecretEncrypted: clientSecretEnc,
		WebhookSecretEncrypted: webhookSecretEnc,
	}); err != nil {
		slog.Warn("failed to store GitHub App manifest", slog.String("component", "scm"), slog.Int("provider_id", provider.ID), slog.Any("error", err))
		http.Redirect(w, r, githubAppLanding(flow, "error", "manifest_store_failed", provider.ID), http.StatusFound)
		return
	}
	_ = h.githubRepo.EnsureDefault(r.Context(), provider.ID)

	if flow == githubAppSetupFlow {
		h.setSetupProviderID(provider.ID)
	}
	if user := utils.GetCurrentUser(r); user != nil {
		logAudit(h.db, r, user, logger.ActionSCMProviderUpdate, logger.ResourceSCMProvider, &provider.ID, name)
	}

	installState, err := randomURLToken(32)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if err := h.githubStateRepo.Create(r.Context(), hashSetupState(installState), provider.ID, user.ID, githubAppStateActionInstall, flow, time.Now().Add(githubAppInstallStateTTL)); err != nil {
		respondInternalError(w, r, err)
		return
	}

	installURL := strings.TrimRight(conversion.HTMLURL, "/") + "/installations/new?state=" + url.QueryEscape(installState)
	http.Redirect(w, r, installURL, http.StatusFound)
}

// StartGitHubAppInstall creates a fresh install state for a provider. It is
// used when installation was canceled, needs org approval, or is retried
// from settings.
func (h *SCMProviderHandler) StartGitHubAppInstall(w http.ResponseWriter, r *http.Request) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return
	}
	id, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}
	req, _ := decodeOptionalJSON[githubAppInstallRequest](w, r)
	flow := normalizeGitHubAppFlow(req.Flow)

	provider, err := h.githubRepo.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			respondNotFound(w, r, "scm_provider")
		} else {
			respondInternalError(w, r, err)
		}
		return
	}
	if provider.AppID == "" || provider.HTMLURL == "" {
		respondBadRequest(w, r, "Create the GitHub App before installing it")
		return
	}
	if err := h.validateGitHubAppHTMLURL(provider.HTMLURL); err != nil {
		respondBadRequest(w, r, err.Error())
		return
	}

	state, err := randomURLToken(32)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	if err := h.githubStateRepo.Create(r.Context(), hashSetupState(state), provider.ID, user.ID, githubAppStateActionInstall, flow, time.Now().Add(githubAppInstallStateTTL)); err != nil {
		respondInternalError(w, r, err)
		return
	}
	installURL := strings.TrimRight(provider.HTMLURL, "/") + "/installations/new?state=" + url.QueryEscape(state)
	respondJSONOK(w, githubAppInstallResponse{InstallURL: installURL})
}

// GitHubAppInstallCallback verifies the delivered installation_id against the
// app JWT before storing it. GitHub warns that the query parameter is spoofable.
func (h *SCMProviderHandler) GitHubAppInstallCallback(w http.ResponseWriter, r *http.Request) {
	user := utils.GetCurrentUser(r)
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	installationIDRaw := strings.TrimSpace(r.URL.Query().Get("installation_id"))
	setupAction := strings.TrimSpace(r.URL.Query().Get("setup_action"))

	if user == nil {
		http.Redirect(w, r, "/?setup=github&error=sign_in_required", http.StatusFound)
		return
	}
	if !h.callbackAdmin(user.ID) {
		http.Redirect(w, r, h.unauthorizedLanding(), http.StatusFound)
		return
	}
	if state == "" {
		http.Redirect(w, r, h.setupLandingForInvalidState(), http.StatusFound)
		return
	}

	setupState, err := h.githubStateRepo.Consume(r.Context(), hashSetupState(state), user.ID, githubAppStateActionInstall)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			http.Redirect(w, r, h.setupLandingForInvalidState(), http.StatusFound)
			return
		}
		respondInternalError(w, r, err)
		return
	}
	flow := setupState.Flow

	provider, err := h.githubRepo.Get(r.Context(), setupState.ProviderID)
	if err != nil {
		http.Redirect(w, r, githubAppLanding(flow, "error", "provider_not_found", setupState.ProviderID), http.StatusFound)
		return
	}

	if installationIDRaw == "" {
		outcome := "error"
		code := "missing_installation"
		if setupAction == "request" {
			outcome, code = "pending", ""
		}
		http.Redirect(w, r, githubAppLanding(flow, outcome, code, provider.ID), http.StatusFound)
		return
	}

	installationID, err := strconv.ParseInt(installationIDRaw, 10, 64)
	if err != nil || installationID <= 0 {
		http.Redirect(w, r, githubAppLanding(flow, "error", "invalid_installation", provider.ID), http.StatusFound)
		return
	}
	if provider.AppID == "" || provider.PrivateKeyEnc == "" {
		http.Redirect(w, r, githubAppLanding(flow, "error", "app_not_configured", provider.ID), http.StatusFound)
		return
	}

	privateKey, err := h.encryption.Decrypt(provider.PrivateKeyEnc)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	appProvider, err := scm.NewGitHubProvider(scm.ProviderConfig{
		HTTPClientPool:      h.httpClients,
		ProviderType:        models.SCMProviderTypeGitHub,
		AuthMethod:          models.SCMAuthMethodGitHubApp,
		GitHubAppID:         provider.AppID,
		GitHubAppPrivateKey: privateKey,
	})
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	installation, err := appProvider.GetAppInstallation(r.Context(), installationID)
	if err != nil {
		slog.Warn("GitHub App installation verification failed", slog.String("component", "scm"), slog.Int("provider_id", provider.ID), slog.Any("error", err))
		http.Redirect(w, r, githubAppLanding(flow, "error", "installation_verification_failed", provider.ID), http.StatusFound)
		return
	}
	if strconv.FormatInt(installation.AppID, 10) != provider.AppID {
		slog.Warn("GitHub App installation belongs to a different app", slog.String("component", "scm"), slog.Int("provider_id", provider.ID))
		http.Redirect(w, r, githubAppLanding(flow, "error", "installation_app_mismatch", provider.ID), http.StatusFound)
		return
	}

	if err := h.githubRepo.SetInstallation(r.Context(), provider.ID, strconv.FormatInt(installationID, 10), installation.AccountLogin, installation.AccountID); err != nil {
		if errors.Is(err, repository.ErrGitHubAppInstallationBound) {
			http.Redirect(w, r, githubAppLanding(flow, "error", "installation_already_bound", provider.ID), http.StatusFound)
			return
		}
		respondInternalError(w, r, err)
		return
	}
	_ = h.githubRepo.EnsureDefault(r.Context(), provider.ID)

	if flow == githubAppSetupFlow {
		h.setSetupProviderID(provider.ID)
	}
	if user := utils.GetCurrentUser(r); user != nil {
		logAuditWithDetails(h.db, r, user, logger.ActionSCMProviderUpdate, logger.ResourceSCMProvider, &provider.ID, provider.Name, map[string]any{
			"github_app_installation_id": installationID,
			"github_app_account":         installation.AccountLogin,
		})
	}

	http.Redirect(w, r, githubAppLanding(flow, "connected", "", provider.ID), http.StatusFound)
}

// ListProviderRepositories lists repositories granted to a provider's
// installation without requiring a workspace connection. Settings and the
// setup assistant both use it before a workspace exists.
func (h *SCMProviderHandler) ListProviderRepositories(w http.ResponseWriter, r *http.Request) {
	id, ok := requireIDParam(w, r, "id")
	if !ok {
		return
	}
	provider, err := h.githubRepo.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			respondNotFound(w, r, "scm_provider")
		} else {
			respondInternalError(w, r, err)
		}
		return
	}
	if provider.InstallationID == "" {
		respondBadRequest(w, r, "Install the GitHub App before listing repositories")
		return
	}

	resolver := scm.NewCredentialResolver(h.db, h.encryption, h.httpClients)
	scmProvider, err := resolver.GetProviderForProviderID(r.Context(), id)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if perPage < 1 || perPage > 100 {
		perPage = 100
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	repos, err := scmProvider.ListRepositories(ctx, scm.ListRepositoriesOptions{Page: page, PerPage: perPage})
	if err != nil {
		slog.Error("failed to list provider repositories", slog.String("component", "scm"), slog.Int("provider_id", id), slog.Any("error", err))
		respondInternalError(w, r, err)
		return
	}

	search := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("search")))
	if search != "" {
		filtered := repos[:0]
		for _, repo := range repos {
			if strings.Contains(strings.ToLower(repo.FullName), search) || strings.Contains(strings.ToLower(repo.Name), search) {
				filtered = append(filtered, repo)
			}
		}
		repos = filtered
	}

	respondJSONOK(w, map[string]any{
		"repositories": repos,
		"page":         page,
		"per_page":     perPage,
	})
}
