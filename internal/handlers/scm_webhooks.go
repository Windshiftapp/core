package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/scm"
	"windshift/internal/utils"
)

var (
	gitLabWebhookEvents = []string{"push", "tag_push", "merge_request", "note", "release"}
	gitHubWebhookEvents = []string{"push", "pull_request", "release"}

	// rotationLocks serializes remote PATCH and local key writes per repository.
	// Without it, two rotations can commit in the opposite order from GitHub's
	// last PATCH and leave the persisted key behind the remote URL.
	rotationLocks sync.Map // map[int]*sync.Mutex
)

func lockWebhookRotation(repoID int) func() {
	value, _ := rotationLocks.LoadOrStore(repoID, &sync.Mutex{})
	mu, ok := value.(*sync.Mutex)
	if !ok {
		panic("rotationLocks stores only *sync.Mutex")
	}
	mu.Lock()
	return mu.Unlock
}

type repoWebhookConfigResponse struct {
	ProviderType   string     `json:"provider_type"`
	Managed        bool       `json:"managed"`
	Configured     bool       `json:"configured"`
	CallbackURL    string     `json:"callback_url,omitempty"`
	Secret         string     `json:"secret,omitempty"`
	Events         []string   `json:"events"`
	Active         bool       `json:"active"`
	LastDeliveryAt *time.Time `json:"last_delivery_at,omitempty"`
}

func webhookEventsForProvider(providerType string) []string {
	if providerType == string(models.SCMProviderTypeGitHub) {
		return gitHubWebhookEvents
	}
	return gitLabWebhookEvents
}

func webhookPathForProvider(providerType string) string {
	if providerType == string(models.SCMProviderTypeGitHub) {
		return "github"
	}
	return "gitlab"
}

func (h *SCMItemLinksHandler) webhookRepoAdmin(w http.ResponseWriter, r *http.Request, repoID int) (repository.SCMWebhookRepositoryAccess, bool) {
	user, ok := RequireAuth(w, r)
	if !ok {
		return repository.SCMWebhookRepositoryAccess{}, false
	}
	access, err := h.webhookRepo.GetRepositoryAccess(r.Context(), repoID)
	if errors.Is(err, repository.ErrNotFound) {
		respondNotFound(w, r, "workspace_repository")
		return repository.SCMWebhookRepositoryAccess{}, false
	}
	if err != nil {
		respondInternalError(w, r, err)
		return repository.SCMWebhookRepositoryAccess{}, false
	}
	if !RequireWorkspacePermission(w, r, user.ID, access.WorkspaceID, models.PermissionWorkspaceAdmin, h.permissionService) {
		return repository.SCMWebhookRepositoryAccess{}, false
	}
	return access, true
}

func supportedWebhookProvider(providerType string) bool {
	return providerType == string(models.SCMProviderTypeGitLab) || providerType == string(models.SCMProviderTypeGitHub)
}

func (h *SCMItemLinksHandler) webhookCallbackURL(r *http.Request, providerType, key string) string {
	base := h.baseURL
	if base == "" {
		scheme := "https"
		if r.TLS == nil {
			if forwarded := r.Header.Get("X-Forwarded-Proto"); forwarded != "" {
				scheme = forwarded
			} else {
				scheme = "http"
			}
		}
		host := r.Host
		if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
			host = forwarded
		}
		base = scheme + "://" + host
	}
	return strings.TrimRight(base, "/") + "/api/scm/webhooks/" + webhookPathForProvider(providerType) + "/" + key
}

