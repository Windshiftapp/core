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
	"time"

	"windshift/internal/models"
	"windshift/internal/repository"
	"windshift/internal/scm"
	"windshift/internal/scmhooks"
	"windshift/internal/utils"
)

var (
	gitLabWebhookEvents = []string{"push", "tag_push", "merge_request", "note", "release"}
	// managedBaseWebhookEvents is the repository activity every managed hook
	// subscribes to. Issue events are added per repository while issue sync is
	// enabled so unrelated deliveries stay off other hooks.
	managedBaseWebhookEvents  = []string{"push", "pull_request", "release"}
	managedIssueWebhookEvents = []string{"issues", "issue_comment"}
)

// The lifecycle lock is shared with deletion paths so a remote registration
// cannot complete after its parent rows have already been cascaded away.

type repoWebhookConfigResponse struct {
	ProviderType   string     `json:"provider_type"`
	Managed        bool       `json:"managed"`
	Configured     bool       `json:"configured"`
	PendingCleanup bool       `json:"pending_cleanup,omitempty"`
	CallbackURL    string     `json:"callback_url,omitempty"`
	Secret         string     `json:"secret,omitempty"`
	Events         []string   `json:"events"`
	Active         bool       `json:"active"`
	LastDeliveryAt *time.Time `json:"last_delivery_at,omitempty"`
}

func webhookPathForProvider(providerType string) string {
	switch models.SCMProviderType(providerType) {
	case models.SCMProviderTypeGitHub:
		return "github"
	case models.SCMProviderTypeGitea:
		return "gitea"
	default:
		return "gitlab"
	}
}

// managedWebhookProvider reports whether Windshift registers and rotates the
// remote hook for this provider. GitLab stays on the manual path.
func managedWebhookProvider(providerType string) bool {
	return providerType == string(models.SCMProviderTypeGitHub) || providerType == string(models.SCMProviderTypeGitea)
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
	return providerType == string(models.SCMProviderTypeGitLab) || managedWebhookProvider(providerType)
}

// webhookEventsForRepository returns the subscriptions a managed hook needs:
// repository activity plus issue events while issue sync is enabled.
func (h *SCMItemLinksHandler) webhookEventsForRepository(ctx context.Context, repoID int, providerType string) []string {
	if !managedWebhookProvider(providerType) {
		return append([]string{}, gitLabWebhookEvents...)
	}
	events := append([]string{}, managedBaseWebhookEvents...)
	enabled, err := h.webhookRepo.IssueSyncEnabled(ctx, repoID)
	if err != nil {
		slog.Warn("check issue sync config for webhook events", slog.Int("repository_id", repoID), slog.Any("error", err))
	}
	if enabled {
		events = append(events, managedIssueWebhookEvents...)
	}
	return events
}

// mergeWebhookEvents returns the desired managed events followed by remote
// subscriptions Windshift does not manage. Managed events that are no longer
// desired are dropped, so disabling issue sync unsubscribes issue traffic while
// an admin's unrelated subscriptions survive.
func mergeWebhookEvents(desired, existing []string) []string {
	managed := managedWebhookEventSet()
	merged := make([]string, 0, len(desired)+len(existing))
	seen := make(map[string]struct{}, len(desired)+len(existing))
	appendEvent := func(event string) {
		event = strings.TrimSpace(event)
		if event == "" {
			return
		}
		if _, ok := seen[event]; ok {
			return
		}
		seen[event] = struct{}{}
		merged = append(merged, event)
	}
	for _, event := range desired {
		appendEvent(event)
	}
	for _, event := range existing {
		if _, isManaged := managed[strings.TrimSpace(event)]; isManaged {
			continue
		}
		appendEvent(event)
	}
	return merged
}

