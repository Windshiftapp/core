package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"windshift/internal/database"
)

// SCMGitHubAppProvider is the provider projection used by the manifest flow.
// It deliberately contains encrypted material only, never a decrypted secret.
type SCMGitHubAppProvider struct {
	ID                int
	Slug              string
	Name              string
	BaseURL           string
	AppID             string
	AppSlug           string
	HTMLURL           string
	OwnerLogin        string
	InstallationID    string
	InstallationLogin string
	PrivateKeyEnc     string
	OrgID             int64
	OrgIDValid        bool
	Enabled           bool
}

// SCMGitHubAppManifestUpdate carries the credentials returned by GitHub's
// manifest conversion. Secrets are encrypted by the caller.
type SCMGitHubAppManifestUpdate struct {
	Name                       string
	AppID                      string
	AppSlug                    string
	HTMLURL                    string
	OwnerLogin                 string
	OwnerID                    int64
	PrivateKeyEncrypted        string
	OAuthClientID              string
	OAuthClientSecretEncrypted string
	WebhookSecretEncrypted     string
}

// SCMGitHubAppRepository owns persistence for GitHub App provider rows.
type SCMGitHubAppRepository struct {
	db database.Database
}

func NewSCMGitHubAppRepository(db database.Database) *SCMGitHubAppRepository {
	return &SCMGitHubAppRepository{db: db}
}

// CreateDraft inserts a disabled GitHub App provider before the browser visits
// GitHub. The slug is supplied by the caller so it can retry on collisions.
func (r *SCMGitHubAppRepository) CreateDraft(ctx context.Context, slug, name string) (int, error) {
	var id int64
	err := r.db.QueryRowWriteContext(ctx, `
		INSERT INTO scm_providers
			(slug, name, provider_type, auth_method, enabled, is_default, scopes)
		VALUES (?, ?, 'github', 'github_app', false, false, '')
		RETURNING id
	`, slug, name).Scan(&id)
	if err != nil {
		if database.IsUniqueConstraintError(err) {
			return 0, ErrDuplicateEntry
		}
		return 0, fmt.Errorf("create GitHub App draft provider: %w", err)
	}
	return int(id), nil
}

// Get returns a GitHub App provider or ErrNotFound.
func (r *SCMGitHubAppRepository) Get(ctx context.Context, id int) (*SCMGitHubAppProvider, error) {
	var p SCMGitHubAppProvider
	var baseURL, appID, appSlug, htmlURL, ownerLogin, installationID, installationLogin, privateKey sql.NullString
	var orgID sql.NullInt64
	err := r.db.QueryRowContext(ctx, `
		SELECT id, slug, name, base_url, github_app_id, github_app_slug, github_app_html_url,
		       github_app_owner_login, github_app_installation_id,
		       github_app_installation_login, github_app_private_key_encrypted,
		       github_org_id, enabled
		FROM scm_providers
		WHERE id = ? AND provider_type = 'github' AND auth_method = 'github_app'
	`, id).Scan(
		&p.ID, &p.Slug, &p.Name, &baseURL, &appID, &appSlug, &htmlURL,
		&ownerLogin, &installationID, &installationLogin, &privateKey,
		&orgID, &p.Enabled,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load GitHub App provider %d: %w", id, err)
	}
	p.BaseURL = baseURL.String
	p.AppID = appID.String
	p.AppSlug = appSlug.String
	p.HTMLURL = htmlURL.String
	p.OwnerLogin = ownerLogin.String
	p.InstallationID = installationID.String
	p.InstallationLogin = installationLogin.String
	p.PrivateKeyEnc = privateKey.String
	p.OrgID = orgID.Int64
	p.OrgIDValid = orgID.Valid
	return &p, nil
}