// GetRepoWebhookConfig returns webhook status without exposing the secret.
func (h *SCMItemLinksHandler) GetRepoWebhookConfig(w http.ResponseWriter, r *http.Request) {
	repoID, ok := requireIDParam(w, r, "repoId")
	if !ok {
		return
	}
	access, ok := h.webhookRepoAdmin(w, r, repoID)
	if !ok {
		return
	}
	if !supportedWebhookProvider(access.ProviderType) {
		respondBadRequest(w, r, "Webhooks are not supported for this provider")
		return
	}

	response := repoWebhookConfigResponse{
		ProviderType: access.ProviderType,
		Managed:      access.ProviderType == string(models.SCMProviderTypeGitHub),
		Events:       webhookEventsForProvider(access.ProviderType),
	}
	config, err := h.webhookRepo.GetConfig(r.Context(), repoID)
	if errors.Is(err, repository.ErrNotFound) {
		respondJSONOK(w, response)
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	response.Configured = true
	response.CallbackURL = h.webhookCallbackURL(r, access.ProviderType, config.WebhookKey)
	response.Active = config.Active
	response.LastDeliveryAt = config.LastDeliveryAt
	respondJSONOK(w, response)
}

func randomWebhookValue(bytesCount int) (string, error) {
	raw := make([]byte, bytesCount)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// RotateRepoWebhookSecret creates or rotates the webhook secret. GitLab uses
// the returned values manually; GitHub registers the hook through the provider.
func (h *SCMItemLinksHandler) RotateRepoWebhookSecret(w http.ResponseWriter, r *http.Request) {
	repoID, ok := requireIDParam(w, r, "repoId")
	if !ok {
		return
	}
	access, ok := h.webhookRepoAdmin(w, r, repoID)
	if !ok {
		return
	}
	if !supportedWebhookProvider(access.ProviderType) {
		respondBadRequest(w, r, "Webhooks are not supported for this provider")
		return
	}
	unlock := lockWebhookRotation(repoID)
	defer unlock()

	secret, err := randomWebhookValue(32)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	encrypted, err := h.encryption.Encrypt(secret)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	newKey, err := randomWebhookValue(18)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	externalID := ""
	manageGitHub := access.ProviderType == string(models.SCMProviderTypeGitHub)
	events := webhookEventsForProvider(access.ProviderType)
	var oldConfig *repository.SCMWebhookConfig
	updatedRemote := false
	if manageGitHub {
		if cfg, cfgErr := h.webhookRepo.GetConfig(r.Context(), repoID); cfgErr == nil {
			oldConfig = &cfg
		} else if !errors.Is(cfgErr, repository.ErrNotFound) {
			respondInternalError(w, r, cfgErr)
			return
		}

		if oldConfig != nil && oldConfig.ExternalID != "" {
			// Update the existing hook in place. The old ID and URL stay valid
			// until the new config is committed, so a failure never strands it.
			err = h.updateGitHubWebhook(r.Context(), access, oldConfig.ExternalID, newKey, secret, events)
			if err == nil {
				externalID = oldConfig.ExternalID
				updatedRemote = true
			} else if !errors.Is(err, scm.ErrNotFound) && !errors.Is(err, scm.ErrWebhookUpdateUnsupported) {
				slog.Warn("update GitHub webhook failed", slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", err))
				respondBadRequest(w, r, "Failed to update the GitHub webhook. Ensure the GitHub App has repository hooks write permission and the installation still has access to this repository.")
				return
			}
			// A 404 means the hook was removed outside Windshift; fall through
			// and register a fresh one.
		}
		if externalID == "" {
			externalID, err = h.registerGitHubWebhook(r.Context(), access, newKey, secret, events)
			if err != nil {
				slog.Warn("register GitHub webhook failed", slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", err))
				respondBadRequest(w, r, "Failed to register the GitHub webhook. Ensure the GitHub App has repository hooks write permission and the installation still has access to this repository.")
				return
			}
		}
		events = gitHubWebhookEvents
	}

	eventsJSON, _ := json.Marshal(events)
	key, err := h.webhookRepo.RotateConfig(r.Context(), repoID, newKey, encrypted, string(eventsJSON), externalID, manageGitHub)
	if err != nil {
		if manageGitHub {
			// Compensation must survive the request context that just failed.
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
			defer cancel()
			if updatedRemote && oldConfig != nil {
				// Restore the previous remote config so the still-current local
				// row keeps working after a store failure.
				oldSecret, decryptErr := h.encryption.Decrypt(oldConfig.EncryptedSecret)
				if decryptErr == nil {
					if rollbackErr := h.updateGitHubWebhook(cleanupCtx, access, oldConfig.ExternalID, oldConfig.WebhookKey, oldSecret, webhookEventsFromConfig(oldConfig.Events)); rollbackErr != nil {
						slog.Warn("rollback of updated GitHub webhook failed", slog.String("component", "scm"), slog.Any("error", rollbackErr))
					}
				}
			} else if externalID != "" {
				if cleanupErr := h.deleteGitHubWebhook(cleanupCtx, access, externalID); cleanupErr != nil {
					slog.Warn("cleanup of failed GitHub webhook registration failed", slog.String("component", "scm"), slog.Any("error", cleanupErr))
				}
			}
		}
		respondInternalError(w, r, err)
		return
	}

	respondJSONOK(w, repoWebhookConfigResponse{
		ProviderType: access.ProviderType,
		Managed:      access.ProviderType == string(models.SCMProviderTypeGitHub),
		Configured:   true,
		CallbackURL:  h.webhookCallbackURL(r, access.ProviderType, key),
		Secret:       secret,
		Events:       events,
		Active:       true,
	})
}

func (h *SCMItemLinksHandler) registerGitHubWebhook(ctx context.Context, access repository.SCMWebhookRepositoryAccess, key, secret string, events []string) (string, error) {
	if strings.TrimSpace(h.baseURL) == "" {
		return "", errors.New("BASE_URL is not configured")
	}
	owner, repo, ok := utils.SplitRepositoryPath(access.RepositoryName)
	if !ok {
		return "", errors.New("invalid repository name")
	}
	provider, err := h.credResolver.GetProviderForConnection(ctx, access.ConnectionID)
	if err != nil {
		return "", err
	}
	callback := strings.TrimRight(h.baseURL, "/") + "/api/scm/webhooks/github/" + key
	registration, err := provider.RegisterWebhook(ctx, owner, repo, scm.WebhookOptions{
		URL:         callback,
		Secret:      secret,
		Events:      events,
		ContentType: "json",
	})
	if err != nil {
		return "", err
	}
	return registration.ID, nil
}

func (h *SCMItemLinksHandler) DeleteRepoWebhookConfig(w http.ResponseWriter, r *http.Request) {
	repoID, ok := requireIDParam(w, r, "repoId")
	if !ok {
		return
	}
	access, ok := h.webhookRepoAdmin(w, r, repoID)
	if !ok {
		return
	}

	config, configErr := h.webhookRepo.GetConfig(r.Context(), repoID)
	if configErr != nil && !errors.Is(configErr, repository.ErrNotFound) {
		respondInternalError(w, r, configErr)
		return
	}
	if configErr == nil && config.ExternalID != "" && access.ProviderType == string(models.SCMProviderTypeGitHub) {
		if err := h.deleteGitHubWebhook(r.Context(), access, config.ExternalID); err != nil {
			respondServiceUnavailable(w, r, "Could not remove the webhook from GitHub. Retry the deletion.")
			return
		}
	}
	if err := h.webhookRepo.DeleteConfig(r.Context(), repoID); err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONOK(w, map[string]bool{"deleted": true})
}

func (h *SCMItemLinksHandler) updateGitHubWebhook(ctx context.Context, access repository.SCMWebhookRepositoryAccess, externalID, key, secret string, events []string) error {
	if strings.TrimSpace(h.baseURL) == "" {
		return errors.New("BASE_URL is not configured")
	}
	owner, repo, ok := utils.SplitRepositoryPath(access.RepositoryName)
	if !ok {
		return errors.New("invalid repository name")
	}
	provider, err := h.credResolver.GetProviderForConnection(ctx, access.ConnectionID)
	if err != nil {
		return err
	}
	updater, ok := provider.(scm.WebhookUpdater)
	if !ok {
		return scm.ErrWebhookUpdateUnsupported
	}
	return updater.UpdateWebhook(ctx, owner, repo, externalID, scm.WebhookOptions{
		URL:         strings.TrimRight(h.baseURL, "/") + "/api/scm/webhooks/github/" + key,
		Secret:      secret,
		Events:      events,
		ContentType: "json",
	})
}

func webhookEventsFromConfig(raw string) []string {
	var events []string
	if json.Unmarshal([]byte(raw), &events) == nil && len(events) > 0 {
		return events
	}
	return gitHubWebhookEvents
}

func (h *SCMItemLinksHandler) deleteGitHubWebhook(ctx context.Context, access repository.SCMWebhookRepositoryAccess, externalID string) error {
	owner, repo, ok := utils.SplitRepositoryPath(access.RepositoryName)
	if !ok {
		return errors.New("invalid repository name")
	}
	provider, err := h.credResolver.GetProviderForConnection(ctx, access.ConnectionID)
	if err != nil {
		return err
	}
	if err := provider.DeleteWebhook(ctx, owner, repo, externalID); err != nil && !errors.Is(err, scm.ErrNotFound) {
		return err
	}
	return nil
}

type gitLabWebhookPayload struct {
	ObjectKind string `json:"object_kind"`
	EventName  string `json:"event_name"`
	ProjectID  int64  `json:"project_id"`
	Ref        string `json:"ref"`
	Project    struct {
		ID                int64  `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	ObjectAttributes struct {
		IID    int    `json:"iid"`
		Action string `json:"action"`
		Tag    string `json:"tag"`
	} `json:"object_attributes"`
}

type gitHubWebhookPayload struct {
	Action     string `json:"action"`
	Ref        string `json:"ref"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Release struct {
		TagName string `json:"tag_name"`
	} `json:"release"`
}

func normalizeGitLabWebhookKind(payload gitLabWebhookPayload) string {
	kind := strings.ToLower(strings.TrimSpace(payload.ObjectKind))
	switch kind {
	case "push", "tag_push", "merge_request", "note", "release":
		return kind
	default:
		return ""
	}
}

// ReceiveRepoWebhook validates and deduplicates a provider delivery, then
// schedules a targeted repository sync. Polling remains the recovery path.
func (h *SCMItemLinksHandler) ReceiveRepoWebhook(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("webhookKey")
	target, err := h.webhookRepo.GetTargetByKey(r.Context(), key)
	if errors.Is(err, repository.ErrNotFound) {
		respondNotFound(w, r, "scm_webhook")
		return
	}
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	secret, err := h.encryption.Decrypt(target.EncryptedSecret)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}

	switch target.ProviderType {
	case string(models.SCMProviderTypeGitLab):
		h.receiveGitLabWebhook(w, r, target, secret)
	case string(models.SCMProviderTypeGitHub):
		h.receiveGitHubWebhook(w, r, target, secret)
	default:
		respondBadRequest(w, r, "Invalid webhook provider")
	}
}

func (h *SCMItemLinksHandler) receiveGitLabWebhook(w http.ResponseWriter, r *http.Request, target repository.SCMWebhookTarget, secret string) {
	provided := r.Header.Get("X-Gitlab-Token")
	if len(secret) != len(provided) || subtle.ConstantTimeCompare([]byte(secret), []byte(provided)) != 1 {
		respondJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook token"})
		return
	}

	body, ok := readWebhookBody(w, r)
	if !ok {
		return
	}
	var payload gitLabWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		respondBadRequest(w, r, "Invalid GitLab webhook JSON")
		return
	}
	eventType := normalizeGitLabWebhookKind(payload)
	if eventType == "" {
		respondJSON(w, http.StatusAccepted, map[string]bool{"ignored": true})
		return
	}
	projectID := payload.Project.ID
	if projectID == 0 {
		projectID = payload.ProjectID
	}
	if strconv.FormatInt(projectID, 10) != target.RepositoryExternalID {
		respondJSON(w, http.StatusForbidden, map[string]string{"error": "project mismatch"})
		return
	}
	deliveryID := strings.TrimSpace(r.Header.Get("X-Gitlab-Event-UUID"))
	if deliveryID == "" {
		deliveryID = bodyDigest(body)
	}
	summary, _ := json.Marshal(map[string]any{"object_kind": eventType, "project_id": projectID, "path": payload.Project.PathWithNamespace, "iid": payload.ObjectAttributes.IID, "action": payload.ObjectAttributes.Action, "ref": payload.Ref, "tag": payload.ObjectAttributes.Tag})
	h.acceptWebhookDelivery(w, r, target, deliveryID, eventType, string(summary))
}

func (h *SCMItemLinksHandler) receiveGitHubWebhook(w http.ResponseWriter, r *http.Request, target repository.SCMWebhookTarget, secret string) {
	body, ok := readWebhookBody(w, r)
	if !ok {
		return
	}
	signature := strings.TrimSpace(r.Header.Get("X-Hub-Signature-256"))
	if !validGitHubSignature(signature, body, secret) {
		respondJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
		return
	}

	eventType := strings.ToLower(strings.TrimSpace(r.Header.Get("X-GitHub-Event")))
	if eventType == "ping" {
		respondJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
		return
	}
	switch eventType {
	case "push", "pull_request", "release":
	default:
		respondJSON(w, http.StatusAccepted, map[string]bool{"ignored": true})
		return
	}

	var payload gitHubWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		respondBadRequest(w, r, "Invalid GitHub webhook JSON")
		return
	}
	if strconv.FormatInt(payload.Repository.ID, 10) != target.RepositoryExternalID {
		respondJSON(w, http.StatusForbidden, map[string]string{"error": "repository mismatch"})
		return
	}
	deliveryID := strings.TrimSpace(r.Header.Get("X-GitHub-Delivery"))
	if deliveryID == "" {
		deliveryID = bodyDigest(body)
	}
	summary, _ := json.Marshal(map[string]any{
		"event": eventType, "repository_id": payload.Repository.ID,
		"path": payload.Repository.FullName, "action": payload.Action,
		"ref": payload.Ref, "tag": payload.Release.TagName,
	})
	h.acceptWebhookDelivery(w, r, target, deliveryID, eventType, string(summary))
}

func validGitHubSignature(signature string, body []byte, secret string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(signature, prefix) {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(signature, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}

func readWebhookBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		respondBadRequest(w, r, "Webhook payload is too large or unreadable")
		return nil, false
	}
	return body, true
}

func bodyDigest(body []byte) string {
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func (h *SCMItemLinksHandler) acceptWebhookDelivery(w http.ResponseWriter, r *http.Request, target repository.SCMWebhookTarget, deliveryID, eventType, summary string) {
	inserted, err := h.webhookRepo.RecordPendingDelivery(r.Context(), target.ID, deliveryID, eventType, summary)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	if !inserted {
		return
	}

	baseCtx := context.WithoutCancel(r.Context())
	go func() {
		started := time.Now()
		ctx, cancel := context.WithTimeout(baseCtx, 45*time.Second)
		defer cancel()
		syncErr := h.syncService.SyncRepository(ctx, target.WorkspaceRepositoryID)
		status, errorMessage := "processed", ""
		if syncErr != nil {
			status, errorMessage = "failed", syncErr.Error()
			slog.Warn("SCM webhook sync failed", slog.Int("repository_id", target.WorkspaceRepositoryID), slog.Any("error", syncErr))
		}
		updateErr := h.webhookRepo.CompleteDelivery(ctx, target.ID, deliveryID, status, errorMessage, time.Since(started))
		if updateErr != nil {
			slog.Warn("SCM webhook delivery update failed", slog.Any("error", updateErr), slog.String("delivery_id", deliveryID))
		}
	}()
}