// managedWebhookEventSet is every event Windshift may add to or remove from a
// hook. Everything else is the admin's. Forgejo expands the "issues"
// subscription into the issue_assign/issue_label/issue_milestone switches and
// returns those names on GET, so they belong to the managed set as well;
// otherwise disabling issue sync would send them back on the next PATCH.
func managedWebhookEventSet() map[string]struct{} {
	managed := []string{
		"issues", "issue_comment", "issue_assign", "issue_label", "issue_milestone",
	}
	set := make(map[string]struct{}, len(managedBaseWebhookEvents)+len(managed))
	for _, event := range managedBaseWebhookEvents {
		set[event] = struct{}{}
	}
	for _, event := range managed {
		set[event] = struct{}{}
	}
	return set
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
	return h.providerCallbackURL(providerType, key, base)
}

func (h *SCMItemLinksHandler) providerCallbackURL(providerType, key, base string) string {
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
		Managed:      managedWebhookProvider(access.ProviderType),
		Events:       h.webhookEventsForRepository(r.Context(), repoID, access.ProviderType),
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
	response.PendingCleanup = config.PendingExternalID != ""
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
// the returned values manually; managed providers register or update the hook
// through the API while preserving subscriptions they do not own.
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
	unlock := scmhooks.LockLifecycle()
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
	managedRemote := managedWebhookProvider(access.ProviderType)
	// Forgejo's and Gitea's hook edit handler ignores config.secret, so a
	// rotation must register a replacement hook and delete the old one. PATCH
	// stays in use for subscription-only changes on both providers.
	inPlaceSecretRotation := access.ProviderType == string(models.SCMProviderTypeGitHub)
	events := h.webhookEventsForRepository(r.Context(), repoID, access.ProviderType)
	var oldConfig *repository.SCMWebhookConfig
	updatedRemote := false
	registeredReplacement := false
	replacedExternalID := ""
	if managedRemote {
		if cfg, cfgErr := h.webhookRepo.GetConfig(r.Context(), repoID); cfgErr == nil {
			oldConfig = &cfg
		} else if !errors.Is(cfgErr, repository.ErrNotFound) {
			respondInternalError(w, r, cfgErr)
			return
		}

		if oldConfig != nil && oldConfig.PendingExternalID != "" {
			if err := h.deleteManagedWebhook(r.Context(), access, oldConfig.PendingExternalID); err != nil {
				slog.Warn("pending managed webhook cleanup failed",
					slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", err))
				respondServiceUnavailable(w, r, "A previous repository webhook replacement is still present at the source provider. Retry the rotation to finish its removal.")
				return
			}
			if err := h.webhookRepo.ClearPendingExternalID(r.Context(), repoID, oldConfig.PendingExternalID); err != nil {
				respondInternalError(w, r, err)
				return
			}
		}

		if inPlaceSecretRotation && oldConfig != nil && oldConfig.ExternalID != "" {
			// Update the existing hook in place. The old ID and URL stay valid
			// until the new config is committed, so a failure never strands it.
			err = h.updateManagedWebhook(r.Context(), access, oldConfig.ExternalID, newKey, secret, events)
			if err == nil {
				externalID = oldConfig.ExternalID
				updatedRemote = true
			} else if !errors.Is(err, scm.ErrNotFound) && !errors.Is(err, scm.ErrWebhookUpdateUnsupported) {
				slog.Warn("update managed webhook failed", slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", err))
				respondBadRequest(w, r, "Failed to update the repository webhook. Ensure the connection can manage repository hooks and still has access to this repository.")
				return
			}
			// A 404 means the hook was removed outside Windshift; fall through
			// and register a fresh one.
		}
		if externalID == "" {
			// A replacement hook starts from scratch, so carry over the
			// subscriptions the outgoing hook had (admin-added events and the
			// provider's expanded issue events) before registering it.
			if !inPlaceSecretRotation && oldConfig != nil && oldConfig.ExternalID != "" {
				merged, mergeErr := h.mergedRemoteEvents(r.Context(), access, oldConfig.ExternalID, events)
				if mergeErr != nil {
					slog.Warn("read existing managed webhook failed", slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", mergeErr))
					respondBadRequest(w, r, "Failed to read the existing repository webhook, so its subscriptions cannot be preserved. Retry the rotation.")
					return
				}
				events = merged
			}
			externalID, err = h.registerManagedWebhook(r.Context(), access, newKey, secret, events)
			if err != nil {
				slog.Warn("register managed webhook failed", slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", err))
				respondBadRequest(w, r, "Failed to register the repository webhook. Ensure the connection can manage repository hooks and still has access to this repository.")
				return
			}
			registeredReplacement = true
			if oldConfig != nil && oldConfig.ExternalID != "" && oldConfig.ExternalID != externalID {
				replacedExternalID = oldConfig.ExternalID
			}
		}
	}

	eventsJSON, _ := json.Marshal(events)
	key, err := h.webhookRepo.RotateConfigWithPending(r.Context(), repoID, newKey, encrypted, string(eventsJSON), externalID, replacedExternalID, managedRemote)
	if err != nil {
		if managedRemote {
			// Compensation must survive the request context that just failed.
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
			defer cancel()
			if updatedRemote && oldConfig != nil {
				// Restore the previous remote config so the still-current local
				// row keeps working after a store failure.
				oldSecret, decryptErr := h.encryption.Decrypt(oldConfig.EncryptedSecret)
				if decryptErr == nil {
					if rollbackErr := h.updateManagedWebhook(cleanupCtx, access, oldConfig.ExternalID, oldConfig.WebhookKey, oldSecret, webhookEventsFromConfig(oldConfig.Events)); rollbackErr != nil {
						slog.Warn("rollback of updated managed webhook failed", slog.String("component", "scm"), slog.Any("error", rollbackErr))
					}
				}
			} else if registeredReplacement && externalID != "" {
				if cleanupErr := h.deleteManagedWebhook(cleanupCtx, access, externalID); cleanupErr != nil {
					slog.Warn("cleanup of failed managed webhook registration failed", slog.String("component", "scm"), slog.Any("error", cleanupErr))
				}
			}
		}
		respondInternalError(w, r, err)
		return
	}

	pendingCleanup := false
	if replacedExternalID != "" {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if cleanupErr := h.deleteManagedWebhook(cleanupCtx, access, replacedExternalID); cleanupErr != nil {
			slog.Warn("delete of replaced managed webhook failed",
				slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", cleanupErr))
			pendingCleanup = true
		} else if clearErr := h.webhookRepo.ClearPendingExternalID(cleanupCtx, repoID, replacedExternalID); clearErr != nil {
			slog.Warn("clear pending managed webhook deletion failed",
				slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", clearErr))
			pendingCleanup = true
		}
	}
	if managedRemote && !pendingCleanup {
		h.recordWebhookProvisioningSuccess(r.Context(), repoID)
	}

	respondJSONOK(w, repoWebhookConfigResponse{
		ProviderType:   access.ProviderType,
		Managed:        managedRemote,
		Configured:     true,
		PendingCleanup: pendingCleanup,
		CallbackURL:    h.webhookCallbackURL(r, access.ProviderType, key),
		Secret:         secret,
		Events:         events,
		Active:         true,
	})
}

// EnsureManagedWebhook provisions or repairs the managed hook for a linked
// repository without rotating its secret. Issue sync calls it once when it is
// enabled so a denied registration is not retried on every poll.
func (h *SCMItemLinksHandler) EnsureManagedWebhook(ctx context.Context, repoID int) error {
	access, err := h.webhookRepo.GetRepositoryAccess(ctx, repoID)
	if err != nil {
		return err
	}
	if !managedWebhookProvider(access.ProviderType) {
		return ErrManagedWebhookUnsupported
	}
	if strings.TrimSpace(h.baseURL) == "" {
		return ErrWebhookCallbackUnavailable
	}

	unlock := scmhooks.LockLifecycle()
	defer unlock()

	events := h.webhookEventsForRepository(ctx, repoID, access.ProviderType)
	eventsJSON, _ := json.Marshal(events)

	config, err := h.webhookRepo.GetConfig(ctx, repoID)
	if errors.Is(err, repository.ErrNotFound) {
		return h.provisionManagedWebhookConfig(ctx, repoID, access, events, string(eventsJSON), "", "", "", "")
	}
	if err != nil {
		return err
	}
	if config.ExternalID == "" {
		// Repair after the remote hook disappeared: keep the key the receiver
		// already serves and only replace the remote registration.
		secret, decryptErr := h.encryption.Decrypt(config.EncryptedSecret)
		if decryptErr != nil {
			return decryptErr
		}
		return h.provisionManagedWebhookConfig(ctx, repoID, access, events, string(eventsJSON), config.WebhookKey, secret, config.EncryptedSecret, config.PendingExternalID)
	}

	secret, err := h.encryption.Decrypt(config.EncryptedSecret)
	if err != nil {
		return err
	}
	if err := h.updateManagedWebhook(ctx, access, config.ExternalID, config.WebhookKey, secret, events); err != nil {
		if errors.Is(err, scm.ErrNotFound) {
			// The hook was removed outside Windshift; register a fresh one with
			// the same callback key and secret.
			return h.provisionManagedWebhookConfig(ctx, repoID, access, events, string(eventsJSON), config.WebhookKey, secret, config.EncryptedSecret, config.PendingExternalID)
		}
		return err
	}
	return h.webhookRepo.UpdateEvents(ctx, repoID, string(eventsJSON))
}

// RefreshManagedWebhookEvents reconciles the remote subscription set with the
// current issue-sync state. It updates an existing managed hook and never
// registers a new one, so disabling sync does not create a hook.
func (h *SCMItemLinksHandler) RefreshManagedWebhookEvents(ctx context.Context, repoID int) error {
	access, err := h.webhookRepo.GetRepositoryAccess(ctx, repoID)
	if err != nil {
		return err
	}
	if !managedWebhookProvider(access.ProviderType) {
		return nil
	}

	// Take the lifecycle lock before reading credentials: a rotation between
	// the read and the remote update would otherwise push the old callback URL
	// back to the provider.
	unlock := scmhooks.LockLifecycle()
	defer unlock()

	config, err := h.webhookRepo.GetConfig(ctx, repoID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if config.ExternalID == "" {
		return nil
	}
	secret, err := h.encryption.Decrypt(config.EncryptedSecret)
	if err != nil {
		return err
	}

	events := h.webhookEventsForRepository(ctx, repoID, access.ProviderType)
	if err := h.updateManagedWebhook(ctx, access, config.ExternalID, config.WebhookKey, secret, events); err != nil {
		return err
	}
	eventsJSON, _ := json.Marshal(events)
	return h.webhookRepo.UpdateEvents(ctx, repoID, string(eventsJSON))
}

// provisionManagedWebhookConfig registers a hook. Empty key/secret generate
// fresh credentials; repair passes the existing ones so the local row and the
// receiver keep matching. pendingExternalID carries an outgoing hook whose
// deletion is still owed so it is not forgotten by the repair write.
func (h *SCMItemLinksHandler) provisionManagedWebhookConfig(ctx context.Context, repoID int, access repository.SCMWebhookRepositoryAccess, events []string, eventsJSON, key, secret, encrypted, pendingExternalID string) error {
	if key == "" || secret == "" {
		generatedSecret, err := randomWebhookValue(32)
		if err != nil {
			return err
		}
		secret = generatedSecret
	}
	if encrypted == "" {
		var err error
		encrypted, err = h.encryption.Encrypt(secret)
		if err != nil {
			return err
		}
	}
	if key == "" {
		var err error
		key, err = randomWebhookValue(18)
		if err != nil {
			return err
		}
	}
	externalID, err := h.registerManagedWebhook(ctx, access, key, secret, events)
	if err != nil {
		return err
	}
	if pendingExternalID == externalID {
		pendingExternalID = ""
	}
	if _, err := h.webhookRepo.RotateConfigWithPending(ctx, repoID, key, encrypted, eventsJSON, externalID, pendingExternalID, false); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if cleanupErr := h.deleteManagedWebhook(cleanupCtx, access, externalID); cleanupErr != nil {
			slog.Warn("cleanup of failed managed webhook registration failed", slog.String("component", "scm"), slog.Any("error", cleanupErr))
		}
		return err
	}
	if pendingExternalID != "" {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if cleanupErr := h.deleteManagedWebhook(cleanupCtx, access, pendingExternalID); cleanupErr != nil {
			slog.Warn("cleanup of pending managed webhook failed",
				slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", cleanupErr))
		} else if clearErr := h.webhookRepo.ClearPendingExternalID(cleanupCtx, repoID, pendingExternalID); clearErr != nil {
			slog.Warn("clear pending managed webhook deletion failed",
				slog.String("component", "scm"), slog.Int("repository_id", repoID), slog.Any("error", clearErr))
		}
	}
	return nil
}

func (h *SCMItemLinksHandler) managedWebhookTarget(ctx context.Context, access repository.SCMWebhookRepositoryAccess) (provider scm.Provider, owner, repo string, err error) {
	return resolveManagedWebhookTarget(ctx, h.credResolver, access)
}

// resolveManagedWebhookTarget loads the provider and repository coordinates for
// a linked repository. Shared by registration, rotation, and cleanup paths.
func resolveManagedWebhookTarget(ctx context.Context, resolver *scm.CredentialResolver, access repository.SCMWebhookRepositoryAccess) (provider scm.Provider, owner, repo string, err error) {
	if resolver == nil {
		return nil, "", "", errors.New("SCM credential resolver is not configured")
	}
	owner, repo, ok := utils.SplitRepositoryPath(access.RepositoryName)
	if !ok {
		return nil, "", "", errors.New("invalid repository name")
	}
	provider, err = resolver.GetProviderForConnection(ctx, access.ConnectionID)
	if err != nil {
		return nil, "", "", err
	}
	return provider, owner, repo, nil
}

func (h *SCMItemLinksHandler) registerManagedWebhook(ctx context.Context, access repository.SCMWebhookRepositoryAccess, key, secret string, events []string) (string, error) {
	if strings.TrimSpace(h.baseURL) == "" {
		return "", ErrWebhookCallbackUnavailable
	}
	provider, owner, repo, err := h.managedWebhookTarget(ctx, access)
	if err != nil {
		return "", err
	}
	callback := h.providerCallbackURL(access.ProviderType, key, h.baseURL)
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
	_, ok = h.webhookRepoAdmin(w, r, repoID)
	if !ok {
		return
	}
	unlock := scmhooks.LockLifecycle()
	defer unlock()

	_, configErr := h.webhookRepo.GetConfig(r.Context(), repoID)
	if configErr != nil && !errors.Is(configErr, repository.ErrNotFound) {
		respondInternalError(w, r, configErr)
		return
	}
	if configErr == nil {
		if err := removeManagedRepositoryWebhooks(r.Context(), h.webhookRepo, h.credResolver, repoID); err != nil {
			respondServiceUnavailable(w, r, "Could not remove the webhook from the source provider. Retry the deletion.")
			return
		}
	}
	if err := h.webhookRepo.DeleteConfig(r.Context(), repoID); err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSONOK(w, map[string]bool{"deleted": true})
}

func (h *SCMItemLinksHandler) updateManagedWebhook(ctx context.Context, access repository.SCMWebhookRepositoryAccess, externalID, key, secret string, events []string) error {
	if strings.TrimSpace(h.baseURL) == "" {
		return ErrWebhookCallbackUnavailable
	}
	provider, owner, repo, err := h.managedWebhookTarget(ctx, access)
	if err != nil {
		return err
	}
	updater, ok := provider.(scm.WebhookUpdater)
	if !ok {
		return scm.ErrWebhookUpdateUnsupported
	}
	// Preserve remote subscriptions Windshift does not manage.
	merged, err := mergedWebhookEvents(ctx, provider, owner, repo, externalID, events)
	if err != nil {
		return err
	}
	events = merged
	return updater.UpdateWebhook(ctx, owner, repo, externalID, scm.WebhookOptions{
		URL:         h.providerCallbackURL(access.ProviderType, key, h.baseURL),
		Secret:      secret,
		Events:      events,
		ContentType: "json",
	})
}

// mergedRemoteEvents reads the current remote subscription set for a linked
// repository and merges it with the desired managed events.
func (h *SCMItemLinksHandler) mergedRemoteEvents(ctx context.Context, access repository.SCMWebhookRepositoryAccess, externalID string, desired []string) ([]string, error) {
	provider, owner, repo, err := h.managedWebhookTarget(ctx, access)
	if err != nil {
		return nil, err
	}
	return mergedWebhookEvents(ctx, provider, owner, repo, externalID, desired)
}

// mergedWebhookEvents keeps the admin's subscriptions and Windshift's desired
// managed set. A missing remote hook contributes nothing.
func mergedWebhookEvents(ctx context.Context, provider any, owner, repo, externalID string, desired []string) ([]string, error) {
	getter, ok := provider.(scm.WebhookGetter)
	if !ok {
		return desired, nil
	}
	existing, err := getter.GetWebhook(ctx, owner, repo, externalID)
	if errors.Is(err, scm.ErrNotFound) {
		return desired, nil
	}
	if err != nil {
		return nil, err
	}
	return mergeWebhookEvents(desired, existing.Events), nil
}

func webhookEventsFromConfig(raw string) []string {
	var events []string
	if json.Unmarshal([]byte(raw), &events) == nil && len(events) > 0 {
		return events
	}
	return append([]string{}, managedBaseWebhookEvents...)
}

func (h *SCMItemLinksHandler) deleteManagedWebhook(ctx context.Context, access repository.SCMWebhookRepositoryAccess, externalID string) error {
	provider, owner, repo, err := h.managedWebhookTarget(ctx, access)
	if err != nil {
		return err
	}
	if err := provider.DeleteWebhook(ctx, owner, repo, externalID); err != nil && !errors.Is(err, scm.ErrNotFound) {
		return err
	}
	return nil
}

// removeManagedRepositoryWebhooks removes every remote hook ID recorded for a
// linked repository before the caller cascades its local rows. GitHub and
// Forgejo/Gitea share the managed path; GitLab webhooks stay manual. Both the
// current hook and an outgoing hook whose deletion is still owed are removed,
// and a provider 404 counts as already gone.
func removeManagedRepositoryWebhooks(ctx context.Context, webhookRepo *repository.SCMWebhookRepository, resolver *scm.CredentialResolver, repoID int) error {
	access, err := webhookRepo.GetRepositoryAccess(ctx, repoID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !managedWebhookProvider(access.ProviderType) {
		return nil
	}
	config, err := webhookRepo.GetConfig(ctx, repoID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	ids := make([]string, 0, 2)
	for _, id := range []string{config.ExternalID, config.PendingExternalID} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	provider, owner, repo, err := resolveManagedWebhookTarget(ctx, resolver, access)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := provider.DeleteWebhook(ctx, owner, repo, id); err != nil && !errors.Is(err, scm.ErrNotFound) {
			return err
		}
	}
	return nil
}

// recordWebhookProvisioningSuccess replaces a provisioning failure recorded by
// the settings-save path after a manual repair (for example a secret rotation).
func (h *SCMItemLinksHandler) recordWebhookProvisioningSuccess(ctx context.Context, repoID int) {
	if h.issueSyncService == nil {
		return
	}
	enabled, err := h.webhookRepo.IssueSyncEnabled(ctx, repoID)
	if err != nil || !enabled {
		return
	}
	if err := h.issueSyncService.RecordWebhookProvisioning(ctx, repoID, nil); err != nil {
		slog.Warn("record issue sync webhook provisioning", slog.Int("repository_id", repoID), slog.Any("error", err))
	}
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

// forgeWebhookPayload covers the fields GitHub and Forgejo share for issue
// events: the repository id for binding, the issue number for targeted
// reconciliation, and the release tag for the repository-sync path.
type forgeWebhookPayload struct {
	Action string `json:"action"`
	Number int    `json:"number"`
	Issue  *struct {
		Number int    `json:"number"`
		State  string `json:"state"`
	} `json:"issue"`
	Comment *struct {
		ID int64 `json:"id"`
	} `json:"comment"`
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

func (p forgeWebhookPayload) issueNumber() int {
	if p.Issue != nil && p.Issue.Number > 0 {
		return p.Issue.Number
	}
	return p.Number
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

// isIssueWebhookEvent reports whether the delivery should be reconciled as a
// single issue instead of triggering a repository-wide PR sync.
func isIssueWebhookEvent(eventType string) bool {
	return eventType == "issues" || eventType == "issue_comment"
}

// ignoreIssueAction filters actions with no inbound representation. A deleted
// issue cannot be fetched, so the next full poll owns the disappearance.
func ignoreIssueAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "deleted", "delete", "transferred", "unpinned":
		return true
	default:
		return false
	}
}

// ReceiveRepoWebhook validates and deduplicates a provider delivery, then
// schedules targeted issue reconciliation or a repository sync. Polling
// remains the recovery path for missed deliveries.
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
		h.receiveForgeWebhook(w, r, target, secret, forgeGitHub)
	case string(models.SCMProviderTypeGitea):
		h.receiveForgeWebhook(w, r, target, secret, forgeGitea)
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

// forgeFlavor selects the provider-specific event, signature, and delivery
// headers while sharing payload decoding and dispatch.
type forgeFlavor int

const (
	forgeGitHub forgeFlavor = iota
	forgeGitea
)

func (f forgeFlavor) eventHeaders() []string {
	if f == forgeGitHub {
		return []string{"X-GitHub-Event"}
	}
	// Forgejo renamed the headers but still sends the Gitea names; accept both.
	return []string{"X-Forgejo-Event", "X-Gitea-Event"}
}

func (f forgeFlavor) deliveryHeaders() []string {
	if f == forgeGitHub {
		return []string{"X-GitHub-Delivery"}
	}
	return []string{"X-Forgejo-Delivery", "X-Gitea-Delivery"}
}

// signatureHeaders returns the ordered signature candidates for a flavor.
// GitHub prefixes the hex digest; Forgejo sends a bare HMAC-SHA256 digest.
func (f forgeFlavor) signatureHeaders() []string {
	if f == forgeGitHub {
		return []string{"X-Hub-Signature-256"}
	}
	return []string{"X-Forgejo-Signature", "X-Gitea-Signature", "X-Hub-Signature-256"}
}

func (f forgeFlavor) label() string {
	if f == forgeGitHub {
		return "GitHub"
	}
	return "Forgejo"
}

func headerValue(r *http.Request, names []string) string {
	for _, name := range names {
		if value := strings.TrimSpace(r.Header.Get(name)); value != "" {
			return value
		}
	}
	return ""
}

func (h *SCMItemLinksHandler) receiveForgeWebhook(w http.ResponseWriter, r *http.Request, target repository.SCMWebhookTarget, secret string, flavor forgeFlavor) {
	body, ok := readWebhookBody(w, r)
	if !ok {
		return
	}

	signature := headerValue(r, flavor.signatureHeaders())
	if !validForgeSignature(signature, body, secret) {
		respondJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
		return
	}

	eventType := strings.ToLower(headerValue(r, flavor.eventHeaders()))
	if eventType == "ping" {
		respondJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
		return
	}
	switch eventType {
	case "push", "pull_request", "release", "issues", "issue_comment":
	default:
		respondJSON(w, http.StatusAccepted, map[string]bool{"ignored": true})
		return
	}

	var payload forgeWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		respondBadRequest(w, r, "Invalid "+flavor.label()+" webhook JSON")
		return
	}
	if strconv.FormatInt(payload.Repository.ID, 10) != target.RepositoryExternalID {
		respondJSON(w, http.StatusForbidden, map[string]string{"error": "repository mismatch"})
		return
	}
	deliveryID := headerValue(r, flavor.deliveryHeaders())
	if deliveryID == "" {
		deliveryID = bodyDigest(body)
	}
	summary, _ := json.Marshal(map[string]any{
		"event": eventType, "repository_id": payload.Repository.ID,
		"path": payload.Repository.FullName, "action": payload.Action,
		"issue": payload.issueNumber(), "comment_id": payload.commentID(),
		"ref": payload.Ref, "tag": payload.Release.TagName,
	})

	if isIssueWebhookEvent(eventType) {
		if ignoreIssueAction(payload.Action) {
			respondJSON(w, http.StatusAccepted, map[string]bool{"ignored": true})
			return
		}
		issueNumber := payload.issueNumber()
		if issueNumber <= 0 {
			respondBadRequest(w, r, "Webhook payload has no issue number")
			return
		}
		h.acceptIssueWebhookDelivery(w, r, target, deliveryID, eventType, issueNumber, string(summary))
		return
	}

	h.acceptWebhookDelivery(w, r, target, deliveryID, eventType, string(summary))
}

func (p forgeWebhookPayload) commentID() int64 {
	if p.Comment == nil {
		return 0
	}
	return p.Comment.ID
}

// validForgeSignature accepts GitHub's "sha256=" prefix and Forgejo's bare
// hex digest of the raw body.
func validForgeSignature(signature string, body []byte, secret string) bool {
	if signature == "" {
		return false
	}
	digest := strings.TrimPrefix(signature, "sha256=")
	provided, err := hex.DecodeString(digest)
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
		completeCtx, completeCancel := context.WithTimeout(baseCtx, 10*time.Second)
		defer completeCancel()
		if updateErr := h.webhookRepo.CompleteDelivery(completeCtx, target.ID, deliveryID, status, errorMessage, time.Since(started)); updateErr != nil {
			slog.Warn("SCM webhook delivery update failed", slog.Int("webhook_id", target.ID), slog.Any("error", updateErr))
		}
	}()
}

// acceptIssueWebhookDelivery records the delivery and hands the issue to the
// coalescer. Without an enabled issue sync config the delivery is a no-op so
// it does not stay pending forever.
func (h *SCMItemLinksHandler) acceptIssueWebhookDelivery(w http.ResponseWriter, r *http.Request, target repository.SCMWebhookTarget, deliveryID, eventType string, issueNumber int, summary string) {
	inserted, err := h.webhookRepo.RecordPendingDelivery(r.Context(), target.ID, deliveryID, eventType, summary)
	if err != nil {
		respondInternalError(w, r, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	if !inserted {
		return
	}

	if h.issueReconciler != nil && h.issueReconciler.Enqueue(target.ID, target.WorkspaceRepositoryID, issueNumber, deliveryID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if err := h.webhookRepo.CompleteDelivery(ctx, target.ID, deliveryID, "processed", "", 0); err != nil {
		slog.Warn("issue webhook delivery update failed", slog.Int("webhook_id", target.ID), slog.Any("error", err))
	}
}