// UpdateManifest stores the app registration returned by the manifest
// conversion. It refuses to overwrite an app that is already configured.
func (r *SCMGitHubAppRepository) UpdateManifest(ctx context.Context, id int, update SCMGitHubAppManifestUpdate) error {
	result, err := r.db.ExecWriteContext(ctx, `
		UPDATE scm_providers SET
			name = ?, github_app_id = ?, github_app_slug = ?, github_app_html_url = ?,
			github_app_owner_login = ?, github_org_id = ?,
			github_app_private_key_encrypted = ?,
			oauth_client_id = ?, oauth_client_secret_encrypted = ?,
			github_app_webhook_secret_encrypted = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND (github_app_id IS NULL OR github_app_id = '')
	`, update.Name, update.AppID, update.AppSlug, update.HTMLURL,
		update.OwnerLogin, update.OwnerID, update.PrivateKeyEncrypted,
		nullStringValue(update.OAuthClientID), nullStringValue(update.OAuthClientSecretEncrypted),
		nullStringValue(update.WebhookSecretEncrypted), id)
	if err != nil {
		return fmt.Errorf("update GitHub App manifest for provider %d: %w", id, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read GitHub App manifest update result: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("GitHub App provider %d is already configured", id)
	}
	return nil
}

// ErrGitHubAppInstallationBound means the provider already has a different
// installation. Replacing it would silently change credentials for every
// workspace connection using this provider.
var ErrGitHubAppInstallationBound = errors.New("GitHub App provider already has a different installation")

// SetInstallationBinding stores an installation chosen by an administrator
// without allowing an existing binding to be replaced. It is the shared write
// path for admin edits; rebinding requires an explicit migration, not a
// routine provider update, because workspace connections resolve credentials
// through this provider.
func (r *SCMGitHubAppRepository) SetInstallationBinding(ctx context.Context, id int, installationID string) error {
	return setInstallationBinding(ctx, r.db, id, installationID)
}

// SetInstallationBindingTx is the transaction-scoped form used when the binding
// must commit atomically with the provider edit.
func (r *SCMGitHubAppRepository) SetInstallationBindingTx(ctx context.Context, tx database.Tx, id int, installationID string) error {
	return setInstallationBinding(ctx, tx, id, installationID)
}

type installationBindingWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func setInstallationBinding(ctx context.Context, q installationBindingWriter, id int, installationID string) error {
	if installationID == "" {
		return nil
	}
	result, err := q.ExecContext(ctx, `
		UPDATE scm_providers SET github_app_installation_id = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
		  AND (github_app_installation_id IS NULL
		       OR github_app_installation_id = ''
		       OR github_app_installation_id = ?)
	`, installationID, id, installationID)
	if err != nil {
		return fmt.Errorf("store GitHub App installation binding for provider %d: %w", id, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read GitHub App installation binding result for provider %d: %w", id, err)
	}
	if rows > 0 {
		return nil
	}

	var current sql.NullString
	err = q.QueryRowContext(ctx, `SELECT github_app_installation_id FROM scm_providers WHERE id = ?`, id).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read GitHub App installation binding for provider %d: %w", id, err)
	}
	if current.Valid && current.String != "" && current.String != installationID {
		return ErrGitHubAppInstallationBound
	}
	return fmt.Errorf("store GitHub App installation binding for provider %d: no rows updated", id)
}

// SetInstallation stores a verified installation and enables the provider. A
// retry with the same installation ID is idempotent; a different ID is refused.
func (r *SCMGitHubAppRepository) SetInstallation(ctx context.Context, id int, installationID, accountLogin string, accountID int64) error {
	result, err := r.db.ExecWriteContext(ctx, `
		UPDATE scm_providers SET
			github_app_installation_id = ?, github_app_installation_login = ?,
			github_org_id = ?, enabled = true, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
		  AND (github_app_installation_id IS NULL
		       OR github_app_installation_id = ''
		       OR github_app_installation_id = ?)
	`, installationID, accountLogin, accountID, id, installationID)
	if err != nil {
		return fmt.Errorf("store GitHub App installation for provider %d: %w", id, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read GitHub App installation update result: %w", err)
	}
	if rows > 0 {
		return nil
	}

	var current sql.NullString
	err = r.db.QueryRowContext(ctx, `SELECT github_app_installation_id FROM scm_providers WHERE id = ?`, id).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read GitHub App installation binding for provider %d: %w", id, err)
	}
	if current.Valid && current.String != "" && current.String != installationID {
		return ErrGitHubAppInstallationBound
	}
	return fmt.Errorf("store GitHub App installation for provider %d: no rows updated", id)
}

// EnsureDefault makes the provider the default only when no other provider is.
func (r *SCMGitHubAppRepository) EnsureDefault(ctx context.Context, id int) error {
	_, err := r.db.ExecWriteContext(ctx, `
		UPDATE scm_providers SET is_default = true
		WHERE id = ? AND NOT EXISTS (SELECT 1 FROM scm_providers WHERE is_default = true AND id <> ?)
	`, id, id)
	if err != nil {
		return fmt.Errorf("set default GitHub App provider %d: %w", id, err)
	}
	return nil
}

func nullStringValue(value string) any {
	if value == "" {
		return nil
	}
	return value
}
