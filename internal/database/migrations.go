package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"windshift/internal/models"
)

// pgJSONBColumnsCheck reports whether every named column already has the
// JSONB type, so type-conversion migrations stamp instead of re-running.
func pgJSONBColumnsCheck(columns ...[2]string) func(Database) (bool, error) {
	return func(db Database) (bool, error) {
		for _, column := range columns {
			var count int
			err := db.QueryRow(fmt.Sprintf(
				"SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='%s' AND column_name='%s' AND data_type='jsonb'",
				column[0], column[1],
			)).Scan(&count)
			if err != nil {
				return false, err
			}
			if count == 0 {
				return false, nil
			}
		}
		return true, nil
	}
}

const zammadSchemaMigrationSQLite = `
	CREATE TABLE zammad_connections (
		provider_id TEXT PRIMARY KEY,
		credential_id INTEGER NOT NULL,
		base_url TEXT NOT NULL,
		default_group_id INTEGER,
		default_group_name TEXT DEFAULT '',
		allowed_group_ids TEXT NOT NULL DEFAULT '[]',
		default_customer TEXT NOT NULL,
		correlation_field TEXT NOT NULL DEFAULT 'windshift_item_key',
		closed_state_ids TEXT NOT NULL DEFAULT '[]',
		completion_status_id INTEGER,
		applies_to_all_workspaces BOOLEAN NOT NULL DEFAULT false,
		last_tested_at DATETIME,
		last_test_error TEXT DEFAULT '',
		created_by INTEGER,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (provider_id) REFERENCES integration_providers(id) ON DELETE CASCADE,
		FOREIGN KEY (credential_id) REFERENCES action_credentials(id) ON DELETE RESTRICT,
		FOREIGN KEY (completion_status_id) REFERENCES statuses(id) ON DELETE SET NULL,
		FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
	);
	CREATE INDEX idx_zammad_connections_credential ON zammad_connections(credential_id);
	CREATE TABLE zammad_connection_workspaces (
		provider_id TEXT NOT NULL,
		workspace_id INTEGER NOT NULL,
		PRIMARY KEY (provider_id, workspace_id),
		FOREIGN KEY (provider_id) REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
		FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE
	);
	CREATE INDEX idx_zammad_connection_workspaces_workspace ON zammad_connection_workspaces(workspace_id);
	CREATE TABLE zammad_ticket_links (
		id TEXT PRIMARY KEY,
		item_id INTEGER NOT NULL,
		provider_id TEXT NOT NULL,
		item_integration_link_id TEXT,
		ticket_id INTEGER,
		ticket_number TEXT DEFAULT '',
		ticket_url TEXT DEFAULT '',
		group_id INTEGER,
		group_name TEXT DEFAULT '',
		correlation_key TEXT NOT NULL,
		sync_state TEXT NOT NULL DEFAULT 'pending',
		creating_started_at DATETIME,
		last_status_id INTEGER,
		last_status_name TEXT DEFAULT '',
		last_synced_at DATETIME,
		last_error TEXT DEFAULT '',
		completion_applied BOOLEAN NOT NULL DEFAULT false,
		sync_lock_until DATETIME,
		created_by INTEGER,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
		FOREIGN KEY (provider_id) REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
		FOREIGN KEY (item_integration_link_id) REFERENCES item_integration_links(id) ON DELETE SET NULL,
		FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL,
		UNIQUE(item_id, provider_id),
		UNIQUE(provider_id, ticket_id),
		UNIQUE(provider_id, correlation_key)
	);
	CREATE INDEX idx_zammad_ticket_links_item ON zammad_ticket_links(item_id);
	CREATE INDEX idx_zammad_ticket_links_sync ON zammad_ticket_links(sync_state, last_synced_at);
`

const zammadSchemaMigrationPostgres = `
	CREATE TABLE zammad_connections (
		provider_id TEXT PRIMARY KEY REFERENCES integration_providers(id) ON DELETE CASCADE,
		credential_id INTEGER NOT NULL REFERENCES action_credentials(id) ON DELETE RESTRICT,
		base_url TEXT NOT NULL,
		default_group_id INTEGER,
		default_group_name TEXT DEFAULT '',
		allowed_group_ids TEXT NOT NULL DEFAULT '[]',
		default_customer TEXT NOT NULL,
		correlation_field TEXT NOT NULL DEFAULT 'windshift_item_key',
		closed_state_ids TEXT NOT NULL DEFAULT '[]',
		completion_status_id INTEGER REFERENCES statuses(id) ON DELETE SET NULL,
		applies_to_all_workspaces BOOLEAN NOT NULL DEFAULT false,
		last_tested_at TIMESTAMPTZ,
		last_test_error TEXT DEFAULT '',
		created_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
		created_at TIMESTAMPTZ DEFAULT NOW(),
		updated_at TIMESTAMPTZ DEFAULT NOW()
	);
	CREATE INDEX idx_zammad_connections_credential ON zammad_connections(credential_id);
	CREATE TABLE zammad_connection_workspaces (
		provider_id TEXT NOT NULL REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
		workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
		PRIMARY KEY (provider_id, workspace_id)
	);
	CREATE INDEX idx_zammad_connection_workspaces_workspace ON zammad_connection_workspaces(workspace_id);
	CREATE TABLE zammad_ticket_links (
		id TEXT PRIMARY KEY,
		item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
		provider_id TEXT NOT NULL REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
		item_integration_link_id TEXT REFERENCES item_integration_links(id) ON DELETE SET NULL,
		ticket_id INTEGER,
		ticket_number TEXT DEFAULT '',
		ticket_url TEXT DEFAULT '',
		group_id INTEGER,
		group_name TEXT DEFAULT '',
		correlation_key TEXT NOT NULL,
		sync_state TEXT NOT NULL DEFAULT 'pending',
		creating_started_at TIMESTAMPTZ,
		last_status_id INTEGER,
		last_status_name TEXT DEFAULT '',
		last_synced_at TIMESTAMPTZ,
		last_error TEXT DEFAULT '',
		completion_applied BOOLEAN NOT NULL DEFAULT false,
		sync_lock_until TIMESTAMPTZ,
		created_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
		created_at TIMESTAMPTZ DEFAULT NOW(),
		updated_at TIMESTAMPTZ DEFAULT NOW(),
		UNIQUE(item_id, provider_id),
		UNIQUE(provider_id, ticket_id),
		UNIQUE(provider_id, correlation_key)
	);
	CREATE INDEX idx_zammad_ticket_links_item ON zammad_ticket_links(item_id);
	CREATE INDEX idx_zammad_ticket_links_sync ON zammad_ticket_links(sync_state, last_synced_at);
`

// Migration is one entry in the schema_migrations catalog. Version is a
// stable slug used as the schema_migrations primary key; Name is a human
// label. CheckSQLite / CheckPostgres are queries that return COUNT >= 1
// when the migration's effect is already present, used for retroactive
// backfill on existing installs upgrading past the introduction of the
// schema_migrations table. SQLite / Postgres carry the backend-specific
// DDL to apply when the check reports the effect is missing. ApplySQLite /
// ApplyPostgres are reserved for migrations that cannot be expressed as one
// transactional SQL body (notably SQLite table rebuilds that must toggle
// foreign_keys outside their transaction). Their matching SQL field contains
// a stable implementation marker that participates in checksum validation.
//
// An empty Check on a backend means the migration body always runs when
// the version isn't already stamped. An empty body on a backend means
// the migration is skipped on that backend — the row is still stamped
// so the catalog stays consistent across backends.
type Migration struct {
	Version         string
	Name            string
	CheckSQLite     string
	CheckPostgres   string
	CheckSQLiteFn   func(Database) (bool, error)
	CheckPostgresFn func(Database) (bool, error)
	SQLite          string
	Postgres        string
	ApplySQLite     func(Database) error
	ApplyPostgres   func(Database) error

	// ReconcileChecksum permits intentional edits to schema_* compatibility
	// wrappers. Applied wrappers are not rerun; their checksum is advanced.
	ReconcileChecksum bool

	// Superseded accepts checksums from before validation was enforced and
	// restamps them once. New schema changes still require a new migration.
	Superseded []string
}

// acceptsSuperseded reports whether stored is a checksum this migration's body
// carried in an earlier release.
func (m Migration) acceptsSuperseded(stored string) bool {
	return slices.Contains(m.Superseded, stored)
}

// Catalog is the ordered list of migrations applied via runPendingMigrations.
// New migrations append with a date-prefixed Version slug such as
// "20260514_widgets_archived_at". Order matters only between migrations
// with row dependencies; otherwise entries may be reordered freely.
//
// 0.8.6 squashed the historical catalog: 0.8.5 is the minimum supported
// schema, the compact catalog only carries the upgrades introduced after
// v0.8.5, and the Initialize implementations refuse databases without a
// valid canonical schema checkpoint before any migration runs. Retired
// schema_migrations rows on upgraded databases are ignored because the
// runner iterates the catalog, never the stored rows.
var Catalog = []Migration{
	{
		Version: "0000_baseline",
		Name:    "fresh-install baseline marker",
	},
	{
		Version:       "20260924_generic_import_jobs",
		Name:          "Generalize asset import jobs into a shared CSV import pipeline",
		CheckSQLite:   sqliteTableCheck("import_jobs"),
		CheckPostgres: pgTableCheck("import_jobs"),
		SQLite: `
			ALTER TABLE asset_import_jobs RENAME TO import_jobs;
			ALTER TABLE asset_import_uploads RENAME TO import_uploads;
			ALTER TABLE import_jobs RENAME COLUMN set_id TO scope_id;
			ALTER TABLE import_uploads RENAME COLUMN set_id TO scope_id;
			ALTER TABLE import_jobs ADD COLUMN kind TEXT NOT NULL DEFAULT 'asset';
			ALTER TABLE import_uploads ADD COLUMN kind TEXT NOT NULL DEFAULT 'asset';
			DROP INDEX IF EXISTS idx_asset_import_jobs_set_id;
			DROP INDEX IF EXISTS idx_asset_import_jobs_status;
			DROP INDEX IF EXISTS idx_asset_import_jobs_created_by;
			CREATE INDEX IF NOT EXISTS idx_import_jobs_scope ON import_jobs(scope_id);
			CREATE INDEX IF NOT EXISTS idx_import_jobs_status ON import_jobs(status);
			CREATE INDEX IF NOT EXISTS idx_import_jobs_created_by ON import_jobs(created_by);
		`,
		Postgres: `
			ALTER TABLE asset_import_jobs RENAME TO import_jobs;
			ALTER TABLE asset_import_uploads RENAME TO import_uploads;
			ALTER TABLE import_jobs RENAME COLUMN set_id TO scope_id;
			ALTER TABLE import_uploads RENAME COLUMN set_id TO scope_id;
			ALTER TABLE import_jobs ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'asset';
			ALTER TABLE import_uploads ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'asset';
			DROP INDEX IF EXISTS idx_asset_import_jobs_set_id;
			DROP INDEX IF EXISTS idx_asset_import_jobs_status;
			DROP INDEX IF EXISTS idx_asset_import_jobs_created_by;
			CREATE INDEX IF NOT EXISTS idx_import_jobs_scope ON import_jobs(scope_id);
			CREATE INDEX IF NOT EXISTS idx_import_jobs_status ON import_jobs(status);
			CREATE INDEX IF NOT EXISTS idx_import_jobs_created_by ON import_jobs(created_by);
		`,
	},
	{
		Version:       "20260814_workflow_transitions_from_all",
		Name:          "Allow workflow transitions from every other status",
		CheckSQLite:   "SELECT COUNT(*) FROM pragma_table_info('workflow_transitions') WHERE name='from_all_statuses'",
		CheckPostgres: "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='workflow_transitions' AND column_name='from_all_statuses'",
		SQLite:        "ALTER TABLE workflow_transitions ADD COLUMN from_all_statuses BOOLEAN NOT NULL DEFAULT false",
		Postgres:      "ALTER TABLE workflow_transitions ADD COLUMN IF NOT EXISTS from_all_statuses BOOLEAN NOT NULL DEFAULT false",
	},
	{
		Version:       "20260816_portal_approval_vote_uniqueness",
		Name:          "Enforce one portal-customer vote per approval step",
		CheckSQLite:   sqliteIndexCheck("uq_approval_decisions_one_vote_per_portal_customer"),
		CheckPostgres: pgIndexCheck("uq_approval_decisions_one_vote_per_portal_customer"),
		SQLite: `
			DELETE FROM approval_decisions
			WHERE id IN (
				SELECT id FROM (
					SELECT id, ROW_NUMBER() OVER (
						PARTITION BY approval_step_instance_id, actor_portal_customer_id
						ORDER BY created_at, id
					) AS duplicate_rank
					FROM approval_decisions
					WHERE actor_portal_customer_id IS NOT NULL
					  AND decision IN ('approve', 'reject')
				) duplicate_votes
				WHERE duplicate_rank > 1
			);
			CREATE UNIQUE INDEX uq_approval_decisions_one_vote_per_portal_customer
				ON approval_decisions(approval_step_instance_id, actor_portal_customer_id)
				WHERE actor_portal_customer_id IS NOT NULL AND decision IN ('approve', 'reject');
		`,
		Postgres: `
			DELETE FROM approval_decisions
			WHERE id IN (
				SELECT id FROM (
					SELECT id, ROW_NUMBER() OVER (
						PARTITION BY approval_step_instance_id, actor_portal_customer_id
						ORDER BY created_at, id
					) AS duplicate_rank
					FROM approval_decisions
					WHERE actor_portal_customer_id IS NOT NULL
					  AND decision IN ('approve', 'reject')
				) duplicate_votes
				WHERE duplicate_rank > 1
			);
			CREATE UNIQUE INDEX uq_approval_decisions_one_vote_per_portal_customer
				ON approval_decisions(approval_step_instance_id, actor_portal_customer_id)
				WHERE actor_portal_customer_id IS NOT NULL AND decision IN ('approve', 'reject');
		`,
	},
	{
		Version:       "20260815_workspaces_is_template",
		Name:          "Mark workspaces as reusable templates",
		CheckSQLite:   sqliteColumnCheck("workspaces", "is_template"),
		CheckPostgres: pgColumnCheck("workspaces", "is_template"),
		// The body originally added the column NOT NULL while the fresh
		// schema files declared it nullable. The canonical contract is
		// nullable; Superseded advances databases stamped by unreleased
		// main builds that ran the NOT NULL body.
		Superseded: []string{"ea8a11f5aff9de67107eaaa4a23a1519397546f69d693b77beb1dd53c9478054"},
		SQLite: `
			ALTER TABLE workspaces ADD COLUMN is_template BOOLEAN DEFAULT false;
			CREATE INDEX IF NOT EXISTS idx_workspaces_template_active
				ON workspaces(is_template, active)
				WHERE is_template = true;
		`,
		Postgres: `
			ALTER TABLE workspaces ADD COLUMN is_template BOOLEAN DEFAULT false;
			CREATE INDEX IF NOT EXISTS idx_workspaces_template_active
				ON workspaces(is_template, active)
				WHERE is_template = true;
		`,
	},
	{
		Version:       "20260823_cfv_cleanup_retries",
		Name:          "Add retry scheduling to custom field maintenance jobs",
		CheckSQLite:   sqliteColumnCheck("pending_custom_field_cleanups", "attempt_count"),
		CheckPostgres: pgColumnCheck("pending_custom_field_cleanups", "attempt_count"),
		SQLite: `
			ALTER TABLE pending_custom_field_cleanups ADD COLUMN attempt_count INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE pending_custom_field_cleanups ADD COLUMN next_attempt_at DATETIME;
		`,
		Postgres: `
			ALTER TABLE pending_custom_field_cleanups ADD COLUMN attempt_count INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE pending_custom_field_cleanups ADD COLUMN next_attempt_at TIMESTAMPTZ;
		`,
	},
	{
		Version:       "20260824_agent_skill_page_snapshots",
		Name:          "Snapshot pages referenced by agent skills",
		CheckSQLite:   sqliteColumnCheck("workspace_agent_skill_pages", "content_snapshot"),
		CheckPostgres: pgColumnCheck("workspace_agent_skill_pages", "content_snapshot"),
		SQLite: `
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN title_snapshot TEXT NOT NULL DEFAULT '';
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN content_snapshot TEXT NOT NULL DEFAULT '';
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN page_updated_at_snapshot DATETIME NOT NULL DEFAULT '1970-01-01 00:00:00';
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN snapshot_at DATETIME NOT NULL DEFAULT '1970-01-01 00:00:00';
			UPDATE workspace_agent_skill_pages
			SET title_snapshot = COALESCE((SELECT title FROM pages WHERE pages.id = page_id), ''),
			    content_snapshot = COALESCE((SELECT content FROM pages WHERE pages.id = page_id), ''),
			    page_updated_at_snapshot = COALESCE((SELECT updated_at FROM pages WHERE pages.id = page_id), CURRENT_TIMESTAMP),
			    snapshot_at = CURRENT_TIMESTAMP;
		`,
		Postgres: `
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN title_snapshot TEXT NOT NULL DEFAULT '';
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN content_snapshot TEXT NOT NULL DEFAULT '';
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN page_updated_at_snapshot TIMESTAMPTZ;
			ALTER TABLE workspace_agent_skill_pages ADD COLUMN snapshot_at TIMESTAMPTZ;
			UPDATE workspace_agent_skill_pages sp
			SET title_snapshot = p.title,
			    content_snapshot = p.content,
			    page_updated_at_snapshot = p.updated_at,
			    snapshot_at = CURRENT_TIMESTAMP
			FROM pages p WHERE p.id = sp.page_id;
			ALTER TABLE workspace_agent_skill_pages ALTER COLUMN page_updated_at_snapshot SET NOT NULL;
			ALTER TABLE workspace_agent_skill_pages ALTER COLUMN snapshot_at SET NOT NULL;
		`,
	},
	{
		Version:       "20260826_board_completed_item_retention",
		Name:          "Add completed item retention to board configurations",
		CheckSQLite:   sqliteColumnCheck("board_configurations", "completed_item_retention_days"),
		CheckPostgres: pgColumnCheck("board_configurations", "completed_item_retention_days"),
		SQLite:        "ALTER TABLE board_configurations ADD COLUMN completed_item_retention_days INTEGER",
		Postgres:      "ALTER TABLE board_configurations ADD COLUMN completed_item_retention_days INTEGER",
	},
	{
		Version:       "20260827_notification_provenance",
		Name:          "Add authorization provenance to notifications",
		CheckSQLite:   sqliteColumnCheck("notifications", "authorization_scope"),
		CheckPostgres: pgColumnCheck("notifications", "authorization_scope"),
		SQLite: `
			ALTER TABLE notifications ADD COLUMN authorization_scope TEXT NOT NULL DEFAULT 'legacy';
			ALTER TABLE notifications ADD COLUMN workspace_id INTEGER;
			ALTER TABLE notifications ADD COLUMN item_id INTEGER;
			ALTER TABLE notifications ADD COLUMN source_type TEXT;
			ALTER TABLE notifications ADD COLUMN source_id INTEGER;
			CREATE INDEX idx_notifications_workspace_id ON notifications(workspace_id);
		`,
		Postgres: `
			ALTER TABLE notifications ADD COLUMN authorization_scope TEXT NOT NULL DEFAULT 'legacy';
			ALTER TABLE notifications ADD COLUMN workspace_id INTEGER;
			ALTER TABLE notifications ADD COLUMN item_id INTEGER;
			ALTER TABLE notifications ADD COLUMN source_type TEXT;
			ALTER TABLE notifications ADD COLUMN source_id INTEGER;
			CREATE INDEX idx_notifications_workspace_id ON notifications(workspace_id);
		`,
	},
	{
		Version: "20260827_domain_event_engine",
		Name:    "Add durable domain event engine",
		CheckSQLite: `
			SELECT CASE WHEN COUNT(*) = 7 THEN 1 ELSE 0 END
			FROM sqlite_master
			WHERE type = 'table' AND name IN (
				'domain_event_streams',
				'domain_events',
				'domain_event_consumers',
				'domain_event_subscriptions',
				'domain_event_consumer_streams',
				'domain_event_deliveries',
				'domain_event_delivery_actions'
			)
		`,
		CheckPostgres: `
			SELECT CASE WHEN COUNT(*) = 7 THEN 1 ELSE 0 END
			FROM information_schema.tables
			WHERE table_schema = current_schema() AND table_name IN (
				'domain_event_streams',
				'domain_events',
				'domain_event_consumers',
				'domain_event_subscriptions',
				'domain_event_consumer_streams',
				'domain_event_deliveries',
				'domain_event_delivery_actions'
			)
		`,
		SQLite:   eventsSchema,
		Postgres: eventsSchemaPostgres,
		// The canonical schema gained the claimable-delivery index in place, so
		// this already-applied migration's checksum changed. ReconcileChecksum
		// advances the stored checksum instead of failing every existing
		// database; the index itself is created by
		// 20261127_domain_event_claimable_index on existing databases and is part
		// of the base schema on fresh installs.
		ReconcileChecksum: true,
	},
	{
		Version: "20260827_durable_action_consumer",
		Name:    "Add durable action consumer state",
		CheckSQLite: `
			SELECT CASE WHEN
				EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='action_event_targets')
				AND EXISTS (SELECT 1 FROM pragma_table_info('action_execution_logs') WHERE name='durable_event_key')
			THEN 1 ELSE 0 END
		`,
		CheckPostgres: `
			SELECT CASE WHEN
				EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='action_event_targets')
				AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='action_execution_logs' AND column_name='durable_event_key')
			THEN 1 ELSE 0 END
		`,
		SQLite:   actionEventTargetsSchema + actionEventsSchema,
		Postgres: actionEventTargetsSchemaPostgres + actionEventsSchemaPostgres,
	},
	{
		Version:       "20260827_durable_asset_action_consumer",
		Name:          "Add durable asset action execution identity",
		CheckSQLite:   sqliteColumnCheck("asset_action_execution_logs", "durable_event_key"),
		CheckPostgres: pgColumnCheck("asset_action_execution_logs", "durable_event_key"),
		SQLite:        assetActionEventsSchema,
		Postgres:      assetActionEventsSchemaPostgres,
	},
	{
		Version:       "20260827_scm_connection_health",
		Name:          "Add durable SCM connection health snapshots",
		CheckSQLite:   sqliteTableCheck("scm_connection_health"),
		CheckPostgres: pgTableCheck("scm_connection_health"),
		SQLite: `
			CREATE TABLE scm_connection_health (
				workspace_scm_connection_id INTEGER NOT NULL,
				operation TEXT NOT NULL,
				last_attempt_at DATETIME NOT NULL,
				last_success_at DATETIME,
				last_failure_at DATETIME,
				consecutive_failures INTEGER NOT NULL DEFAULT 0,
				checked_resources INTEGER NOT NULL DEFAULT 0,
				failed_resources INTEGER NOT NULL DEFAULT 0,
				last_error TEXT,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				PRIMARY KEY (workspace_scm_connection_id, operation),
				FOREIGN KEY (workspace_scm_connection_id) REFERENCES workspace_scm_connections(id) ON DELETE CASCADE
			);
			CREATE INDEX idx_scm_connection_health_failures
				ON scm_connection_health(consecutive_failures, last_failure_at);
		`,
		Postgres: `
			CREATE TABLE scm_connection_health (
				workspace_scm_connection_id INTEGER NOT NULL,
				operation TEXT NOT NULL,
				last_attempt_at TIMESTAMPTZ NOT NULL,
				last_success_at TIMESTAMPTZ,
				last_failure_at TIMESTAMPTZ,
				consecutive_failures INTEGER NOT NULL DEFAULT 0,
				checked_resources INTEGER NOT NULL DEFAULT 0,
				failed_resources INTEGER NOT NULL DEFAULT 0,
				last_error TEXT,
				updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				PRIMARY KEY (workspace_scm_connection_id, operation),
				FOREIGN KEY (workspace_scm_connection_id) REFERENCES workspace_scm_connections(id) ON DELETE CASCADE
			);
			CREATE INDEX idx_scm_connection_health_failures
				ON scm_connection_health(consecutive_failures, last_failure_at);
		`,
	},
	{
		Version: "20260829_builtin_translation_keys",
		Name:    "Add immutable keys for localized built-in records",
		CheckSQLite: `SELECT CASE WHEN
			(SELECT COUNT(*) FROM pragma_table_info('configuration_sets') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('workflows') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('screens') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('notification_settings') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('item_types') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('hierarchy_levels') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('priorities') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('status_categories') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('statuses') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('workspace_roles') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('link_types') WHERE name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM pragma_table_info('themes') WHERE name='builtin_key') = 1
		THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='configuration_sets' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='workflows' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='screens' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='notification_settings' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='item_types' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='hierarchy_levels' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='priorities' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='status_categories' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='statuses' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='workspace_roles' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='link_types' AND column_name='builtin_key') = 1 AND
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='themes' AND column_name='builtin_key') = 1
		THEN 1 ELSE 0 END`,
		SQLite: `
			ALTER TABLE configuration_sets ADD COLUMN builtin_key TEXT;
			ALTER TABLE workflows ADD COLUMN builtin_key TEXT;
			ALTER TABLE screens ADD COLUMN builtin_key TEXT;
			ALTER TABLE notification_settings ADD COLUMN builtin_key TEXT;
			ALTER TABLE item_types ADD COLUMN builtin_key TEXT;
			ALTER TABLE hierarchy_levels ADD COLUMN builtin_key TEXT;
			ALTER TABLE priorities ADD COLUMN builtin_key TEXT;
			ALTER TABLE status_categories ADD COLUMN builtin_key TEXT;
			ALTER TABLE statuses ADD COLUMN builtin_key TEXT;
			ALTER TABLE workspace_roles ADD COLUMN builtin_key TEXT;
			ALTER TABLE link_types ADD COLUMN builtin_key TEXT;
			ALTER TABLE themes ADD COLUMN builtin_key TEXT;

			UPDATE configuration_sets SET builtin_key='default' WHERE name='Default Configuration' AND is_default=true;
			UPDATE workflows SET builtin_key='default' WHERE name='Default Workflow' AND is_default=true;
			UPDATE screens SET builtin_key='default' WHERE name='Default Screen';
			UPDATE notification_settings SET builtin_key='default' WHERE name='Default Notifications';
			UPDATE item_types SET builtin_key=CASE name
				WHEN 'Initiative' THEN 'initiative' WHEN 'Epic' THEN 'epic' WHEN 'Story' THEN 'story'
				WHEN 'Task' THEN 'task' WHEN 'Bug' THEN 'bug' WHEN 'Sub-task' THEN 'subtask' END
			WHERE is_default=true AND name IN ('Initiative','Epic','Story','Task','Bug','Sub-task');
			UPDATE hierarchy_levels SET builtin_key=CASE level
				WHEN 0 THEN 'initiative' WHEN 1 THEN 'epic' WHEN 2 THEN 'story'
				WHEN 3 THEN 'task' WHEN 4 THEN 'activity' END WHERE level BETWEEN 0 AND 4;
			UPDATE priorities SET builtin_key=LOWER(name) WHERE name IN ('Critical','High','Medium','Low');
			UPDATE status_categories SET builtin_key=CASE name
				WHEN 'To Do' THEN 'to_do' WHEN 'In Progress' THEN 'in_progress' WHEN 'Done' THEN 'done' END
			WHERE name IN ('To Do','In Progress','Done');
			UPDATE statuses SET builtin_key=CASE name
				WHEN 'Open' THEN 'open' WHEN 'In Progress' THEN 'in_progress' WHEN 'Done' THEN 'done' END
			WHERE name IN ('Open','In Progress','Done');
			UPDATE workspace_roles SET builtin_key=LOWER(name)
			WHERE is_system=true AND name IN ('Viewer','Editor','Administrator','Tester');
			UPDATE link_types SET builtin_key=CASE name
				WHEN 'Tests' THEN 'tests' WHEN 'Implements' THEN 'implements'
				WHEN 'Depends On' THEN 'depends_on' WHEN 'Relates To' THEN 'relates_to'
				WHEN 'Links To' THEN 'links_to' WHEN 'Duplicates' THEN 'duplicates'
				WHEN 'Child Of' THEN 'child_of' WHEN 'Page' THEN 'page' END
			WHERE is_system=true AND name IN ('Tests','Implements','Depends On','Relates To','Links To','Duplicates','Child Of','Page');
			UPDATE themes SET builtin_key='default'
			WHERE name='Default' AND description='Clean theme with standard navigation colors'
				AND nav_background_color_light='#ffffff' AND nav_text_color_light='#374151'
				AND nav_background_color_dark='#1f2937' AND nav_text_color_dark='#f3f4f6';
			UPDATE themes SET builtin_key='ocean'
			WHERE name='Ocean' AND description='Professional blue-tinted navigation theme'
				AND nav_background_color_light='#f0f9ff' AND nav_text_color_light='#0c4a6e'
				AND nav_background_color_dark='#0c4a6e' AND nav_text_color_dark='#e0f2fe';
			UPDATE themes SET builtin_key='forest'
			WHERE name='Forest' AND description='Nature-inspired green navigation theme'
				AND nav_background_color_light='#f0fdf4' AND nav_text_color_light='#14532d'
				AND nav_background_color_dark='#14532d' AND nav_text_color_dark='#dcfce7';

			CREATE UNIQUE INDEX uq_configuration_sets_builtin_key ON configuration_sets(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_workflows_builtin_key ON workflows(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_screens_builtin_key ON screens(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_notification_settings_builtin_key ON notification_settings(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_item_types_builtin_key ON item_types(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_hierarchy_levels_builtin_key ON hierarchy_levels(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_priorities_builtin_key ON priorities(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_status_categories_builtin_key ON status_categories(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_statuses_builtin_key ON statuses(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_workspace_roles_builtin_key ON workspace_roles(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_link_types_builtin_key ON link_types(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_themes_builtin_key ON themes(builtin_key) WHERE builtin_key IS NOT NULL;
		`,
		Postgres: `
			ALTER TABLE configuration_sets ADD COLUMN builtin_key TEXT;
			ALTER TABLE workflows ADD COLUMN builtin_key TEXT;
			ALTER TABLE screens ADD COLUMN builtin_key TEXT;
			ALTER TABLE notification_settings ADD COLUMN builtin_key TEXT;
			ALTER TABLE item_types ADD COLUMN builtin_key TEXT;
			ALTER TABLE hierarchy_levels ADD COLUMN builtin_key TEXT;
			ALTER TABLE priorities ADD COLUMN builtin_key TEXT;
			ALTER TABLE status_categories ADD COLUMN builtin_key TEXT;
			ALTER TABLE statuses ADD COLUMN builtin_key TEXT;
			ALTER TABLE workspace_roles ADD COLUMN builtin_key TEXT;
			ALTER TABLE link_types ADD COLUMN builtin_key TEXT;
			ALTER TABLE themes ADD COLUMN builtin_key TEXT;

			UPDATE configuration_sets SET builtin_key='default' WHERE name='Default Configuration' AND is_default=true;
			UPDATE workflows SET builtin_key='default' WHERE name='Default Workflow' AND is_default=true;
			UPDATE screens SET builtin_key='default' WHERE name='Default Screen';
			UPDATE notification_settings SET builtin_key='default' WHERE name='Default Notifications';
			UPDATE item_types SET builtin_key=CASE name
				WHEN 'Initiative' THEN 'initiative' WHEN 'Epic' THEN 'epic' WHEN 'Story' THEN 'story'
				WHEN 'Task' THEN 'task' WHEN 'Bug' THEN 'bug' WHEN 'Sub-task' THEN 'subtask' END
			WHERE is_default=true AND name IN ('Initiative','Epic','Story','Task','Bug','Sub-task');
			UPDATE hierarchy_levels SET builtin_key=CASE level
				WHEN 0 THEN 'initiative' WHEN 1 THEN 'epic' WHEN 2 THEN 'story'
				WHEN 3 THEN 'task' WHEN 4 THEN 'activity' END WHERE level BETWEEN 0 AND 4;
			UPDATE priorities SET builtin_key=LOWER(name) WHERE name IN ('Critical','High','Medium','Low');
			UPDATE status_categories SET builtin_key=CASE name
				WHEN 'To Do' THEN 'to_do' WHEN 'In Progress' THEN 'in_progress' WHEN 'Done' THEN 'done' END
			WHERE name IN ('To Do','In Progress','Done');
			UPDATE statuses SET builtin_key=CASE name
				WHEN 'Open' THEN 'open' WHEN 'In Progress' THEN 'in_progress' WHEN 'Done' THEN 'done' END
			WHERE name IN ('Open','In Progress','Done');
			UPDATE workspace_roles SET builtin_key=LOWER(name)
			WHERE is_system=true AND name IN ('Viewer','Editor','Administrator','Tester');
			UPDATE link_types SET builtin_key=CASE name
				WHEN 'Tests' THEN 'tests' WHEN 'Implements' THEN 'implements'
				WHEN 'Depends On' THEN 'depends_on' WHEN 'Relates To' THEN 'relates_to'
				WHEN 'Links To' THEN 'links_to' WHEN 'Duplicates' THEN 'duplicates'
				WHEN 'Child Of' THEN 'child_of' WHEN 'Page' THEN 'page' END
			WHERE is_system=true AND name IN ('Tests','Implements','Depends On','Relates To','Links To','Duplicates','Child Of','Page');
			UPDATE themes SET builtin_key='default'
			WHERE name='Default' AND description='Clean theme with standard navigation colors'
				AND nav_background_color_light='#ffffff' AND nav_text_color_light='#374151'
				AND nav_background_color_dark='#1f2937' AND nav_text_color_dark='#f3f4f6';
			UPDATE themes SET builtin_key='ocean'
			WHERE name='Ocean' AND description='Professional blue-tinted navigation theme'
				AND nav_background_color_light='#f0f9ff' AND nav_text_color_light='#0c4a6e'
				AND nav_background_color_dark='#0c4a6e' AND nav_text_color_dark='#e0f2fe';
			UPDATE themes SET builtin_key='forest'
			WHERE name='Forest' AND description='Nature-inspired green navigation theme'
				AND nav_background_color_light='#f0fdf4' AND nav_text_color_light='#14532d'
				AND nav_background_color_dark='#14532d' AND nav_text_color_dark='#dcfce7';

			CREATE UNIQUE INDEX uq_configuration_sets_builtin_key ON configuration_sets(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_workflows_builtin_key ON workflows(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_screens_builtin_key ON screens(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_notification_settings_builtin_key ON notification_settings(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_item_types_builtin_key ON item_types(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_hierarchy_levels_builtin_key ON hierarchy_levels(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_priorities_builtin_key ON priorities(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_status_categories_builtin_key ON status_categories(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_statuses_builtin_key ON statuses(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_workspace_roles_builtin_key ON workspace_roles(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_link_types_builtin_key ON link_types(builtin_key) WHERE builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_themes_builtin_key ON themes(builtin_key) WHERE builtin_key IS NOT NULL;
		`,
	},
	{
		Version:       "20260831_gitlab_release_metadata",
		Name:          "Add repository-scoped SCM release metadata",
		CheckSQLite:   sqliteColumnCheck("milestone_releases", "release_status"),
		CheckPostgres: pgColumnCheck("milestone_releases", "release_status"),
		SQLite: `
			ALTER TABLE milestone_releases ADD COLUMN workspace_repository_id INTEGER;
			ALTER TABLE milestone_releases ADD COLUMN tag_url TEXT;
			ALTER TABLE milestone_releases ADD COLUMN release_status TEXT NOT NULL DEFAULT 'tag_only';
			ALTER TABLE milestone_releases ADD COLUMN released_at DATETIME;
			ALTER TABLE milestone_releases ADD COLUMN assets_json TEXT NOT NULL DEFAULT '[]';
			ALTER TABLE milestone_releases ADD COLUMN last_synced_at DATETIME;
			CREATE UNIQUE INDEX uq_milestone_releases_repository_tag
				ON milestone_releases(workspace_repository_id, tag_name)
				WHERE workspace_repository_id IS NOT NULL;
		`,
		Postgres: `
			ALTER TABLE milestone_releases ADD COLUMN workspace_repository_id INTEGER;
			ALTER TABLE milestone_releases ADD COLUMN tag_url TEXT;
			ALTER TABLE milestone_releases ADD COLUMN release_status TEXT NOT NULL DEFAULT 'tag_only';
			ALTER TABLE milestone_releases ADD COLUMN released_at TIMESTAMPTZ;
			ALTER TABLE milestone_releases ADD COLUMN assets_json JSONB NOT NULL DEFAULT '[]'::jsonb;
			ALTER TABLE milestone_releases ADD COLUMN last_synced_at TIMESTAMPTZ;
			CREATE UNIQUE INDEX uq_milestone_releases_repository_tag
				ON milestone_releases(workspace_repository_id, tag_name)
				WHERE workspace_repository_id IS NOT NULL;
		`,
	},
	{
		Version:       "20260831_scm_webhook_ingress",
		Name:          "Add manual SCM webhook ingress",
		CheckSQLite:   "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='scm_webhooks'",
		CheckPostgres: "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='scm_webhooks'",
		SQLite: `
			CREATE TABLE scm_webhooks (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_repository_id INTEGER NOT NULL UNIQUE REFERENCES workspace_repositories(id) ON DELETE CASCADE,
				webhook_key TEXT NOT NULL UNIQUE,
				webhook_external_id TEXT,
				webhook_secret_encrypted TEXT NOT NULL,
				events TEXT NOT NULL DEFAULT '["push","tag_push","merge_request","note","release"]',
				is_active BOOLEAN NOT NULL DEFAULT true,
				last_delivery_at DATETIME,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
			);
			CREATE TABLE scm_webhook_deliveries (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				scm_webhook_id INTEGER NOT NULL REFERENCES scm_webhooks(id) ON DELETE CASCADE,
				delivery_id TEXT NOT NULL,
				event_type TEXT NOT NULL,
				payload_summary TEXT,
				status TEXT NOT NULL DEFAULT 'pending',
				error_message TEXT,
				processing_time_ms INTEGER,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(scm_webhook_id, delivery_id)
			);
			CREATE INDEX idx_scm_webhook_deliveries_status ON scm_webhook_deliveries(status, created_at);
		`,
		Postgres: `
			CREATE TABLE scm_webhooks (
				id SERIAL PRIMARY KEY,
				workspace_repository_id INTEGER NOT NULL UNIQUE REFERENCES workspace_repositories(id) ON DELETE CASCADE,
				webhook_key TEXT NOT NULL UNIQUE,
				webhook_external_id TEXT,
				webhook_secret_encrypted TEXT NOT NULL,
				events JSONB NOT NULL DEFAULT '["push","tag_push","merge_request","note","release"]'::jsonb,
				is_active BOOLEAN NOT NULL DEFAULT true,
				last_delivery_at TIMESTAMPTZ,
				created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
			);
			CREATE TABLE scm_webhook_deliveries (
				id SERIAL PRIMARY KEY,
				scm_webhook_id INTEGER NOT NULL REFERENCES scm_webhooks(id) ON DELETE CASCADE,
				delivery_id TEXT NOT NULL,
				event_type TEXT NOT NULL,
				payload_summary JSONB,
				status TEXT NOT NULL DEFAULT 'pending',
				error_message TEXT,
				processing_time_ms INTEGER,
				created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(scm_webhook_id, delivery_id)
			);
			CREATE INDEX idx_scm_webhook_deliveries_status ON scm_webhook_deliveries(status, created_at);
		`,
	},
	{
		Version:       "20260831_object_translations",
		Name:          "Add instance-wide configurable object translations",
		CheckSQLite:   "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='object_translations'",
		CheckPostgres: "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='object_translations'",
		SQLite:        objectTranslationsSchema,
		Postgres:      objectTranslationsSchemaPostgres,
	},
	{
		Version: "20260831_sso_email_verified_attribute_mapping",
		Name:    "Add the verified-email claim to the default SSO attribute mapping",
		CheckSQLite: `SELECT COUNT(*) FROM pragma_table_info('sso_providers')
			WHERE name='attribute_mapping' AND dflt_value LIKE '%"email_verified":"email_verified"%'`,
		CheckPostgres: `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema=current_schema() AND table_name='sso_providers'
				AND column_name='attribute_mapping' AND column_default LIKE '%"email_verified":"email_verified"%'`,
		SQLite:      "applySQLiteSSOAttributeMappingDefault:v1",
		Postgres:    `ALTER TABLE sso_providers ALTER COLUMN attribute_mapping SET DEFAULT '{"email":"email","name":"name","given_name":"given_name","family_name":"family_name","username":"preferred_username","email_verified":"email_verified"}'`,
		ApplySQLite: applySQLiteSSOAttributeMappingDefault,
	},
	{
		Version:       "20260829_zammad_integration",
		Name:          "Add Zammad connections and durable ticket links",
		CheckSQLite:   sqliteTableCheck("zammad_ticket_links"),
		CheckPostgres: pgTableCheck("zammad_ticket_links"),
		SQLite:        zammadSchemaMigrationSQLite,
		Postgres:      zammadSchemaMigrationPostgres,
	},
	{
		Version:       "20260830_zammad_oauth_connections",
		Name:          "Add connection-scoped Zammad OAuth credentials",
		CheckSQLite:   sqliteTableCheck("zammad_oauth_tokens"),
		CheckPostgres: pgTableCheck("zammad_oauth_tokens"),
		SQLite: `
			ALTER TABLE zammad_connections ADD COLUMN auth_method TEXT NOT NULL DEFAULT 'api_token';
			CREATE TABLE zammad_oauth_tokens (
				provider_id TEXT PRIMARY KEY REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
				expires_at DATETIME NOT NULL,
				reauthorization_required BOOLEAN NOT NULL DEFAULT false, refresh_lock_until DATETIME, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
			);
			CREATE TABLE zammad_oauth_state (
				state TEXT PRIMARY KEY, provider_id TEXT NOT NULL REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
				initiated_by INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, expires_at DATETIME NOT NULL, created_at DATETIME DEFAULT CURRENT_TIMESTAMP
			);
			CREATE INDEX idx_zammad_oauth_state_expires ON zammad_oauth_state(expires_at);
		`,
		Postgres: `
			ALTER TABLE zammad_connections ADD COLUMN IF NOT EXISTS auth_method TEXT NOT NULL DEFAULT 'api_token';
			CREATE TABLE zammad_oauth_tokens (
				provider_id TEXT PRIMARY KEY REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
				expires_at TIMESTAMPTZ NOT NULL,
				reauthorization_required BOOLEAN NOT NULL DEFAULT false, refresh_lock_until TIMESTAMPTZ, updated_at TIMESTAMPTZ DEFAULT NOW()
			);
			CREATE TABLE zammad_oauth_state (
				state TEXT PRIMARY KEY, provider_id TEXT NOT NULL REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
				initiated_by INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, expires_at TIMESTAMPTZ NOT NULL, created_at TIMESTAMPTZ DEFAULT NOW()
			);
			CREATE INDEX idx_zammad_oauth_state_expires ON zammad_oauth_state(expires_at);
		`,
	},
	{
		Version:       "20260830_zammad_oauth_generation",
		Name:          "Bind Zammad OAuth writes to connection generations and refresh claims",
		CheckSQLite:   sqliteColumnCheck("zammad_connections", "oauth_generation"),
		CheckPostgres: pgColumnCheck("zammad_connections", "oauth_generation"),
		SQLite: `
			ALTER TABLE zammad_connections ADD COLUMN oauth_generation INTEGER NOT NULL DEFAULT 1;
			ALTER TABLE zammad_connections ADD COLUMN oauth_attempt_id TEXT;
			ALTER TABLE zammad_oauth_tokens ADD COLUMN oauth_generation INTEGER NOT NULL DEFAULT 1;
			ALTER TABLE zammad_oauth_tokens ADD COLUMN refresh_claim_owner TEXT;
			ALTER TABLE zammad_oauth_state ADD COLUMN oauth_generation INTEGER NOT NULL DEFAULT 1;
			DELETE FROM zammad_oauth_state;
			CREATE UNIQUE INDEX idx_zammad_oauth_state_provider ON zammad_oauth_state(provider_id);
		`,
		Postgres: `
			ALTER TABLE zammad_connections ADD COLUMN IF NOT EXISTS oauth_generation BIGINT NOT NULL DEFAULT 1;
			ALTER TABLE zammad_connections ADD COLUMN IF NOT EXISTS oauth_attempt_id TEXT;
			ALTER TABLE zammad_oauth_tokens ADD COLUMN IF NOT EXISTS oauth_generation BIGINT NOT NULL DEFAULT 1;
			ALTER TABLE zammad_oauth_tokens ADD COLUMN IF NOT EXISTS refresh_claim_owner TEXT;
			ALTER TABLE zammad_oauth_state ADD COLUMN IF NOT EXISTS oauth_generation BIGINT NOT NULL DEFAULT 1;
			DELETE FROM zammad_oauth_state;
			CREATE UNIQUE INDEX IF NOT EXISTS idx_zammad_oauth_state_provider ON zammad_oauth_state(provider_id);
		`,
	},
	{
		Version: "20260830_zammad_ticket_link_metadata",
		Name:    "Add Zammad ticket ownership and retry metadata",
		CheckSQLite: `
			SELECT CASE WHEN COUNT(*) = 4 THEN 1 ELSE 0 END
			FROM pragma_table_info('zammad_ticket_links')
			WHERE name IN ('owner_id', 'owner_name', 'last_attempt_at', 'next_attempt_at')
		`,
		CheckPostgres: `
			SELECT CASE WHEN COUNT(*) = 4 THEN 1 ELSE 0 END
			FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'zammad_ticket_links'
			  AND column_name IN ('owner_id', 'owner_name', 'last_attempt_at', 'next_attempt_at')
		`,
		SQLite: `
			ALTER TABLE zammad_ticket_links ADD COLUMN owner_id INTEGER;
			ALTER TABLE zammad_ticket_links ADD COLUMN owner_name TEXT DEFAULT '';
			ALTER TABLE zammad_ticket_links ADD COLUMN last_attempt_at DATETIME;
			ALTER TABLE zammad_ticket_links ADD COLUMN next_attempt_at DATETIME;
		`,
		Postgres: `
			ALTER TABLE zammad_ticket_links ADD COLUMN IF NOT EXISTS owner_id INTEGER;
			ALTER TABLE zammad_ticket_links ADD COLUMN IF NOT EXISTS owner_name TEXT DEFAULT '';
			ALTER TABLE zammad_ticket_links ADD COLUMN IF NOT EXISTS last_attempt_at TIMESTAMPTZ;
			ALTER TABLE zammad_ticket_links ADD COLUMN IF NOT EXISTS next_attempt_at TIMESTAMPTZ;
		`,
	},
	{
		Version:       "20260830_zammad_ticket_link_completion_postgres",
		Name:          "Backfill missing PostgreSQL Zammad completion marker",
		CheckSQLite:   `SELECT 1`,
		CheckPostgres: pgColumnCheck("zammad_ticket_links", "completion_applied"),
		SQLite:        `SELECT 1;`,
		Postgres: `
			ALTER TABLE zammad_ticket_links ADD COLUMN IF NOT EXISTS completion_applied BOOLEAN NOT NULL DEFAULT false;
		`,
	},
	{
		Version:       "20260831_zammad_connection_config_revision",
		Name:          "Add optimistic revision for Zammad connection configuration",
		CheckSQLite:   sqliteColumnCheck("zammad_connections", "config_revision"),
		CheckPostgres: pgColumnCheck("zammad_connections", "config_revision"),
		SQLite: `
			ALTER TABLE zammad_connections ADD COLUMN config_revision INTEGER NOT NULL DEFAULT 1;
		`,
		Postgres: `
			ALTER TABLE zammad_connections ADD COLUMN IF NOT EXISTS config_revision BIGINT NOT NULL DEFAULT 1;
		`,
	},
	{
		Version:       "20260831_zammad_ticket_sync_lock_owner",
		Name:          "Bind Zammad ticket sync leases to their owner",
		CheckSQLite:   sqliteColumnCheck("zammad_ticket_links", "sync_lock_owner"),
		CheckPostgres: pgColumnCheck("zammad_ticket_links", "sync_lock_owner"),
		SQLite: `
			ALTER TABLE zammad_ticket_links ADD COLUMN sync_lock_owner TEXT;
		`,
		Postgres: `
			ALTER TABLE zammad_ticket_links ADD COLUMN IF NOT EXISTS sync_lock_owner TEXT;
		`,
	},
	{
		Version: "20260831_zammad_ticket_link_item_restrict",
		Name:    "Require Zammad ticket unlink before item deletion",
		CheckSQLite: `
			SELECT COUNT(*)
			FROM pragma_foreign_key_list('zammad_ticket_links')
			WHERE "table" = 'items' AND "from" = 'item_id' AND on_delete = 'RESTRICT'
		`,
		CheckPostgres: `
			SELECT COUNT(*)
			FROM information_schema.referential_constraints rc
			JOIN information_schema.key_column_usage kcu
			  ON kcu.constraint_schema = rc.constraint_schema
			 AND kcu.constraint_name = rc.constraint_name
			WHERE rc.constraint_schema = current_schema()
			  AND kcu.table_schema = current_schema()
			  AND kcu.table_name = 'zammad_ticket_links'
			  AND kcu.column_name = 'item_id'
			  AND rc.delete_rule = 'RESTRICT'
		`,
		SQLite: `
			CREATE TABLE zammad_ticket_links_item_restrict (
				id TEXT PRIMARY KEY,
				item_id INTEGER NOT NULL,
				provider_id TEXT NOT NULL,
				item_integration_link_id TEXT,
				ticket_id INTEGER,
				ticket_number TEXT DEFAULT '',
				ticket_url TEXT DEFAULT '',
				group_id INTEGER,
				group_name TEXT DEFAULT '',
				owner_id INTEGER,
				owner_name TEXT DEFAULT '',
				correlation_key TEXT NOT NULL,
				sync_state TEXT NOT NULL DEFAULT 'pending',
				creating_started_at DATETIME,
				last_status_id INTEGER,
				last_status_name TEXT DEFAULT '',
				last_synced_at DATETIME,
				last_attempt_at DATETIME,
				next_attempt_at DATETIME,
				last_error TEXT DEFAULT '',
				completion_applied BOOLEAN NOT NULL DEFAULT false,
				sync_lock_until DATETIME,
				sync_lock_owner TEXT,
				created_by INTEGER,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE RESTRICT,
				FOREIGN KEY (provider_id) REFERENCES zammad_connections(provider_id) ON DELETE CASCADE,
				FOREIGN KEY (item_integration_link_id) REFERENCES item_integration_links(id) ON DELETE SET NULL,
				FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL,
				UNIQUE(item_id, provider_id),
				UNIQUE(provider_id, ticket_id),
				UNIQUE(provider_id, correlation_key)
			);
			INSERT INTO zammad_ticket_links_item_restrict (
				id, item_id, provider_id, item_integration_link_id, ticket_id,
				ticket_number, ticket_url, group_id, group_name, owner_id,
				owner_name, correlation_key, sync_state, creating_started_at,
				last_status_id, last_status_name, last_synced_at, last_attempt_at,
				next_attempt_at, last_error, completion_applied, sync_lock_until,
				sync_lock_owner, created_by, created_at, updated_at
			)
			SELECT
				id, item_id, provider_id, item_integration_link_id, ticket_id,
				ticket_number, ticket_url, group_id, group_name, owner_id,
				owner_name, correlation_key, sync_state, creating_started_at,
				last_status_id, last_status_name, last_synced_at, last_attempt_at,
				next_attempt_at, last_error, completion_applied, sync_lock_until,
				sync_lock_owner, created_by, created_at, updated_at
			FROM zammad_ticket_links;
			DROP TABLE zammad_ticket_links;
			ALTER TABLE zammad_ticket_links_item_restrict RENAME TO zammad_ticket_links;
			CREATE INDEX idx_zammad_ticket_links_item ON zammad_ticket_links(item_id);
			CREATE INDEX idx_zammad_ticket_links_sync ON zammad_ticket_links(sync_state, last_synced_at);
		`,
		Postgres: `
			ALTER TABLE zammad_ticket_links
				DROP CONSTRAINT zammad_ticket_links_item_id_fkey;
			ALTER TABLE zammad_ticket_links
				ADD CONSTRAINT zammad_ticket_links_item_id_fkey
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE RESTRICT;
		`,
	},
	{
		Version:       "20260831_zammad_persisted_group_catalog",
		Name:          "Persist Zammad group names for least-privilege runtime access",
		CheckSQLite:   sqliteColumnCheck("zammad_connections", "allowed_groups"),
		CheckPostgres: pgColumnCheck("zammad_connections", "allowed_groups"),
		SQLite: `
			ALTER TABLE zammad_connections ADD COLUMN allowed_groups TEXT NOT NULL DEFAULT '[]';
			UPDATE zammad_connections
			SET allowed_groups = COALESCE((
				SELECT json_group_array(json_object(
					'id', CAST(group_id.value AS INTEGER),
					'name', CASE
						WHEN CAST(group_id.value AS INTEGER) = default_group_id THEN default_group_name
						ELSE ''
					END
				))
				FROM json_each(zammad_connections.allowed_group_ids) AS group_id
				WHERE group_id.type = 'integer' AND CAST(group_id.value AS INTEGER) > 0
			), '[]');
		`,
		Postgres: `
			ALTER TABLE zammad_connections ADD COLUMN IF NOT EXISTS allowed_groups TEXT NOT NULL DEFAULT '[]';
			UPDATE zammad_connections
			SET allowed_groups = COALESCE((
				SELECT jsonb_agg(jsonb_build_object(
					'id', group_id.value::INTEGER,
					'name', CASE
						WHEN group_id.value::INTEGER = default_group_id THEN default_group_name
						ELSE ''
					END
				))::TEXT
				FROM jsonb_array_elements_text(zammad_connections.allowed_group_ids::jsonb) AS group_id(value)
				WHERE group_id.value ~ '^[1-9][0-9]*$'
			), '[]');
		`,
	},
	{
		Version: "20260901_zammad_canonical_workspace_scope",
		Name:    "Backfill managed-credential scope for existing Zammad connections",
		// A database with no Zammad connections has nothing to backfill, so
		// it counts as applied — including fresh installs whose schema files
		// already carry the final shape.
		CheckSQLite: `SELECT CASE WHEN
			NOT EXISTS (SELECT 1 FROM pragma_table_info('zammad_connections') WHERE name='applies_to_all_workspaces')
			OR NOT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='zammad_connection_workspaces')
			OR NOT EXISTS (SELECT 1 FROM zammad_connections LIMIT 1)
			THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN
			NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='zammad_connections' AND column_name='applies_to_all_workspaces')
			OR NOT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='zammad_connection_workspaces')
			OR NOT EXISTS (SELECT 1 FROM zammad_connections)
			THEN 1 ELSE 0 END`,
		SQLite: `
			UPDATE action_credentials
			SET applies_to_all_workspaces = (
				SELECT zc.applies_to_all_workspaces FROM zammad_connections zc
				WHERE zc.credential_id = action_credentials.id
			)
			WHERE id IN (SELECT credential_id FROM zammad_connections)
			  AND json_extract(secret_metadata, '$._windshift_managed_credential') = 'v1'
			  AND json_extract(secret_metadata, '$.managed_by') = 'zammad'
			  AND json_extract(secret_metadata, '$.owner_id') = (
				SELECT zc.provider_id FROM zammad_connections zc
				WHERE zc.credential_id = action_credentials.id
			  );
			INSERT OR IGNORE INTO action_credential_workspaces (credential_id, workspace_id)
			SELECT zc.credential_id, zcw.workspace_id
			FROM zammad_connections zc
			JOIN zammad_connection_workspaces zcw ON zcw.provider_id = zc.provider_id
			JOIN action_credentials ac ON ac.id = zc.credential_id
			WHERE zc.applies_to_all_workspaces = false
			  AND json_extract(ac.secret_metadata, '$._windshift_managed_credential') = 'v1'
			  AND json_extract(ac.secret_metadata, '$.managed_by') = 'zammad'
			  AND json_extract(ac.secret_metadata, '$.owner_id') = zc.provider_id;
		`,
		Postgres: `
			UPDATE action_credentials ac
			SET applies_to_all_workspaces = zc.applies_to_all_workspaces
			FROM zammad_connections zc
			WHERE zc.credential_id = ac.id
			  AND ac.secret_metadata::jsonb ->> '_windshift_managed_credential' = 'v1'
			  AND ac.secret_metadata::jsonb ->> 'managed_by' = 'zammad'
			  AND ac.secret_metadata::jsonb ->> 'owner_id' = zc.provider_id;
			INSERT INTO action_credential_workspaces (credential_id, workspace_id)
			SELECT zc.credential_id, zcw.workspace_id
			FROM zammad_connections zc
			JOIN zammad_connection_workspaces zcw ON zcw.provider_id = zc.provider_id
			JOIN action_credentials ac ON ac.id = zc.credential_id
			WHERE zc.applies_to_all_workspaces = false
			  AND ac.secret_metadata::jsonb ->> '_windshift_managed_credential' = 'v1'
			  AND ac.secret_metadata::jsonb ->> 'managed_by' = 'zammad'
			  AND ac.secret_metadata::jsonb ->> 'owner_id' = zc.provider_id
				ON CONFLICT (credential_id, workspace_id) DO NOTHING;
		`,
	},
	{
		Version:       "20260901_daily_briefing_workspace_provenance",
		Name:          "Record daily briefing workspace provenance",
		CheckSQLite:   sqliteColumnCheck("daily_briefings", "source_workspace_ids"),
		CheckPostgres: pgColumnCheck("daily_briefings", "source_workspace_ids"),
		SQLite:        "ALTER TABLE daily_briefings ADD COLUMN source_workspace_ids TEXT",
		Postgres:      "ALTER TABLE daily_briefings ADD COLUMN source_workspace_ids TEXT",
	},
	{
		Version:       "20260905_asset_import_leases",
		Name:          "Fence asset import workers and recovery with expiring leases",
		CheckSQLite:   sqliteColumnCheck("import_jobs", "lease_expires_at"),
		CheckPostgres: pgColumnCheck("import_jobs", "lease_expires_at"),
		Superseded:    []string{"616606ef9da70200801ed9df1b8bc266f1b90ec9efe7e9d72e47ab4398beaf5a"},
		SQLite:        "ALTER TABLE import_jobs ADD COLUMN lease_expires_at BIGINT",
		Postgres:      "ALTER TABLE import_jobs ADD COLUMN lease_expires_at BIGINT",
	},
	{
		Version:       "20260905_asset_import_upload_ownership",
		Name:          "Bind asset import uploads to their uploader and set",
		CheckSQLite:   sqliteTableCheck("import_uploads"),
		CheckPostgres: pgTableCheck("import_uploads"),
		Superseded:    []string{"d64288c0cab5f1b271aad7f328535cb3abbae551f7e8e603cfbac6aca6cecf14"},
		SQLite: `CREATE TABLE IF NOT EXISTS import_uploads (
 id TEXT PRIMARY KEY,
 kind TEXT NOT NULL DEFAULT 'asset',
 scope_id INTEGER NOT NULL,
 created_by INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 created_at BIGINT NOT NULL
);`,
		Postgres: `CREATE TABLE IF NOT EXISTS import_uploads (
 id TEXT PRIMARY KEY,
 kind TEXT NOT NULL DEFAULT 'asset',
 scope_id INTEGER NOT NULL,
 created_by INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 created_at BIGINT NOT NULL
);`,
	},
	{
		Version:       "20260905_notification_reference_provenance",
		Name:          "Preserve referenced notification authorization",
		CheckSQLite:   sqliteColumnCheck("notifications", "referenced_entity_type"),
		CheckPostgres: pgColumnCheck("notifications", "referenced_entity_type"),
		SQLite: `
			ALTER TABLE notifications ADD COLUMN referenced_entity_type TEXT;
			ALTER TABLE notifications ADD COLUMN referenced_entity_id INTEGER;
			ALTER TABLE notifications ADD COLUMN referenced_workspace_id INTEGER;
			ALTER TABLE notifications ADD COLUMN referenced_workspace_permission TEXT;
		`,
		Postgres: `
			ALTER TABLE notifications ADD COLUMN referenced_entity_type TEXT;
			ALTER TABLE notifications ADD COLUMN referenced_entity_id INTEGER;
			ALTER TABLE notifications ADD COLUMN referenced_workspace_id INTEGER;
			ALTER TABLE notifications ADD COLUMN referenced_workspace_permission TEXT;
		`,
	},
	{
		Version:       "20260911_users_offboarded_at",
		Name:          "Add irreversible offboarded lifecycle state to users",
		CheckSQLite:   sqliteColumnCheck("users", "offboarded_at"),
		CheckPostgres: pgColumnCheck("users", "offboarded_at"),
		SQLite:        `ALTER TABLE users ADD COLUMN offboarded_at DATETIME`,
		Postgres:      `ALTER TABLE users ADD COLUMN IF NOT EXISTS offboarded_at TIMESTAMPTZ`,
	},
	{
		Version:       "20260911_users_scim_deleted_at",
		Name:          "Add hidden SCIM deprovisioning tombstone state to users",
		CheckSQLite:   sqliteColumnCheck("users", "scim_deleted_at"),
		CheckPostgres: pgColumnCheck("users", "scim_deleted_at"),
		SQLite:        `ALTER TABLE users ADD COLUMN scim_deleted_at DATETIME`,
		Postgres:      `ALTER TABLE users ADD COLUMN IF NOT EXISTS scim_deleted_at TIMESTAMPTZ`,
	},
	{
		Version:       "20260914_users_erased_at",
		Name:          "Add irreversible Article 17 erasure state to users (WI-1307)",
		CheckSQLite:   sqliteColumnCheck("users", "erased_at"),
		CheckPostgres: pgColumnCheck("users", "erased_at"),
		SQLite:        `ALTER TABLE users ADD COLUMN erased_at DATETIME`,
		Postgres:      `ALTER TABLE users ADD COLUMN IF NOT EXISTS erased_at TIMESTAMPTZ`,
	},
	{
		Version:       "20260914_user_erasure_records",
		Name:          "Add DSAR erasure completion evidence table (WI-1307)",
		CheckSQLite:   sqliteTableCheck("user_erasure_records"),
		CheckPostgres: pgTableCheck("user_erasure_records"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS user_erasure_records (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				user_id INTEGER NOT NULL,
				requested_by TEXT NOT NULL,
				requested_at DATETIME NOT NULL,
				approved_by INTEGER NOT NULL,
				executed_at DATETIME NOT NULL,
				policy_version TEXT NOT NULL,
				notes TEXT,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_user_erasure_records_user_id ON user_erasure_records(user_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS user_erasure_records (
				id SERIAL PRIMARY KEY,
				user_id INTEGER NOT NULL,
				requested_by TEXT NOT NULL,
				requested_at TIMESTAMPTZ NOT NULL,
				approved_by INTEGER NOT NULL,
				executed_at TIMESTAMPTZ NOT NULL,
				policy_version TEXT NOT NULL,
				notes TEXT,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_user_erasure_records_user_id ON user_erasure_records(user_id);
		`,
	},
	{
		Version:       "20260905_notification_email_claims",
		Name:          "Add recoverable notification email claims",
		CheckSQLite:   sqliteColumnCheck("notifications", "email_delivery_state"),
		CheckPostgres: pgColumnCheck("notifications", "email_delivery_state"),
		SQLite: `
			ALTER TABLE notifications ADD COLUMN email_delivery_state TEXT NOT NULL DEFAULT 'pending';
			ALTER TABLE notifications ADD COLUMN email_claim_owner TEXT;
			ALTER TABLE notifications ADD COLUMN email_claim_token TEXT;
			ALTER TABLE notifications ADD COLUMN email_claim_expires_at DATETIME;
			ALTER TABLE notifications ADD COLUMN email_delivery_attempts INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE notifications ADD COLUMN email_last_error TEXT;
			CREATE INDEX idx_notifications_email_delivery ON notifications(email_delivery_state, email_claim_expires_at);
		`,
		Postgres: `
			ALTER TABLE notifications ADD COLUMN email_delivery_state TEXT NOT NULL DEFAULT 'pending';
			ALTER TABLE notifications ADD COLUMN email_claim_owner TEXT;
			ALTER TABLE notifications ADD COLUMN email_claim_token TEXT;
			ALTER TABLE notifications ADD COLUMN email_claim_expires_at TIMESTAMPTZ;
			ALTER TABLE notifications ADD COLUMN email_delivery_attempts INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE notifications ADD COLUMN email_last_error TEXT;
			CREATE INDEX idx_notifications_email_delivery ON notifications(email_delivery_state, email_claim_expires_at);
		`,
	},
	{
		Version:       "20260905_notification_delivery_keys",
		Name:          "Deduplicate durable notification deliveries",
		CheckSQLite:   sqliteIndexCheck("uq_notifications_delivery_key"),
		CheckPostgres: pgIndexCheck("uq_notifications_delivery_key"),
		SQLite: `
			ALTER TABLE notifications ADD COLUMN delivery_key TEXT;
			CREATE UNIQUE INDEX uq_notifications_delivery_key ON notifications(delivery_key) WHERE delivery_key IS NOT NULL;
		`,
		Postgres: `
			ALTER TABLE notifications ADD COLUMN delivery_key TEXT;
			CREATE UNIQUE INDEX uq_notifications_delivery_key ON notifications(delivery_key) WHERE delivery_key IS NOT NULL;
		`,
	},
	{
		Version: "20260911_theme_logo_url",
		Name:    "Add an optional company logo URL to themes",
		CheckSQLite: `SELECT CASE WHEN
			(SELECT COUNT(*) FROM pragma_table_info('themes') WHERE name='logo_url') = 1
		THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN
			(SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='themes' AND column_name='logo_url') = 1
		THEN 1 ELSE 0 END`,
		SQLite: `
			ALTER TABLE themes ADD COLUMN logo_url TEXT;
		`,
		Postgres: `
			ALTER TABLE themes ADD COLUMN logo_url TEXT;
		`,
	},
	{
		Version:       "20260911_bdd_test_case_format",
		Name:          "Add BDD test case format storage",
		CheckSQLite:   sqliteColumnCheck("test_cases", "format"),
		CheckPostgres: pgColumnCheck("test_cases", "format"),
		SQLite: `
			ALTER TABLE test_cases ADD COLUMN format TEXT NOT NULL DEFAULT 'steps';
			CREATE TABLE IF NOT EXISTS test_case_bdd (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				test_case_id INTEGER NOT NULL UNIQUE,
				gherkin TEXT NOT NULL,
				feature_name TEXT NOT NULL DEFAULT '',
				scenario_keyword TEXT NOT NULL DEFAULT 'Scenario',
				spec TEXT NOT NULL DEFAULT '{}',
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (test_case_id) REFERENCES test_cases(id) ON DELETE CASCADE
			);
			CREATE TABLE IF NOT EXISTS test_run_case_snapshots (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				run_id INTEGER NOT NULL,
				test_case_id INTEGER NOT NULL,
				title TEXT NOT NULL,
				preconditions TEXT DEFAULT '',
				gherkin TEXT NOT NULL,
				spec TEXT NOT NULL DEFAULT '{}',
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (run_id) REFERENCES test_runs(id) ON DELETE CASCADE,
				FOREIGN KEY (test_case_id) REFERENCES test_cases(id) ON DELETE CASCADE,
				UNIQUE(run_id, test_case_id)
			);
			CREATE TABLE IF NOT EXISTS test_example_results (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				run_id INTEGER NOT NULL,
				test_case_id INTEGER NOT NULL,
				example_index INTEGER NOT NULL,
				row_values TEXT NOT NULL DEFAULT '{}',
				status TEXT NOT NULL DEFAULT 'not_run',
				actual_result TEXT DEFAULT '',
				notes TEXT DEFAULT '',
				executed_at DATETIME,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (run_id) REFERENCES test_runs(id) ON DELETE CASCADE,
				FOREIGN KEY (test_case_id) REFERENCES test_cases(id) ON DELETE CASCADE,
				UNIQUE(run_id, test_case_id, example_index)
			);
			CREATE TABLE IF NOT EXISTS test_example_step_results (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				example_result_id INTEGER NOT NULL,
				step_number INTEGER NOT NULL,
				status TEXT NOT NULL DEFAULT 'not_run',
				actual_result TEXT DEFAULT '',
				notes TEXT DEFAULT '',
				item_id INTEGER,
				executed_at DATETIME,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (example_result_id) REFERENCES test_example_results(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE SET NULL,
				UNIQUE(example_result_id, step_number)
			);
			CREATE INDEX IF NOT EXISTS idx_test_example_results_run_id ON test_example_results(run_id);
			CREATE INDEX IF NOT EXISTS idx_test_example_step_results_result_id ON test_example_step_results(example_result_id);
		`,
		Postgres: `
			ALTER TABLE test_cases ADD COLUMN format TEXT NOT NULL DEFAULT 'steps';
			CREATE TABLE IF NOT EXISTS test_case_bdd (
				id SERIAL PRIMARY KEY,
				test_case_id INTEGER NOT NULL UNIQUE,
				gherkin TEXT NOT NULL,
				feature_name TEXT NOT NULL DEFAULT '',
				scenario_keyword TEXT NOT NULL DEFAULT 'Scenario',
				spec TEXT NOT NULL DEFAULT '{}',
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (test_case_id) REFERENCES test_cases(id) ON DELETE CASCADE
			);
			CREATE TABLE IF NOT EXISTS test_run_case_snapshots (
				id SERIAL PRIMARY KEY,
				run_id INTEGER NOT NULL,
				test_case_id INTEGER NOT NULL,
				title TEXT NOT NULL,
				preconditions TEXT DEFAULT '',
				gherkin TEXT NOT NULL,
				spec TEXT NOT NULL DEFAULT '{}',
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (run_id) REFERENCES test_runs(id) ON DELETE CASCADE,
				FOREIGN KEY (test_case_id) REFERENCES test_cases(id) ON DELETE CASCADE,
				UNIQUE(run_id, test_case_id)
			);
			CREATE TABLE IF NOT EXISTS test_example_results (
				id SERIAL PRIMARY KEY,
				run_id INTEGER NOT NULL,
				test_case_id INTEGER NOT NULL,
				example_index INTEGER NOT NULL,
				row_values TEXT NOT NULL DEFAULT '{}',
				status TEXT NOT NULL DEFAULT 'not_run',
				actual_result TEXT DEFAULT '',
				notes TEXT DEFAULT '',
				executed_at TIMESTAMPTZ,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (run_id) REFERENCES test_runs(id) ON DELETE CASCADE,
				FOREIGN KEY (test_case_id) REFERENCES test_cases(id) ON DELETE CASCADE,
				UNIQUE(run_id, test_case_id, example_index)
			);
			CREATE TABLE IF NOT EXISTS test_example_step_results (
				id SERIAL PRIMARY KEY,
				example_result_id INTEGER NOT NULL,
				step_number INTEGER NOT NULL,
				status TEXT NOT NULL DEFAULT 'not_run',
				actual_result TEXT DEFAULT '',
				notes TEXT DEFAULT '',
				item_id INTEGER,
				executed_at TIMESTAMPTZ,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (example_result_id) REFERENCES test_example_results(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE SET NULL,
				UNIQUE(example_result_id, step_number)
			);
			CREATE INDEX IF NOT EXISTS idx_test_example_results_run_id ON test_example_results(run_id);
			CREATE INDEX IF NOT EXISTS idx_test_example_step_results_result_id ON test_example_step_results(example_result_id);
		`,
	},
	{
		Version:       "20260918_workspaces_personal_owner_uniqueness",
		Name:          "Enforce one personal workspace per owner",
		CheckSQLite:   sqliteIndexCheck("uq_workspaces_personal_owner"),
		CheckPostgres: pgIndexCheck("uq_workspaces_personal_owner"),
		SQLite: `
			-- Duplicates from the racy get-or-create keep their oldest row; the
			-- rest become inactive regular workspaces so no data is lost.
			UPDATE workspaces SET is_personal = FALSE, active = FALSE
			WHERE is_personal = TRUE AND id NOT IN (
				SELECT MIN(id) FROM workspaces WHERE is_personal = TRUE GROUP BY owner_id
			);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_workspaces_personal_owner ON workspaces(owner_id) WHERE is_personal = TRUE;
		`,
		Postgres: `
			UPDATE workspaces SET is_personal = false, active = false
			WHERE is_personal = true AND id NOT IN (
				SELECT MIN(id) FROM workspaces WHERE is_personal = true GROUP BY owner_id
			);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_workspaces_personal_owner ON workspaces(owner_id) WHERE is_personal = true;
		`,
	},
	{
		Version:       "20260918_kb_events",
		Name:          "Add portal knowledge-base usage-signal event log",
		CheckSQLite:   sqliteTableCheck("kb_events"),
		CheckPostgres: pgTableCheck("kb_events"),
		SQLite: `
			CREATE TABLE kb_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				channel_id INTEGER NOT NULL,
				portal_customer_id INTEGER,
				event_type TEXT NOT NULL,
				page_id INTEGER,
				workspace_id INTEGER,
				source TEXT,
				query TEXT,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (channel_id) REFERENCES channels(id) ON DELETE CASCADE,
				FOREIGN KEY (portal_customer_id) REFERENCES portal_customers(id) ON DELETE SET NULL,
				FOREIGN KEY (page_id) REFERENCES pages(id) ON DELETE SET NULL,
				CHECK (event_type IN ('search', 'no_result', 'view', 'deflection'))
			);
			CREATE INDEX idx_kb_events_channel_created ON kb_events(channel_id, created_at);
			CREATE INDEX idx_kb_events_type_created ON kb_events(event_type, created_at);
			CREATE INDEX idx_kb_events_customer_created ON kb_events(portal_customer_id, created_at);
		`,
		Postgres: `
			CREATE TABLE kb_events (
				id SERIAL PRIMARY KEY,
				channel_id INTEGER NOT NULL,
				portal_customer_id INTEGER,
				event_type TEXT NOT NULL,
				page_id INTEGER,
				workspace_id INTEGER,
				source TEXT,
				query TEXT,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (channel_id) REFERENCES channels(id) ON DELETE CASCADE,
				FOREIGN KEY (portal_customer_id) REFERENCES portal_customers(id) ON DELETE SET NULL,
				FOREIGN KEY (page_id) REFERENCES pages(id) ON DELETE SET NULL,
				CHECK (event_type IN ('search', 'no_result', 'view', 'deflection'))
			);
			CREATE INDEX idx_kb_events_channel_created ON kb_events(channel_id, created_at);
			CREATE INDEX idx_kb_events_type_created ON kb_events(event_type, created_at);
			CREATE INDEX idx_kb_events_customer_created ON kb_events(portal_customer_id, created_at);
		`,
	},
	{
		Version:       "20260923_email_intake_rate_limit",
		Name:          "Track rate-limited inbound email for flood recovery",
		CheckSQLite:   sqliteColumnCheck("email_message_tracking", "rate_limited_at"),
		CheckPostgres: pgColumnCheck("email_message_tracking", "rate_limited_at"),
		SQLite: `
			ALTER TABLE email_message_tracking ADD COLUMN uid INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE email_message_tracking ADD COLUMN uid_validity INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE email_message_tracking ADD COLUMN rate_limited_at DATETIME;
		`,
		Postgres: `
			ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS uid BIGINT NOT NULL DEFAULT 0;
			ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS uid_validity BIGINT NOT NULL DEFAULT 0;
			ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS rate_limited_at TIMESTAMPTZ;
		`,
	},
	{
		Version:       "20260923_email_reply_outbox_discarded_at",
		Name:          "Let operators discard stuck outbound email replies",
		CheckSQLite:   sqliteColumnCheck("email_reply_outbox", "discarded_at"),
		CheckPostgres: pgColumnCheck("email_reply_outbox", "discarded_at"),
		SQLite: `
			ALTER TABLE email_reply_outbox ADD COLUMN discarded_at DATETIME;
		`,
		Postgres: `
			ALTER TABLE email_reply_outbox ADD COLUMN IF NOT EXISTS discarded_at TIMESTAMPTZ;
		`,
	},
	{
		Version:       "20260924_theme_dark_logo_url",
		Name:          "Add an optional dark-mode company logo URL to themes",
		CheckSQLite:   sqliteColumnCheck("themes", "logo_url_dark"),
		CheckPostgres: pgColumnCheck("themes", "logo_url_dark"),
		SQLite: `
			ALTER TABLE themes ADD COLUMN logo_url_dark TEXT;
		`,
		Postgres: `
			ALTER TABLE themes ADD COLUMN IF NOT EXISTS logo_url_dark TEXT;
		`,
	},
	{
		Version:       "20260924_items_merged_into",
		Name:          "Point merged duplicate tickets at their canonical item",
		CheckSQLite:   sqliteColumnCheck("items", "merged_into_item_id"),
		CheckPostgres: pgColumnCheck("items", "merged_into_item_id"),
		SQLite: `
			ALTER TABLE items ADD COLUMN merged_into_item_id INTEGER REFERENCES items(id) ON DELETE SET NULL;
		`,
		Postgres: `
			ALTER TABLE items ADD COLUMN IF NOT EXISTS merged_into_item_id BIGINT REFERENCES items(id) ON DELETE SET NULL;
		`,
	},
	{
		Version:       "20260924_item_import_rows",
		Name:          "Track ticket CSV import rows for retry idempotency",
		CheckSQLite:   sqliteTableCheck("item_import_rows"),
		CheckPostgres: pgTableCheck("item_import_rows"),
		SQLite: `
			CREATE TABLE item_import_rows (
				workspace_id INTEGER NOT NULL,
				external_ref TEXT NOT NULL,
				item_id INTEGER NOT NULL,
				job_id TEXT NOT NULL,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				PRIMARY KEY (workspace_id, external_ref),
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
		`,
		Postgres: `
			CREATE TABLE item_import_rows (
				workspace_id INTEGER NOT NULL,
				external_ref TEXT NOT NULL,
				item_id INTEGER NOT NULL,
				job_id TEXT NOT NULL,
				created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				PRIMARY KEY (workspace_id, external_ref),
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
		`,
	},
	{
		Version:       "20260925_items_team",
		Name:          "Assign a team to work items",
		CheckSQLite:   sqliteColumnCheck("items", "team_id"),
		CheckPostgres: pgColumnCheck("items", "team_id"),
		SQLite: `
			ALTER TABLE items ADD COLUMN team_id INTEGER REFERENCES teams(id) ON DELETE SET NULL;
			CREATE INDEX IF NOT EXISTS idx_items_team_id ON items(team_id);
		`,
		Postgres: `
			ALTER TABLE items ADD COLUMN IF NOT EXISTS team_id INTEGER REFERENCES teams(id) ON DELETE SET NULL;
			CREATE INDEX IF NOT EXISTS idx_items_team_id ON items(team_id);
		`,
	},
	{
		// Carries the on-call incident history forward from 0.8.9 (WI-1535):
		// rows archive to on_call_incidents_archive and the latest open
		// incident per item migrates into the new model. ReconcileChecksum
		// restamps installs that already ran the original destructive body.
		Version:           "20260925_incidents",
		Name:              "Model incidents as pager state on work items",
		CheckSQLite:       sqliteTableCheck("incidents"),
		CheckPostgres:     pgTableCheck("incidents"),
		ReconcileChecksum: true,
		SQLite: `
			CREATE TABLE incidents (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				item_id INTEGER NOT NULL,
				status TEXT NOT NULL DEFAULT 'triggered',
				urgency TEXT NOT NULL DEFAULT 'high',
				source TEXT NOT NULL DEFAULT 'manual',
				escalation_policy_id INTEGER,
				triggered_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				acknowledged_at DATETIME,
				acknowledged_by INTEGER,
				resolved_at DATETIME,
				resolved_by INTEGER,
				escalation_step INTEGER NOT NULL DEFAULT 0,
				escalation_repeat_count INTEGER NOT NULL DEFAULT 0,
				next_escalation_at DATETIME,
				dedup_key TEXT,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
				FOREIGN KEY (escalation_policy_id) REFERENCES on_call_escalation_policies(id) ON DELETE SET NULL,
				FOREIGN KEY (acknowledged_by) REFERENCES users(id) ON DELETE SET NULL,
				FOREIGN KEY (resolved_by) REFERENCES users(id) ON DELETE SET NULL
			);
			CREATE INDEX idx_incidents_item_id ON incidents(item_id);
			CREATE INDEX idx_incidents_status ON incidents(status);
			CREATE INDEX idx_incidents_escalation_policy_id ON incidents(escalation_policy_id);
			CREATE INDEX idx_incidents_next_escalation ON incidents(next_escalation_at) WHERE status = 'triggered';
			CREATE UNIQUE INDEX uq_incidents_open_item ON incidents(item_id) WHERE status = 'triggered';
			ALTER TABLE items ADD COLUMN incident_id INTEGER REFERENCES incidents(id) ON DELETE SET NULL;
			CREATE UNIQUE INDEX uq_items_incident ON items(incident_id) WHERE incident_id IS NOT NULL;
			CREATE TABLE on_call_incidents_archive (
				id INTEGER PRIMARY KEY,
				escalation_policy_id INTEGER,
				item_id INTEGER,
				status TEXT,
				triggered_at DATETIME,
				acknowledged_at DATETIME,
				acknowledged_by INTEGER,
				resolved_at DATETIME,
				resolved_by INTEGER,
				current_escalation_step INTEGER,
				escalation_repeat_count INTEGER,
				created_at DATETIME
			);
			INSERT INTO on_call_incidents_archive
				SELECT id, escalation_policy_id, item_id, status, triggered_at, acknowledged_at,
					acknowledged_by, resolved_at, resolved_by, current_escalation_step,
					escalation_repeat_count, created_at
				FROM on_call_incidents;
			INSERT INTO incidents (item_id, status, urgency, source, escalation_policy_id,
					triggered_at, acknowledged_at, acknowledged_by, escalation_step,
					escalation_repeat_count, next_escalation_at, created_at, updated_at)
			SELECT o.item_id, o.status, 'high', 'manual',
				CASE WHEN EXISTS (
					SELECT 1 FROM on_call_escalation_policies p WHERE p.id = o.escalation_policy_id
				) THEN o.escalation_policy_id END,
				o.triggered_at, o.acknowledged_at, o.acknowledged_by,
				COALESCE(o.current_escalation_step, 0), COALESCE(o.escalation_repeat_count, 0),
				CASE WHEN o.status = 'triggered' THEN CURRENT_TIMESTAMP END,
				o.created_at, CURRENT_TIMESTAMP
			FROM on_call_incidents o
			WHERE o.item_id IS NOT NULL AND o.status IN ('triggered', 'acknowledged')
				AND NOT EXISTS (
					SELECT 1 FROM on_call_incidents o2
					WHERE o2.item_id = o.item_id AND o2.status IN ('triggered', 'acknowledged')
						AND o2.id > o.id
				);
			UPDATE items SET incident_id = (
				SELECT i.id FROM incidents i
				WHERE i.item_id = items.id AND i.status != 'resolved'
				ORDER BY i.id DESC LIMIT 1
			), updated_at = CURRENT_TIMESTAMP
			WHERE EXISTS (
				SELECT 1 FROM incidents i WHERE i.item_id = items.id
			);
			DROP TABLE IF EXISTS on_call_incidents;
		`,
		Postgres: `
			CREATE TABLE incidents (
				id SERIAL PRIMARY KEY,
				item_id INTEGER NOT NULL,
				status TEXT NOT NULL DEFAULT 'triggered',
				urgency TEXT NOT NULL DEFAULT 'high',
				source TEXT NOT NULL DEFAULT 'manual',
				escalation_policy_id INTEGER,
				triggered_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				acknowledged_at TIMESTAMPTZ,
				acknowledged_by INTEGER,
				resolved_at TIMESTAMPTZ,
				resolved_by INTEGER,
				escalation_step INTEGER NOT NULL DEFAULT 0,
				escalation_repeat_count INTEGER NOT NULL DEFAULT 0,
				next_escalation_at TIMESTAMPTZ,
				dedup_key TEXT,
				created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
				FOREIGN KEY (escalation_policy_id) REFERENCES on_call_escalation_policies(id) ON DELETE SET NULL,
				FOREIGN KEY (acknowledged_by) REFERENCES users(id) ON DELETE SET NULL,
				FOREIGN KEY (resolved_by) REFERENCES users(id) ON DELETE SET NULL
			);
			CREATE INDEX IF NOT EXISTS idx_incidents_item_id ON incidents(item_id);
			CREATE INDEX IF NOT EXISTS idx_incidents_status ON incidents(status);
			CREATE INDEX IF NOT EXISTS idx_incidents_escalation_policy_id ON incidents(escalation_policy_id);
			CREATE INDEX IF NOT EXISTS idx_incidents_next_escalation ON incidents(next_escalation_at) WHERE status = 'triggered';
			CREATE UNIQUE INDEX IF NOT EXISTS uq_incidents_open_item ON incidents(item_id) WHERE status = 'triggered';
			ALTER TABLE items ADD COLUMN IF NOT EXISTS incident_id INTEGER REFERENCES incidents(id) ON DELETE SET NULL;
			CREATE UNIQUE INDEX IF NOT EXISTS uq_items_incident ON items(incident_id) WHERE incident_id IS NOT NULL;
			CREATE TABLE on_call_incidents_archive (
				id INTEGER PRIMARY KEY,
				escalation_policy_id INTEGER,
				item_id INTEGER,
				status TEXT,
				triggered_at TIMESTAMPTZ,
				acknowledged_at TIMESTAMPTZ,
				acknowledged_by INTEGER,
				resolved_at TIMESTAMPTZ,
				resolved_by INTEGER,
				current_escalation_step INTEGER,
				escalation_repeat_count INTEGER,
				created_at TIMESTAMPTZ
			);
			INSERT INTO on_call_incidents_archive
				SELECT id, escalation_policy_id, item_id, status, triggered_at, acknowledged_at,
					acknowledged_by, resolved_at, resolved_by, current_escalation_step,
					escalation_repeat_count, created_at
				FROM on_call_incidents;
			INSERT INTO incidents (item_id, status, urgency, source, escalation_policy_id,
					triggered_at, acknowledged_at, acknowledged_by, escalation_step,
					escalation_repeat_count, next_escalation_at, created_at, updated_at)
			SELECT o.item_id, o.status, 'high', 'manual',
				CASE WHEN EXISTS (
					SELECT 1 FROM on_call_escalation_policies p WHERE p.id = o.escalation_policy_id
				) THEN o.escalation_policy_id END,
				o.triggered_at, o.acknowledged_at, o.acknowledged_by,
				COALESCE(o.current_escalation_step, 0), COALESCE(o.escalation_repeat_count, 0),
				CASE WHEN o.status = 'triggered' THEN CURRENT_TIMESTAMP END,
				o.created_at, CURRENT_TIMESTAMP
			FROM on_call_incidents o
			WHERE o.item_id IS NOT NULL AND o.status IN ('triggered', 'acknowledged')
				AND NOT EXISTS (
					SELECT 1 FROM on_call_incidents o2
					WHERE o2.item_id = o.item_id AND o2.status IN ('triggered', 'acknowledged')
						AND o2.id > o.id
				);
			UPDATE items SET incident_id = (
				SELECT i.id FROM incidents i
				WHERE i.item_id = items.id AND i.status != 'resolved'
				ORDER BY i.id DESC LIMIT 1
			), updated_at = CURRENT_TIMESTAMP
			WHERE EXISTS (
				SELECT 1 FROM incidents i WHERE i.item_id = items.id
			);
			DROP TABLE IF EXISTS on_call_incidents;
		`,
	},
	{
		Version:       "20260926_incident_notification_state",
		Name:          "Schedule delayed and repeated incident notifications",
		CheckSQLite:   sqliteTableCheck("incident_notification_state"),
		CheckPostgres: pgTableCheck("incident_notification_state"),
		SQLite: `
			CREATE TABLE incident_notification_state (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				incident_id INTEGER NOT NULL,
				escalation_rule_id INTEGER NOT NULL,
				notification_rule_id INTEGER NOT NULL,
				repeat_index INTEGER NOT NULL DEFAULT 0,
				next_notification_at DATETIME NOT NULL,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (incident_id) REFERENCES incidents(id) ON DELETE CASCADE,
				FOREIGN KEY (notification_rule_id) REFERENCES on_call_notification_rules(id) ON DELETE CASCADE
			);
			CREATE UNIQUE INDEX uq_incident_notification_state ON incident_notification_state(incident_id, notification_rule_id, repeat_index);
			CREATE INDEX idx_incident_notification_state_due ON incident_notification_state(next_notification_at);
		`,
		Postgres: `
			CREATE TABLE incident_notification_state (
				id SERIAL PRIMARY KEY,
				incident_id INTEGER NOT NULL,
				escalation_rule_id INTEGER NOT NULL,
				notification_rule_id INTEGER NOT NULL,
				repeat_index INTEGER NOT NULL DEFAULT 0,
				next_notification_at TIMESTAMPTZ NOT NULL,
				created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (incident_id) REFERENCES incidents(id) ON DELETE CASCADE,
				FOREIGN KEY (notification_rule_id) REFERENCES on_call_notification_rules(id) ON DELETE CASCADE
			);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_incident_notification_state ON incident_notification_state(incident_id, notification_rule_id, repeat_index);
			CREATE INDEX IF NOT EXISTS idx_incident_notification_state_due ON incident_notification_state(next_notification_at);
		`,
	},
	{
		Version:       "20260927_asset_set_portal_access",
		Name:          "Add per-set portal access grants for asset sets",
		CheckSQLite:   sqliteTableCheck("asset_set_portal_access"),
		CheckPostgres: pgTableCheck("asset_set_portal_access"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS asset_set_portal_access (
				set_id INTEGER PRIMARY KEY,
				granted_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
				granted_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (set_id) REFERENCES asset_management_sets(id) ON DELETE CASCADE
			);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS asset_set_portal_access (
				set_id INTEGER PRIMARY KEY REFERENCES asset_management_sets(id) ON DELETE CASCADE,
				granted_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
				granted_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP
			);
		`,
	},
	{
		Version:       "20260928_sla_engine",
		Name:          "Add SLA calendars, metrics, goals, cycles, and jobs",
		CheckSQLite:   sqliteTableCheck("sla_metrics"),
		CheckPostgres: pgTableCheck("sla_metrics"),
		SQLite:        slaSchema,
		Postgres:      slaSchemaPostgres,
		// The canonical schema was corrected in place (BIGINT durations and
		// hot-path indexes) while this migration was unreleased, so advance the
		// checksum instead of failing databases stamped with the earlier body.
		ReconcileChecksum: true,
	},
	{
		Version:       "20260929_sla_warning_thresholds",
		Name:          "Add SLA warning thresholds",
		CheckSQLite:   sqliteTableCheck("sla_warning_thresholds"),
		CheckPostgres: pgTableCheck("sla_warning_thresholds"),
		SQLite:        slaWarningThresholdsSchema,
		Postgres:      slaWarningThresholdsSchemaPostgres,
	},
	{
		Version:       "20260930_sla_cycle_source_id",
		Name:          "Add SLA cycle import source identity",
		CheckSQLite:   sqliteColumnCheck("item_sla_cycles", "source_id"),
		CheckPostgres: pgColumnCheck("item_sla_cycles", "source_id"),
		SQLite:        slaImportSchema,
		Postgres:      slaImportSchemaPostgres,
	},
	{
		Version:       "20260932_sla_hot_indexes",
		Name:          "Add SLA job and cycle hot-path indexes",
		CheckSQLite:   sqliteIndexCheck("idx_item_sla_cycles_metric"),
		CheckPostgres: pgIndexCheck("idx_item_sla_cycles_metric"),
		SQLite: `
			CREATE INDEX IF NOT EXISTS idx_item_sla_cycles_metric ON item_sla_cycles(metric_id);
			CREATE INDEX IF NOT EXISTS idx_item_sla_cycles_goal ON item_sla_cycles(goal_id);
			CREATE INDEX IF NOT EXISTS idx_item_sla_cycles_calendar ON item_sla_cycles(calendar_id);
			CREATE INDEX IF NOT EXISTS idx_sla_jobs_cycle ON sla_jobs(cycle_id);
			CREATE INDEX IF NOT EXISTS idx_sla_jobs_item ON sla_jobs(item_id);
			CREATE INDEX IF NOT EXISTS idx_sla_jobs_metric ON sla_jobs(metric_id);
		`,
		Postgres: `
			CREATE INDEX IF NOT EXISTS idx_item_sla_cycles_metric ON item_sla_cycles(metric_id);
			CREATE INDEX IF NOT EXISTS idx_item_sla_cycles_goal ON item_sla_cycles(goal_id);
			CREATE INDEX IF NOT EXISTS idx_item_sla_cycles_calendar ON item_sla_cycles(calendar_id);
			CREATE INDEX IF NOT EXISTS idx_sla_jobs_cycle ON sla_jobs(cycle_id);
			CREATE INDEX IF NOT EXISTS idx_sla_jobs_item ON sla_jobs(item_id);
			CREATE INDEX IF NOT EXISTS idx_sla_jobs_metric ON sla_jobs(metric_id);
		`,
	},
	{
		Version:       "20261001_action_trigger_marks",
		Name:          "Per-action inactivity trigger marks (WI-1132)",
		CheckSQLite:   sqliteTableCheck("action_trigger_marks"),
		CheckPostgres: pgTableCheck("action_trigger_marks"),
		SQLite: `
			CREATE TABLE action_trigger_marks (
				action_id INTEGER NOT NULL,
				item_id INTEGER NOT NULL,
				last_activity_at DATETIME NOT NULL,
				marked_at DATETIME NOT NULL,
				PRIMARY KEY (action_id, item_id),
				FOREIGN KEY (action_id) REFERENCES actions(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
			CREATE INDEX idx_action_trigger_marks_item ON action_trigger_marks(item_id);
		`,
		Postgres: `
			CREATE TABLE action_trigger_marks (
				action_id BIGINT NOT NULL,
				item_id BIGINT NOT NULL,
				last_activity_at TIMESTAMPTZ NOT NULL,
				marked_at TIMESTAMPTZ NOT NULL,
				PRIMARY KEY (action_id, item_id),
				FOREIGN KEY (action_id) REFERENCES actions(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_action_trigger_marks_item ON action_trigger_marks(item_id);
		`,
	},
	{
		Version:       "20261001_canned_responses",
		Name:          "Workspace canned responses for support agents (WI-1138)",
		CheckSQLite:   sqliteTableCheck("canned_responses"),
		CheckPostgres: pgTableCheck("canned_responses"),
		SQLite: `
			CREATE TABLE canned_responses (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_id INTEGER NOT NULL,
				name TEXT NOT NULL,
				body TEXT NOT NULL,
				is_private BOOLEAN NOT NULL DEFAULT false,
				is_active BOOLEAN NOT NULL DEFAULT true,
				created_by INTEGER,
				updated_by INTEGER,
				used_count INTEGER NOT NULL DEFAULT 0,
				last_used_at DATETIME,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL,
				FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL
			);
			CREATE UNIQUE INDEX uq_canned_responses_ws_name_ci ON canned_responses(LOWER(name), workspace_id);
			CREATE INDEX idx_canned_responses_ws_active ON canned_responses(workspace_id, is_active, name);
		`,
		Postgres: `
			CREATE TABLE canned_responses (
				id BIGSERIAL PRIMARY KEY,
				workspace_id BIGINT NOT NULL,
				name TEXT NOT NULL,
				body TEXT NOT NULL,
				is_private BOOLEAN NOT NULL DEFAULT false,
				is_active BOOLEAN NOT NULL DEFAULT true,
				created_by BIGINT,
				updated_by BIGINT,
				used_count INTEGER NOT NULL DEFAULT 0,
				last_used_at TIMESTAMPTZ,
				created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL,
				FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL
			);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_canned_responses_ws_name_ci ON canned_responses(LOWER(name), workspace_id);
			CREATE INDEX IF NOT EXISTS idx_canned_responses_ws_active ON canned_responses(workspace_id, is_active, name);
		`,
	},
	{
		Version:       "20261001_board_view_settings",
		Name:          "Add view settings and convert board JSON columns to JSONB",
		CheckSQLite:   sqliteColumnCheck("board_configurations", "view_settings"),
		CheckPostgres: pgColumnCheck("board_configurations", "view_settings"),
		SQLite:        "ALTER TABLE board_configurations ADD COLUMN view_settings TEXT",
		Postgres: `
			ALTER TABLE board_configurations ADD COLUMN view_settings JSONB;
			ALTER TABLE board_configurations ALTER COLUMN backlog_status_ids TYPE JSONB USING NULLIF(btrim(backlog_status_ids), '')::jsonb;
			ALTER TABLE board_configurations ALTER COLUMN list_columns TYPE JSONB USING NULLIF(btrim(list_columns), '')::jsonb;
			ALTER TABLE board_configurations ALTER COLUMN roadmap_config TYPE JSONB USING NULLIF(btrim(roadmap_config), '')::jsonb;
			ALTER TABLE board_configurations ALTER COLUMN card_fields TYPE JSONB USING NULLIF(btrim(card_fields), '')::jsonb;
		`,
	},
	{
		Version: "20261002_jsonb_hygiene",
		Name:    "Convert remaining legacy JSON TEXT columns to JSONB",
		CheckPostgresFn: pgJSONBColumnsCheck(
			[2]string{"reviews", "review_data"},
			[2]string{"test_coverage_configurations", "requirement_item_type_ids"},
		),
		SQLite: "",
		Postgres: `
			ALTER TABLE reviews ALTER COLUMN review_data TYPE JSONB USING NULLIF(btrim(review_data), '')::jsonb;
			ALTER TABLE test_coverage_configurations ALTER COLUMN requirement_item_type_ids TYPE JSONB USING NULLIF(btrim(requirement_item_type_ids), '')::jsonb;
		`,
	},
	{
		Version:       "20261003_item_history_portal_actors",
		Name:          "Carry portal-customer and system actors in item history",
		CheckSQLite:   sqliteColumnCheck("item_history", "actor_kind"),
		CheckPostgres: pgColumnCheck("item_history", "actor_kind"),
		// SQLite cannot drop NOT NULL in place; ApplySQLite rebuilds the table.
		SQLite: "item_history actor attribution rebuild (applySQLiteItemHistoryPortalActors)",
		Postgres: `
			ALTER TABLE item_history ALTER COLUMN user_id DROP NOT NULL;
			ALTER TABLE item_history ADD COLUMN actor_kind TEXT NOT NULL DEFAULT 'user';
			ALTER TABLE item_history ADD COLUMN actor_portal_customer_id INTEGER REFERENCES portal_customers(id) ON DELETE SET NULL;
		`,
		ApplySQLite: applySQLiteItemHistoryPortalActors,
	},
	{
		Version:       "20261003_attachments_portal_uploader",
		Name:          "Attribute attachment uploads to portal customers",
		CheckSQLite:   sqliteColumnCheck("attachments", "uploaded_by_portal_customer_id"),
		CheckPostgres: pgColumnCheck("attachments", "uploaded_by_portal_customer_id"),
		SQLite: `
			ALTER TABLE attachments ADD COLUMN uploaded_by_portal_customer_id INTEGER REFERENCES portal_customers(id) ON DELETE SET NULL;
			CREATE INDEX idx_attachments_uploaded_by_portal_customer ON attachments(uploaded_by_portal_customer_id);
		`,
		Postgres: `
			ALTER TABLE attachments ADD COLUMN IF NOT EXISTS uploaded_by_portal_customer_id INTEGER REFERENCES portal_customers(id) ON DELETE SET NULL;
			CREATE INDEX IF NOT EXISTS idx_attachments_uploaded_by_portal_customer ON attachments(uploaded_by_portal_customer_id);
		`,
	},
	{
		Version: "20261004_import_jobs_scope_fk",
		Name:    "Drop the stale asset-set foreign key from the generic import tables",
		// The 20260924 rename preserved the original set_id →
		// asset_management_sets foreign keys under the new scope_id name, so
		// on every upgraded install ticket CSV imports (scope_id = workspace
		// id) fail the constraint and deleting an asset set can cascade into
		// unrelated import rows. Fresh installs never had the FKs; the checks
		// report the effect present when neither table carries such an FK.
		CheckSQLite: `
			SELECT CASE WHEN (SELECT COUNT(*) FROM pragma_foreign_key_list('import_jobs') WHERE "table"='asset_management_sets') = 0
				AND (SELECT COUNT(*) FROM pragma_foreign_key_list('import_uploads') WHERE "table"='asset_management_sets') = 0
			THEN 1 ELSE 0 END`,
		CheckPostgres: `
			SELECT CASE WHEN COUNT(*) = 0 THEN 1 ELSE 0 END
			FROM pg_constraint con
			JOIN pg_class child ON child.oid = con.conrelid
			JOIN pg_class parent ON parent.oid = con.confrelid
			JOIN pg_namespace n ON n.oid = child.relnamespace
			WHERE con.contype = 'f'
				AND n.nspname = current_schema()
				AND child.relname IN ('import_jobs', 'import_uploads')
				AND parent.relname = 'asset_management_sets'`,
		// SQLite cannot drop a constraint in place; rebuild both tables
		// without the asset-set FK, copying rows and restoring the indexes.
		SQLite: `
			CREATE TABLE import_jobs_scope_fk_rebuild (
				id TEXT PRIMARY KEY,
				kind TEXT NOT NULL DEFAULT 'asset',
				scope_id INTEGER NOT NULL,
				status TEXT NOT NULL DEFAULT 'queued',
				phase TEXT DEFAULT 'initializing',
				file_path TEXT NOT NULL,
				config_json TEXT,
				progress_json TEXT,
				error_message TEXT,
				created_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				started_at DATETIME,
				completed_at DATETIME,
				lease_expires_at BIGINT
			);
			INSERT INTO import_jobs_scope_fk_rebuild
				SELECT id, kind, scope_id, status, phase, file_path, config_json, progress_json, error_message, created_by, created_at, started_at, completed_at, lease_expires_at
				FROM import_jobs;
			DROP TABLE import_jobs;
			ALTER TABLE import_jobs_scope_fk_rebuild RENAME TO import_jobs;
			CREATE INDEX IF NOT EXISTS idx_import_jobs_scope ON import_jobs(scope_id);
			CREATE INDEX IF NOT EXISTS idx_import_jobs_status ON import_jobs(status);
			CREATE INDEX IF NOT EXISTS idx_import_jobs_created_by ON import_jobs(created_by);
			CREATE TABLE import_uploads_scope_fk_rebuild (
				id TEXT PRIMARY KEY,
				kind TEXT NOT NULL DEFAULT 'asset',
				scope_id INTEGER NOT NULL,
				created_by INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
				created_at BIGINT NOT NULL
			);
			INSERT INTO import_uploads_scope_fk_rebuild
				SELECT id, kind, scope_id, created_by, created_at
				FROM import_uploads;
			DROP TABLE import_uploads;
			ALTER TABLE import_uploads_scope_fk_rebuild RENAME TO import_uploads;
		`,
		Postgres: `
			DO $$
			DECLARE fk record;
			BEGIN
				FOR fk IN
					SELECT rel.relname AS table_name, con.conname AS constraint_name
					FROM pg_constraint con
					JOIN pg_class rel ON rel.oid = con.conrelid
					JOIN pg_class parent ON parent.oid = con.confrelid
					JOIN pg_namespace n ON n.oid = rel.relnamespace
					WHERE con.contype = 'f'
						AND n.nspname = current_schema()
						AND rel.relname IN ('import_jobs', 'import_uploads')
						AND parent.relname = 'asset_management_sets'
				LOOP
					EXECUTE format('ALTER TABLE %I DROP CONSTRAINT %I', fk.table_name, fk.constraint_name);
				END LOOP;
			END $$;
		`,
	},
	{
		Version:       "20261005_portal_customers_erased_at",
		Name:          "Add irreversible Article 17 erasure state to portal customers (WI-1550)",
		CheckSQLite:   sqliteColumnCheck("portal_customers", "erased_at"),
		CheckPostgres: pgColumnCheck("portal_customers", "erased_at"),
		SQLite:        `ALTER TABLE portal_customers ADD COLUMN erased_at DATETIME`,
		Postgres:      `ALTER TABLE portal_customers ADD COLUMN IF NOT EXISTS erased_at TIMESTAMPTZ`,
	},
	{
		Version:       "20261005_customer_erasure_records",
		Name:          "Add DSAR erasure completion evidence table for portal customers (WI-1550)",
		CheckSQLite:   sqliteTableCheck("customer_erasure_records"),
		CheckPostgres: pgTableCheck("customer_erasure_records"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS customer_erasure_records (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				portal_customer_id INTEGER NOT NULL,
				requested_by TEXT NOT NULL,
				requested_at DATETIME NOT NULL,
				approved_by INTEGER NOT NULL,
				executed_at DATETIME NOT NULL,
				policy_version TEXT NOT NULL,
				notes TEXT,
				FOREIGN KEY (portal_customer_id) REFERENCES portal_customers(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_customer_erasure_records_customer_id ON customer_erasure_records(portal_customer_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS customer_erasure_records (
				id SERIAL PRIMARY KEY,
				portal_customer_id INTEGER NOT NULL,
				requested_by TEXT NOT NULL,
				requested_at TIMESTAMPTZ NOT NULL,
				approved_by INTEGER NOT NULL,
				executed_at TIMESTAMPTZ NOT NULL,
				policy_version TEXT NOT NULL,
				notes TEXT,
				FOREIGN KEY (portal_customer_id) REFERENCES portal_customers(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_customer_erasure_records_customer_id ON customer_erasure_records(portal_customer_id);
		`,
	},
	{
		Version:       "20261006_portal_customers_deactivated_at",
		Name:          "Add security deactivation lifecycle state to portal customers (WI-1554)",
		CheckSQLite:   sqliteColumnCheck("portal_customers", "deactivated_at"),
		CheckPostgres: pgColumnCheck("portal_customers", "deactivated_at"),
		SQLite:        `ALTER TABLE portal_customers ADD COLUMN deactivated_at DATETIME`,
		Postgres:      `ALTER TABLE portal_customers ADD COLUMN IF NOT EXISTS deactivated_at TIMESTAMPTZ`,
	},
	{
		Version:       "20261006_portal_customers_created_via",
		Name:          "Record creation provenance on portal customers (WI-1553)",
		CheckSQLite:   sqliteColumnCheck("portal_customers", "created_via"),
		CheckPostgres: pgColumnCheck("portal_customers", "created_via"),
		// The DEFAULT backfills existing rows to 'unknown' in the same
		// statement — no separate rewrite is needed.
		SQLite:   `ALTER TABLE portal_customers ADD COLUMN created_via TEXT NOT NULL DEFAULT 'unknown'`,
		Postgres: `ALTER TABLE portal_customers ADD COLUMN IF NOT EXISTS created_via TEXT NOT NULL DEFAULT 'unknown'`,
	},
	{
		Version:       "20261006_item_import_rows_lookup_indexes",
		Name:          "Index ticket import mapping by job and item (WI-1596)",
		CheckSQLite:   sqliteIndexCheck("idx_item_import_rows_job_id"),
		CheckPostgres: pgIndexCheck("idx_item_import_rows_job_id"),
		SQLite: `
			CREATE INDEX IF NOT EXISTS idx_item_import_rows_job_id ON item_import_rows(job_id);
			CREATE INDEX IF NOT EXISTS idx_item_import_rows_item_id ON item_import_rows(item_id);
		`,
		Postgres: `
			CREATE INDEX IF NOT EXISTS idx_item_import_rows_job_id ON item_import_rows(job_id);
			CREATE INDEX IF NOT EXISTS idx_item_import_rows_item_id ON item_import_rows(item_id);
		`,
	},
	{
		Version:       "20261006_email_tracking_sender_indexes",
		Name:          "Index email sender lookups by channel and normalized address (WI-1597)",
		CheckSQLite:   sqliteIndexCheck("idx_email_message_tracking_sender"),
		CheckPostgres: pgIndexCheck("idx_email_message_tracking_sender"),
		SQLite: `
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_sender ON email_message_tracking(from_email);
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_channel_sender_time ON email_message_tracking(channel_id, LOWER(from_email), processed_at);
		`,
		Postgres: `
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_sender ON email_message_tracking(from_email);
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_channel_sender_time ON email_message_tracking(channel_id, LOWER(from_email), processed_at);
		`,
	},
	{
		// Incidents had a never-read dedup_key column and scheduled incident
		// notifications kept no escalation-rule reference (WI-1536). The drop
		// removes the dead column; the state table rebuild adds the missing
		// foreign key after clearing rows whose rule no longer exists.
		Version: "20261006_incident_state_hardening",
		Name:    "Drop incidents.dedup_key and reference escalation rules from notification state",
		CheckSQLite: `
			SELECT CASE WHEN (SELECT COUNT(*) FROM pragma_table_info('incidents') WHERE name='dedup_key') = 0
				AND (SELECT COUNT(*) FROM pragma_foreign_key_list('incident_notification_state') WHERE "table"='on_call_escalation_rules') > 0
			THEN 1 ELSE 0 END`,
		CheckPostgres: `
			SELECT CASE WHEN NOT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = 'incidents' AND column_name = 'dedup_key'
			) AND EXISTS (
				SELECT 1 FROM pg_constraint con
				JOIN pg_class child ON child.oid = con.conrelid
				JOIN pg_class parent ON parent.oid = con.confrelid
				JOIN pg_namespace n ON n.oid = child.relnamespace
				WHERE con.contype = 'f' AND n.nspname = current_schema()
					AND child.relname = 'incident_notification_state'
					AND parent.relname = 'on_call_escalation_rules'
			) THEN 1 ELSE 0 END`,
		// Databases stamped before the constraint was renamed to match the
		// fresh-schema default are restamped rather than rejected.
		Superseded: []string{"f5adf8c7e589157ad5b7b2a254875f05d0d78382ce4997c43696d7f88293e8f2"},
		SQLite: `
			ALTER TABLE incidents DROP COLUMN dedup_key;
			DELETE FROM incident_notification_state WHERE escalation_rule_id NOT IN (SELECT id FROM on_call_escalation_rules);
			CREATE TABLE incident_notification_state_state_fk_rebuild (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				incident_id INTEGER NOT NULL,
				escalation_rule_id INTEGER NOT NULL,
				notification_rule_id INTEGER NOT NULL,
				repeat_index INTEGER NOT NULL DEFAULT 0,
				next_notification_at DATETIME NOT NULL,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (incident_id) REFERENCES incidents(id) ON DELETE CASCADE,
				FOREIGN KEY (escalation_rule_id) REFERENCES on_call_escalation_rules(id) ON DELETE CASCADE,
				FOREIGN KEY (notification_rule_id) REFERENCES on_call_notification_rules(id) ON DELETE CASCADE
			);
			INSERT INTO incident_notification_state_state_fk_rebuild
				SELECT id, incident_id, escalation_rule_id, notification_rule_id, repeat_index,
					next_notification_at, created_at, updated_at
				FROM incident_notification_state;
			DROP TABLE incident_notification_state;
			ALTER TABLE incident_notification_state_state_fk_rebuild RENAME TO incident_notification_state;
			CREATE UNIQUE INDEX uq_incident_notification_state ON incident_notification_state(incident_id, notification_rule_id, repeat_index);
			CREATE INDEX idx_incident_notification_state_due ON incident_notification_state(next_notification_at);
		`,
		Postgres: `
			ALTER TABLE incidents DROP COLUMN IF EXISTS dedup_key;
			DELETE FROM incident_notification_state WHERE escalation_rule_id NOT IN (SELECT id FROM on_call_escalation_rules);
			ALTER TABLE incident_notification_state DROP CONSTRAINT IF EXISTS incident_notification_state_escalation_rule_id_fkey;
			ALTER TABLE incident_notification_state ADD CONSTRAINT incident_notification_state_escalation_rule_id_fkey
				FOREIGN KEY (escalation_rule_id) REFERENCES on_call_escalation_rules(id) ON DELETE CASCADE;
		`,
	},
	{
		// Outbox delivery leases need an owner so a manual retry can tell a
		// live claim from retry backoff (WI-1572).
		Version:       "20261006_email_outbox_lease_owner",
		Name:          "Track outbound-email delivery lease ownership",
		CheckSQLite:   sqliteColumnCheck("email_reply_outbox", "lease_owner"),
		CheckPostgres: pgColumnCheck("email_reply_outbox", "lease_owner"),
		SQLite: `
			ALTER TABLE email_reply_outbox ADD COLUMN lease_owner TEXT;
		`,
		Postgres: `
			ALTER TABLE email_reply_outbox ADD COLUMN IF NOT EXISTS lease_owner TEXT;
		`,
	},
	{
		Version:         "20261002_view_settings_backfill_tools",
		Name:            "Backfill tools entries into stored workspace view-visibility overrides",
		CheckSQLiteFn:   checkViewSettingsToolsBackfill,
		CheckPostgresFn: checkViewSettingsToolsBackfill,
		SQLite:          "applyViewSettingsToolsBackfill:v1",
		Postgres:        "applyViewSettingsToolsBackfill:v1",
		ApplySQLite:     applyViewSettingsToolsBackfill,
		ApplyPostgres:   applyViewSettingsToolsBackfill,
	},
	{
		Version:       "20261007_support_queues",
		Name:          "Persisted, scope-aware support queues (WI-1603)",
		CheckSQLite:   sqliteTableCheck("queues"),
		CheckPostgres: pgTableCheck("queues"),
		SQLite: `
			CREATE TABLE queues (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_id INTEGER NOT NULL,
				collection_id INTEGER,
				name TEXT NOT NULL,
				ql_query TEXT NOT NULL,
				filter_state TEXT,
				position INTEGER NOT NULL DEFAULT 0,
				created_by INTEGER,
				builtin_key TEXT,
				is_hidden BOOLEAN NOT NULL DEFAULT false,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (collection_id) REFERENCES collections(id) ON DELETE CASCADE,
				FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
			);
			CREATE INDEX idx_queues_workspace_scope ON queues(workspace_id, collection_id, position);
			CREATE UNIQUE INDEX uq_queues_ws_builtin ON queues(workspace_id, builtin_key) WHERE collection_id IS NULL AND builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX uq_queues_coll_builtin ON queues(collection_id, builtin_key) WHERE collection_id IS NOT NULL AND builtin_key IS NOT NULL;
		`,
		Postgres: `
			CREATE TABLE queues (
				id BIGSERIAL PRIMARY KEY,
				workspace_id BIGINT NOT NULL,
				collection_id BIGINT,
				name TEXT NOT NULL,
				ql_query TEXT NOT NULL,
				filter_state TEXT,
				position INTEGER NOT NULL DEFAULT 0,
				created_by BIGINT,
				builtin_key TEXT,
				is_hidden BOOLEAN NOT NULL DEFAULT false,
				created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (collection_id) REFERENCES collections(id) ON DELETE CASCADE,
				FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
			);
			CREATE INDEX IF NOT EXISTS idx_queues_workspace_scope ON queues(workspace_id, collection_id, position);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_queues_ws_builtin ON queues(workspace_id, builtin_key) WHERE collection_id IS NULL AND builtin_key IS NOT NULL;
			CREATE UNIQUE INDEX IF NOT EXISTS uq_queues_coll_builtin ON queues(collection_id, builtin_key) WHERE collection_id IS NOT NULL AND builtin_key IS NOT NULL;
		`,
	},
	{
		Version:       "20261008_item_participants",
		Name:          "External request participants on work items (WI-1136)",
		CheckSQLite:   sqliteTableCheck("item_participants"),
		CheckPostgres: pgTableCheck("item_participants"),
		SQLite: `
			CREATE TABLE item_participants (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				item_id INTEGER NOT NULL,
				portal_customer_id INTEGER NOT NULL,
				added_by INTEGER,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
				FOREIGN KEY (portal_customer_id) REFERENCES portal_customers(id) ON DELETE CASCADE,
				FOREIGN KEY (added_by) REFERENCES users(id) ON DELETE SET NULL,
				UNIQUE(item_id, portal_customer_id)
			);
			CREATE INDEX idx_item_participants_item ON item_participants(item_id);
			CREATE INDEX idx_item_participants_customer ON item_participants(portal_customer_id);
		`,
		Postgres: `
			CREATE TABLE item_participants (
				id BIGSERIAL PRIMARY KEY,
				item_id BIGINT NOT NULL,
				portal_customer_id BIGINT NOT NULL,
				added_by BIGINT,
				created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
				FOREIGN KEY (portal_customer_id) REFERENCES portal_customers(id) ON DELETE CASCADE,
				FOREIGN KEY (added_by) REFERENCES users(id) ON DELETE SET NULL,
				UNIQUE(item_id, portal_customer_id)
			);
			CREATE INDEX IF NOT EXISTS idx_item_participants_item ON item_participants(item_id);
			CREATE INDEX IF NOT EXISTS idx_item_participants_customer ON item_participants(portal_customer_id);
		`,
	},
	{
		Version:       "20261009_email_reply_outbox_per_recipient",
		Name:          "Allow one outbound reply per comment recipient (WI-1136)",
		CheckSQLite:   sqliteIndexCheck("uq_email_reply_outbox_comment_recipient"),
		CheckPostgres: pgIndexCheck("uq_email_reply_outbox_comment_recipient"),
		Postgres: `
			ALTER TABLE email_reply_outbox DROP CONSTRAINT IF EXISTS email_reply_outbox_comment_id_key;
			CREATE UNIQUE INDEX IF NOT EXISTS uq_email_reply_outbox_comment_recipient
				ON email_reply_outbox(comment_id, to_email);
		`,
		// SQLite cannot drop the inline UNIQUE(comment_id) without a table
		// rebuild. The SQL field stays non-empty so the runner reaches
		// ApplySQLite instead of stamping the row.
		SQLite:      "applySQLiteEmailReplyOutboxPerRecipient:v1",
		ApplySQLite: applySQLiteEmailReplyOutboxPerRecipient,
	},
	{
		Version:       "20261010_portal_org_sharing",
		Name:          "Portal organisation request sharing (WI-1139)",
		CheckSQLite:   sqliteColumnCheck("customer_organisations", "settings"),
		CheckPostgres: pgColumnCheck("customer_organisations", "settings"),
		SQLite: `
			ALTER TABLE customer_organisations ADD COLUMN settings TEXT NOT NULL DEFAULT '{}';
			ALTER TABLE contact_roles ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE items ADD COLUMN portal_org_shared BOOLEAN NOT NULL DEFAULT false;
		`,
		Postgres: `
			ALTER TABLE customer_organisations ADD COLUMN IF NOT EXISTS settings JSONB NOT NULL DEFAULT '{}'::JSONB;
			ALTER TABLE contact_roles ADD COLUMN IF NOT EXISTS sort_order INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE items ADD COLUMN IF NOT EXISTS portal_org_shared BOOLEAN NOT NULL DEFAULT false;
		`,
	},
	{
		Version:       "20261011_item_support_events",
		Name:          "Append-only ticket fact events for support metrics (WI-1133)",
		CheckSQLite:   sqliteTableCheck("item_support_events"),
		CheckPostgres: pgTableCheck("item_support_events"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS item_support_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_id INTEGER NOT NULL,
				item_id INTEGER NOT NULL,
				kind TEXT NOT NULL,
				occurred_at DATETIME NOT NULL,
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_item_support_events_scope ON item_support_events(workspace_id, kind, occurred_at);
			CREATE INDEX IF NOT EXISTS idx_item_support_events_item ON item_support_events(item_id, kind);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_item_support_events_single_shot ON item_support_events(item_id, kind) WHERE kind IN ('first_response', 'resolved');

			INSERT INTO item_support_events (workspace_id, item_id, kind, occurred_at)
			SELECT i.workspace_id, i.id, 'first_response', MIN(c.created_at)
			FROM items i
			JOIN comments c ON c.item_id = i.id
			WHERE (i.channel_id IS NOT NULL OR i.creator_portal_customer_id IS NOT NULL)
				AND c.is_private = false
				AND c.author_id IS NOT NULL
				AND c.portal_customer_id IS NULL
			GROUP BY i.workspace_id, i.id
			ON CONFLICT DO NOTHING;

			INSERT INTO item_support_events (workspace_id, item_id, kind, occurred_at)
			SELECT i.workspace_id, ih.item_id, 'resolved', MIN(ih.changed_at)
			FROM items i
			JOIN item_history ih ON ih.item_id = i.id AND ih.field_name = 'status_id'
			JOIN statuses st ON ih.new_value = CAST(st.id AS TEXT)
			JOIN status_categories sc ON st.category_id = sc.id AND sc.is_completed = true
			WHERE (i.channel_id IS NOT NULL OR i.creator_portal_customer_id IS NOT NULL)
			GROUP BY i.workspace_id, ih.item_id
			ON CONFLICT DO NOTHING;

			INSERT INTO item_support_events (workspace_id, item_id, kind, occurred_at)
			SELECT i.workspace_id, ih.item_id, 'reopened', ih.changed_at
			FROM items i
			JOIN item_history ih ON ih.item_id = i.id AND ih.field_name = 'status_id'
			JOIN statuses st_old ON ih.old_value = CAST(st_old.id AS TEXT)
			JOIN status_categories sc_old ON st_old.category_id = sc_old.id AND sc_old.is_completed = true
			LEFT JOIN statuses st_new ON ih.new_value = CAST(st_new.id AS TEXT)
			LEFT JOIN status_categories sc_new ON st_new.category_id = sc_new.id
			WHERE (i.channel_id IS NOT NULL OR i.creator_portal_customer_id IS NOT NULL)
				AND COALESCE(sc_new.is_completed, false) = false;
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS item_support_events (
				id BIGSERIAL PRIMARY KEY,
				workspace_id BIGINT NOT NULL,
				item_id BIGINT NOT NULL,
				kind TEXT NOT NULL,
				occurred_at TIMESTAMPTZ NOT NULL,
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_item_support_events_scope ON item_support_events(workspace_id, kind, occurred_at);
			CREATE INDEX IF NOT EXISTS idx_item_support_events_item ON item_support_events(item_id, kind);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_item_support_events_single_shot ON item_support_events(item_id, kind) WHERE kind IN ('first_response', 'resolved');

			INSERT INTO item_support_events (workspace_id, item_id, kind, occurred_at)
			SELECT i.workspace_id, i.id, 'first_response', MIN(c.created_at)
			FROM items i
			JOIN comments c ON c.item_id = i.id
			WHERE (i.channel_id IS NOT NULL OR i.creator_portal_customer_id IS NOT NULL)
				AND c.is_private = false
				AND c.author_id IS NOT NULL
				AND c.portal_customer_id IS NULL
			GROUP BY i.workspace_id, i.id
			ON CONFLICT DO NOTHING;

			INSERT INTO item_support_events (workspace_id, item_id, kind, occurred_at)
			SELECT i.workspace_id, ih.item_id, 'resolved', MIN(ih.changed_at)
			FROM items i
			JOIN item_history ih ON ih.item_id = i.id AND ih.field_name = 'status_id'
			JOIN statuses st ON ih.new_value = CAST(st.id AS TEXT)
			JOIN status_categories sc ON st.category_id = sc.id AND sc.is_completed = true
			WHERE (i.channel_id IS NOT NULL OR i.creator_portal_customer_id IS NOT NULL)
			GROUP BY i.workspace_id, ih.item_id
			ON CONFLICT DO NOTHING;

			INSERT INTO item_support_events (workspace_id, item_id, kind, occurred_at)
			SELECT i.workspace_id, ih.item_id, 'reopened', ih.changed_at
			FROM items i
			JOIN item_history ih ON ih.item_id = i.id AND ih.field_name = 'status_id'
			JOIN statuses st_old ON ih.old_value = CAST(st_old.id AS TEXT)
			JOIN status_categories sc_old ON st_old.category_id = sc_old.id AND sc_old.is_completed = true
			LEFT JOIN statuses st_new ON ih.new_value = CAST(st_new.id AS TEXT)
			LEFT JOIN status_categories sc_new ON st_new.category_id = sc_new.id
			WHERE (i.channel_id IS NOT NULL OR i.creator_portal_customer_id IS NOT NULL)
				AND COALESCE(sc_new.is_completed, false) = false;
		`,
	},
	{
		Version: "20261002_zammad_ticket_change_history",
		Name:    "Record observed Zammad ticket field changes",
		CheckSQLite: `
			SELECT CASE WHEN EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'zammad_ticket_changes')
			THEN 1 ELSE 0 END
		`,
		CheckPostgres: `
			SELECT CASE WHEN EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'zammad_ticket_changes')
			THEN 1 ELSE 0 END
		`,
		SQLite: `
			CREATE TABLE zammad_ticket_changes (
				id TEXT PRIMARY KEY,
				ticket_link_id TEXT NOT NULL,
				field_name TEXT NOT NULL CHECK (field_name IN ('status', 'owner', 'group')),
				old_value_id INTEGER,
				old_value_name TEXT NOT NULL DEFAULT '',
				new_value_id INTEGER,
				new_value_name TEXT NOT NULL DEFAULT '',
				observed_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (ticket_link_id) REFERENCES zammad_ticket_links(id) ON DELETE CASCADE
			);
			CREATE INDEX idx_zammad_ticket_changes_link_observed ON zammad_ticket_changes(ticket_link_id, observed_at DESC);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS zammad_ticket_changes (
				id TEXT PRIMARY KEY,
				ticket_link_id TEXT NOT NULL REFERENCES zammad_ticket_links(id) ON DELETE CASCADE,
				field_name TEXT NOT NULL CHECK (field_name IN ('status', 'owner', 'group')),
				old_value_id INTEGER,
				old_value_name TEXT NOT NULL DEFAULT '',
				new_value_id INTEGER,
				new_value_name TEXT NOT NULL DEFAULT '',
				observed_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
			);
			CREATE INDEX IF NOT EXISTS idx_zammad_ticket_changes_link_observed ON zammad_ticket_changes(ticket_link_id, observed_at DESC);
		`,
	},
	{
		Version:       "20260931_item_history_source",
		Name:          "Record the acting surface on item history rows",
		CheckSQLite:   sqliteColumnCheck("item_history", "source"),
		CheckPostgres: pgColumnCheck("item_history", "source"),
		SQLite:        "ALTER TABLE item_history ADD COLUMN source TEXT",
		Postgres:      "ALTER TABLE item_history ADD COLUMN IF NOT EXISTS source TEXT",
	},
	{
		Version:       "20260931_item_history_agent_run",
		Name:          "Link agent-written item history rows to the run that made them",
		CheckSQLite:   sqliteColumnCheck("item_history", "agent_run_id"),
		CheckPostgres: pgColumnCheck("item_history", "agent_run_id"),
		SQLite:        "ALTER TABLE item_history ADD COLUMN agent_run_id INTEGER",
		Postgres:      "ALTER TABLE item_history ADD COLUMN IF NOT EXISTS agent_run_id INTEGER",
	},
	{
		Version:       "20260931_llm_usage_calls",
		Name:          "Count provider round-trips on metered LLM usage rows",
		CheckSQLite:   sqliteColumnCheck("llm_usage", "calls"),
		CheckPostgres: pgColumnCheck("llm_usage", "calls"),
		SQLite:        "ALTER TABLE llm_usage ADD COLUMN calls INTEGER NOT NULL DEFAULT 1",
		Postgres:      "ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS calls INTEGER NOT NULL DEFAULT 1",
	},
	{
		Version:         "20261012_transactional_email_copy",
		Name:            "Align transactional email copy with real expiries and reply behavior",
		CheckSQLiteFn:   checkTransactionalEmailCopyMigration,
		CheckPostgresFn: checkTransactionalEmailCopyMigration,
		SQLite:          transactionalEmailCopyMigration,
		Postgres:        transactionalEmailCopyMigration,
	},
	{
		Version:         "20261013_portal_reply_markdown",
		Name:            "Render portal reply Markdown in the HTML email",
		CheckSQLiteFn:   checkPortalReplyMarkdownMigration,
		CheckPostgresFn: checkPortalReplyMarkdownMigration,
		SQLite:          portalReplyMarkdownMigration,
		Postgres:        portalReplyMarkdownMigration,
	},
	{
		Version:         "20261014_notification_digest_links",
		Name:            "Add clickable action links to notification digest emails",
		CheckSQLiteFn:   checkNotificationDigestLinksMigration,
		CheckPostgresFn: checkNotificationDigestLinksMigration,
		SQLite:          notificationDigestLinksMigration,
		Postgres:        notificationDigestLinksMigration,
	},
	{
		Version:       "20261121_notification_template_customized",
		Name:          "Track admin-customized email templates so localized defaults apply (WI-2034)",
		CheckSQLite:   sqliteColumnCheck("notification_templates", "is_customized"),
		CheckPostgres: pgColumnCheck("notification_templates", "is_customized"),
		SQLite: `
			ALTER TABLE notification_templates ADD COLUMN is_customized BOOLEAN NOT NULL DEFAULT FALSE;
			UPDATE notification_templates SET is_customized = TRUE WHERE updated_at > created_at;
		`,
		Postgres: `
			ALTER TABLE notification_templates ADD COLUMN IF NOT EXISTS is_customized BOOLEAN NOT NULL DEFAULT false;
			UPDATE notification_templates SET is_customized = true WHERE updated_at > created_at;
		`,
	},
	{
		Version:       "20261122_portal_customer_language",
		Name:          "Store portal customer language and timezone preferences (WI-2034)",
		CheckSQLite:   sqliteColumnCheck("portal_customers", "language"),
		CheckPostgres: pgColumnCheck("portal_customers", "language"),
		SQLite: `
			ALTER TABLE portal_customers ADD COLUMN language TEXT;
			ALTER TABLE portal_customers ADD COLUMN timezone TEXT;
		`,
		Postgres: `
			ALTER TABLE portal_customers ADD COLUMN IF NOT EXISTS language TEXT;
			ALTER TABLE portal_customers ADD COLUMN IF NOT EXISTS timezone TEXT;
		`,
	},
	{
		Version:       "20261123_notification_template_translations",
		Name:          "Store per-locale overrides for built-in email templates (WI-2034)",
		CheckSQLite:   sqliteTableCheck("notification_template_translations"),
		CheckPostgres: pgTableCheck("notification_template_translations"),
		SQLite: `
			CREATE TABLE notification_template_translations (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				template_id INTEGER NOT NULL,
				locale TEXT NOT NULL,
				subject TEXT,
				content TEXT,
				text_body TEXT,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(template_id, locale),
				FOREIGN KEY (template_id) REFERENCES notification_templates(id) ON DELETE CASCADE
			);
			CREATE INDEX idx_notification_template_translations_template ON notification_template_translations(template_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS notification_template_translations (
				id SERIAL PRIMARY KEY,
				template_id INTEGER NOT NULL,
				locale TEXT NOT NULL,
				subject TEXT,
				content TEXT,
				text_body TEXT,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(template_id, locale),
				FOREIGN KEY (template_id) REFERENCES notification_templates(id) ON DELETE CASCADE
			);
		`,
	},
	{
		Version:       "20261015_request_types_kind",
		Name:          "Add system intake kind to request types (WI-1644)",
		CheckSQLite:   sqliteColumnCheck("request_types", "kind"),
		CheckPostgres: pgColumnCheck("request_types", "kind"),
		SQLite:        `ALTER TABLE request_types ADD COLUMN kind TEXT NOT NULL DEFAULT ''`,
		Postgres:      `ALTER TABLE request_types ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT ''`,
	},
	{
		Version:       "20261016_email_outbox_reply_to",
		Name:          "Persist the monitored reply address on queued customer replies (WI-1644)",
		CheckSQLite:   sqliteColumnCheck("email_reply_outbox", "reply_to_email"),
		CheckPostgres: pgColumnCheck("email_reply_outbox", "reply_to_email"),
		SQLite: `
			ALTER TABLE email_reply_outbox ADD COLUMN reply_to_email TEXT NOT NULL DEFAULT '';
			ALTER TABLE email_reply_outbox ADD COLUMN reply_to_name TEXT NOT NULL DEFAULT '';
		`,
		Postgres: `
			ALTER TABLE email_reply_outbox ADD COLUMN IF NOT EXISTS reply_to_email TEXT NOT NULL DEFAULT '';
			ALTER TABLE email_reply_outbox ADD COLUMN IF NOT EXISTS reply_to_name TEXT NOT NULL DEFAULT '';
		`,
	},
	{
		Version:         "20261018_intake_split",
		Name:            "Split email intake routing out of mailbox channels (WI-1644)",
		CheckSQLite:     sqliteTableCheck("intakes"),
		CheckPostgres:   pgTableCheck("intakes"),
		CheckSQLiteFn:   checkIntakeSplitMigration,
		CheckPostgresFn: checkIntakeSplitMigration,
		SQLite:          "applyIntakeSplitMigration:v1",
		Postgres:        "applyIntakeSplitMigration:v1",
		ApplySQLite:     applyIntakeSplitMigration,
		ApplyPostgres:   applyIntakeSplitMigration,
	},
	{
		Version:         "20261026_intake_workspace_portal",
		Name:            "Route email intakes by workspace with an optional portal link (WI-1644)",
		CheckSQLiteFn:   checkIntakeWorkspacePortalMigration,
		CheckPostgresFn: checkIntakeWorkspacePortalMigration,
		SQLite:          "applyIntakeWorkspacePortalMigration:v1",
		Postgres:        "applyIntakeWorkspacePortalMigration:v1",
		ApplySQLite:     applyIntakeWorkspacePortalMigration,
		ApplyPostgres:   applyIntakeWorkspacePortalMigration,
	},
	{
		Version:       "20261027_intake_send_confirmation",
		Name:          "Send an optional submission receipt for an email intake (WI-1712)",
		CheckSQLite:   sqliteColumnCheck("intakes", "send_confirmation"),
		CheckPostgres: pgColumnCheck("intakes", "send_confirmation"),
		SQLite:        `ALTER TABLE intakes ADD COLUMN send_confirmation BOOLEAN NOT NULL DEFAULT false`,
		Postgres:      `ALTER TABLE intakes ADD COLUMN IF NOT EXISTS send_confirmation BOOLEAN NOT NULL DEFAULT false`,
	},
	{
		Version:       "20261019_email_tracking_completed_at",
		Name:          "Keep email dedup after an intake-created item is deleted (WI-1658)",
		CheckSQLite:   sqliteColumnCheck("email_message_tracking", "completed_at"),
		CheckPostgres: pgColumnCheck("email_message_tracking", "completed_at"),
		SQLite:        `ALTER TABLE email_message_tracking ADD COLUMN completed_at DATETIME`,
		Postgres:      `ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS completed_at TIMESTAMPTZ`,
	},
	{
		// WI-1658 added completed_at but left pre-existing tracking rows NULL.
		// When one of their tickets was deleted the FK nulled item_id while the
		// marker stayed NULL, so preclaimTracking reclaimed the row and recreated
		// the ticket. Stamp the tombstones the column should have had: any row
		// that still references an item/comment is definitely completed, and an
		// orphaned row older than an hour (well past the 5-minute stale-claim
		// window) that was never rate-limited is a deleted-ticket tombstone
		// rather than a live claim. Rate-limited rows stay untouched so operators
		// can requeue them, and recent orphans stay untouched so a genuine retry
		// can finish.
		Version:         "20261020_email_tracking_completed_backfill",
		Name:            "Backfill completed_at for email tracking rows that predate the tombstone (WI-1658)",
		CheckSQLiteFn:   checkEmailTrackingCompletedBackfill,
		CheckPostgresFn: checkEmailTrackingCompletedBackfill,
		SQLite: `UPDATE email_message_tracking
		SET completed_at = processed_at
		WHERE completed_at IS NULL
		  AND rate_limited_at IS NULL
		  AND (item_id IS NOT NULL
		       OR comment_id IS NOT NULL
		       OR processed_at < datetime('now', '-1 hour'))`,
		Postgres: `UPDATE email_message_tracking
		SET completed_at = processed_at
		WHERE completed_at IS NULL
		  AND rate_limited_at IS NULL
		  AND (item_id IS NOT NULL
		       OR comment_id IS NOT NULL
		       OR processed_at < NOW() - INTERVAL '1 hour')`,
	},
	{
		Version:       "20261021_collections_private",
		Name:          "Add opt-out privacy flag to collections",
		CheckSQLite:   sqliteColumnCheck("collections", "is_private"),
		CheckPostgres: pgColumnCheck("collections", "is_private"),
		SQLite:        `ALTER TABLE collections ADD COLUMN is_private BOOLEAN NOT NULL DEFAULT false`,
		Postgres:      `ALTER TABLE collections ADD COLUMN IF NOT EXISTS is_private BOOLEAN NOT NULL DEFAULT false`,
	},
	{
		Version: "20261022_request_types_workspace_pinned",
		Name:    "Cascade request-type workspaces with the workspace (WI-1695)",
		// A fresh schema already cascades; an upgraded database still nulls the
		// route when its workspace is deleted.
		CheckSQLite:   `SELECT COUNT(*) FROM pragma_foreign_key_list('request_types') WHERE "from"='workspace_id' AND on_delete='CASCADE'`,
		CheckPostgres: `SELECT COUNT(*) FROM pg_constraint WHERE conrelid='request_types'::regclass AND contype='f' AND confdeltype='c' AND pg_get_constraintdef(oid) LIKE '%workspace_id%'`,
		SQLite:        "applyRequestTypeWorkspacePinned:v2",
		Postgres:      "applyRequestTypeWorkspacePinned:v2",
		Superseded:    []string{"6e5f5a942b5d7465e3a07d67c7f3872bed659b2ac644106147693e7619072944"},
		ApplySQLite:   applyRequestTypeWorkspacePinned,
		ApplyPostgres: applyRequestTypeWorkspacePinned,
	},
	{
		Version:       "20261023_asset_reports_workspace_pinned",
		Name:          "Pin form-mode asset report workspaces and cascade them with the workspace (WI-1697)",
		CheckSQLite:   `SELECT COUNT(*) FROM pragma_foreign_key_list('asset_reports') WHERE "from"='workspace_id' AND on_delete='CASCADE'`,
		CheckPostgres: `SELECT COUNT(*) FROM pg_constraint WHERE conrelid='asset_reports'::regclass AND contype='f' AND confdeltype='c' AND pg_get_constraintdef(oid) LIKE '%workspace_id%'`,
		SQLite:        "applyAssetReportsWorkspacePinned:v1",
		Postgres:      "applyAssetReportsWorkspacePinned:v1",
		ApplySQLite:   applyAssetReportsWorkspacePinned,
		ApplyPostgres: applyAssetReportsWorkspacePinned,
	},
	{
		Version:       "20261024_attachments_internal_visibility",
		Name:          "Hide internal attachments from portal customers (WI-1700)",
		CheckSQLite:   sqliteColumnCheck("attachments", "is_internal"),
		CheckPostgres: pgColumnCheck("attachments", "is_internal"),
		SQLite:        `ALTER TABLE attachments ADD COLUMN is_internal BOOLEAN NOT NULL DEFAULT false;`,
		Postgres:      `ALTER TABLE attachments ADD COLUMN IF NOT EXISTS is_internal BOOLEAN NOT NULL DEFAULT false;`,
	},
	{
		Version:       "20261025_jira_import_job_leases",
		Name:          "Lease Jira import jobs so restarts recover interrupted runs (WI-1703)",
		CheckSQLite:   sqliteColumnCheck("jira_import_jobs", "lease_expires_at"),
		CheckPostgres: pgColumnCheck("jira_import_jobs", "lease_expires_at"),
		SQLite:        `ALTER TABLE jira_import_jobs ADD COLUMN lease_expires_at BIGINT;`,
		Postgres:      `ALTER TABLE jira_import_jobs ADD COLUMN IF NOT EXISTS lease_expires_at BIGINT;`,
	},
	{
		Version:       "20261028_jira_import_job_lease_token",
		Name:          "Fence Jira import workers with an ownership token (WI-1718)",
		CheckSQLite:   sqliteColumnCheck("jira_import_jobs", "lease_token"),
		CheckPostgres: pgColumnCheck("jira_import_jobs", "lease_token"),
		SQLite:        `ALTER TABLE jira_import_jobs ADD COLUMN lease_token TEXT;`,
		Postgres:      `ALTER TABLE jira_import_jobs ADD COLUMN IF NOT EXISTS lease_token TEXT;`,
	},
	{
		Version:       "20261029_mention_email_outbox",
		Name:          "Queue dedicated @mention emails that carry the message body (WI-1726)",
		CheckSQLite:   sqliteTableCheck("mention_email_outbox"),
		CheckPostgres: pgTableCheck("mention_email_outbox"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS mention_email_outbox (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				mention_id INTEGER NOT NULL,
				notification_id INTEGER,
				user_id INTEGER NOT NULL,
				workspace_id INTEGER NOT NULL,
				item_id INTEGER NOT NULL,
				to_email TEXT NOT NULL,
				to_name TEXT NOT NULL DEFAULT '',
				actor_name TEXT NOT NULL DEFAULT '',
				item_key TEXT NOT NULL DEFAULT '',
				item_title TEXT NOT NULL DEFAULT '',
				source_type TEXT NOT NULL DEFAULT '',
				content TEXT NOT NULL DEFAULT '',
				action_url TEXT NOT NULL DEFAULT '',
				attempt_count INTEGER NOT NULL DEFAULT 0,
				next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				lease_owner TEXT,
				last_error TEXT,
				delivered_at DATETIME,
				discarded_at DATETIME,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (mention_id) REFERENCES mentions(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_mention_email_outbox_pending
				ON mention_email_outbox(delivered_at, discarded_at, next_attempt_at);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_mention_email_outbox_mention
				ON mention_email_outbox(mention_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS mention_email_outbox (
				id SERIAL PRIMARY KEY,
				mention_id INTEGER NOT NULL,
				notification_id INTEGER,
				user_id INTEGER NOT NULL,
				workspace_id INTEGER NOT NULL,
				item_id INTEGER NOT NULL,
				to_email TEXT NOT NULL,
				to_name TEXT NOT NULL DEFAULT '',
				actor_name TEXT NOT NULL DEFAULT '',
				item_key TEXT NOT NULL DEFAULT '',
				item_title TEXT NOT NULL DEFAULT '',
				source_type TEXT NOT NULL DEFAULT '',
				content TEXT NOT NULL DEFAULT '',
				action_url TEXT NOT NULL DEFAULT '',
				attempt_count INTEGER NOT NULL DEFAULT 0,
				next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				lease_owner TEXT,
				last_error TEXT,
				delivered_at TIMESTAMPTZ,
				discarded_at TIMESTAMPTZ,
				created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (mention_id) REFERENCES mentions(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_mention_email_outbox_pending
				ON mention_email_outbox(delivered_at, discarded_at, next_attempt_at);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_mention_email_outbox_mention
				ON mention_email_outbox(mention_id);
		`,
	},
	{
		Version:       "20261030_customer_organisations_builtin_key",
		Name:          "Add stable builtin_key to customer organisations (no-customer placeholder)",
		CheckSQLite:   sqliteColumnCheck("customer_organisations", "builtin_key"),
		CheckPostgres: pgColumnCheck("customer_organisations", "builtin_key"),
		// Existing installs keep working without a customer: the placeholder row
		// absorbs projects and worklogs that would otherwise need a real one.
		// Fresh installs get the row from the default-data seed instead.
		SQLite: `
			ALTER TABLE customer_organisations ADD COLUMN builtin_key TEXT;
			CREATE UNIQUE INDEX IF NOT EXISTS uq_customer_organisations_builtin_key ON customer_organisations(builtin_key) WHERE builtin_key IS NOT NULL;
			INSERT INTO customer_organisations (builtin_key, name, description, active)
			SELECT 'no_customer', 'No customer', 'Placeholder for projects and worklogs without a customer', true
			WHERE NOT EXISTS (SELECT 1 FROM customer_organisations WHERE builtin_key = 'no_customer');
		`,
		Postgres: `
			ALTER TABLE customer_organisations ADD COLUMN IF NOT EXISTS builtin_key TEXT;
			CREATE UNIQUE INDEX IF NOT EXISTS uq_customer_organisations_builtin_key ON customer_organisations(builtin_key) WHERE builtin_key IS NOT NULL;
			INSERT INTO customer_organisations (builtin_key, name, description, active)
			SELECT 'no_customer', 'No customer', 'Placeholder for projects and worklogs without a customer', true
			WHERE NOT EXISTS (SELECT 1 FROM customer_organisations WHERE builtin_key = 'no_customer');
		`,
	},
	{
		Version:       "20261031_email_tracking_skipped_reason",
		Name:          "Record machine-generated inbound mail that was not turned into a ticket",
		CheckSQLite:   sqliteColumnCheck("email_message_tracking", "skipped_reason"),
		CheckPostgres: pgColumnCheck("email_message_tracking", "skipped_reason"),
		SQLite:        `ALTER TABLE email_message_tracking ADD COLUMN skipped_reason TEXT`,
		Postgres:      `ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS skipped_reason TEXT`,
	},
	{
		// Per-email lookups keyed on normalized addresses or item id scanned
		// whole tables at the target intake volume (WI-1767). Expression and
		// composite indexes keep intake, rate limiting, and reply threading on
		// an index search; the queries keep their LOWER(...) form so the
		// expression indexes apply.
		Version:       "20261101_email_lookup_indexes",
		Name:          "Index email intake and reply threading lookups (WI-1767)",
		CheckSQLite:   sqliteIndexCheck("idx_email_message_tracking_intake_sender_time"),
		CheckPostgres: pgIndexCheck("idx_email_message_tracking_intake_sender_time"),
		SQLite: `
			CREATE INDEX IF NOT EXISTS idx_portal_customers_email_lower ON portal_customers(LOWER(email));
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_intake_sender_time ON email_message_tracking(intake_id, LOWER(from_email), processed_at);
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_item_time ON email_message_tracking(item_id, processed_at);
		`,
		Postgres: `
			CREATE INDEX IF NOT EXISTS idx_portal_customers_email_lower ON portal_customers(LOWER(email));
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_intake_sender_time ON email_message_tracking(intake_id, LOWER(from_email), processed_at);
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_item_time ON email_message_tracking(item_id, processed_at);
		`,
	},
	{
		// The digest recipient scan groups by user and orders by the oldest
		// eligible notification. A partial index keeps suppressed and sent rows
		// out of the access path so it stays small as notifications accumulate
		// (WI-1768).
		Version:       "20261102_notification_digest_recipient_index",
		Name:          "Index the notification digest recipient scan (WI-1768)",
		CheckSQLite:   sqliteIndexCheck("idx_notifications_email_digest_pending"),
		CheckPostgres: pgIndexCheck("idx_notifications_email_digest_pending"),
		SQLite: `
			CREATE INDEX IF NOT EXISTS idx_notifications_email_digest_pending
				ON notifications(user_id, timestamp)
				WHERE sent_at IS NULL AND read = false AND email_delivery_state IN ('pending', 'failed');
		`,
		Postgres: `
			CREATE INDEX IF NOT EXISTS idx_notifications_email_digest_pending
				ON notifications(user_id, timestamp)
				WHERE sent_at IS NULL AND read = false AND email_delivery_state IN ('pending', 'failed');
		`,
	},
	{
		// Intake receipts move from an inline SMTP send to the durable reply
		// outbox (WI-1769). Receipts have no comment, so comment_id becomes
		// nullable and a kind discriminator plus a partial unique index keeps
		// one receipt per item. SQLite cannot drop NOT NULL in place.
		Version:       "20261103_email_confirmation_outbox",
		Name:          "Queue intake confirmation receipts in the durable reply outbox (WI-1769)",
		CheckSQLite:   sqliteColumnCheck("email_reply_outbox", "kind"),
		CheckPostgres: pgColumnCheck("email_reply_outbox", "kind"),
		Postgres: `
			ALTER TABLE email_reply_outbox ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'reply';
			ALTER TABLE email_reply_outbox ALTER COLUMN comment_id DROP NOT NULL;
			DROP INDEX IF EXISTS uq_email_reply_outbox_comment_recipient;
			CREATE UNIQUE INDEX IF NOT EXISTS uq_email_reply_outbox_comment_recipient
				ON email_reply_outbox(comment_id, to_email) WHERE comment_id IS NOT NULL;
			CREATE UNIQUE INDEX IF NOT EXISTS uq_email_reply_outbox_confirmation
				ON email_reply_outbox(item_id) WHERE kind = 'intake_confirmation';
		`,
		// The SQL field stays non-empty so the runner reaches ApplySQLite.
		SQLite:      "applySQLiteEmailReplyOutboxConfirmation:v1",
		ApplySQLite: applySQLiteEmailReplyOutboxConfirmation,
	},
	{
		// Priority-scoped targets are replaced by one goal per target, with
		// priority-specific durations expressed through the goal's QL query.
		// Collapse any multi-target goal to a single target (the fallback when
		// present, otherwise the lowest position) and drop the now-unused
		// columns.
		Version:       "20261104_sla_single_goal_target",
		Name:          "Collapse SLA goals to one target and drop priority/fallback columns",
		CheckSQLite:   "SELECT CASE WHEN (SELECT COUNT(*) FROM pragma_table_info('sla_goal_targets') WHERE name IN ('priority_id', 'is_fallback')) = 0 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='sla_goal_targets' AND column_name IN ('priority_id', 'is_fallback')) = 0 THEN 1 ELSE 0 END",
		SQLite: `
			DELETE FROM sla_goal_targets
			WHERE id IN (
				SELECT id FROM (
					SELECT id, ROW_NUMBER() OVER (PARTITION BY goal_id ORDER BY is_fallback DESC, position ASC, id ASC) AS rn
					FROM sla_goal_targets
				) ranked
				WHERE rn > 1
			);
			ALTER TABLE sla_goal_targets DROP COLUMN is_fallback;
			ALTER TABLE sla_goal_targets DROP COLUMN priority_id;
		`,
		Postgres: `
			DELETE FROM sla_goal_targets
			WHERE id IN (
				SELECT id FROM (
					SELECT id, ROW_NUMBER() OVER (PARTITION BY goal_id ORDER BY is_fallback DESC, position ASC, id ASC) AS rn
					FROM sla_goal_targets
				) ranked
				WHERE rn > 1
			);
			ALTER TABLE sla_goal_targets DROP COLUMN IF EXISTS is_fallback;
			ALTER TABLE sla_goal_targets DROP COLUMN IF EXISTS priority_id;
		`,
	},
	{
		Version:       "20261105_comment_reactions",
		Name:          "React to comments with a fixed set of emoji (core#298)",
		CheckSQLite:   sqliteTableCheck("comment_reactions"),
		CheckPostgres: pgTableCheck("comment_reactions"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS comment_reactions (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				comment_id INTEGER NOT NULL,
				user_id INTEGER NOT NULL,
				reaction TEXT NOT NULL,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (comment_id) REFERENCES comments(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
				UNIQUE(comment_id, user_id, reaction)
			);
			CREATE INDEX IF NOT EXISTS idx_comment_reactions_user_id ON comment_reactions(user_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS comment_reactions (
				id SERIAL PRIMARY KEY,
				comment_id INTEGER NOT NULL,
				user_id INTEGER NOT NULL,
				reaction TEXT NOT NULL,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (comment_id) REFERENCES comments(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
				UNIQUE(comment_id, user_id, reaction)
			);
			CREATE INDEX IF NOT EXISTS idx_comment_reactions_user_id ON comment_reactions(user_id);
		`,
	},
	{
		Version:       "20261106_collections_public_milestone_swimlanes",
		Name:          "Preconfigure milestone swimlanes on public collection boards",
		CheckSQLite:   sqliteColumnCheck("collections", "public_milestone_swimlanes"),
		CheckPostgres: pgColumnCheck("collections", "public_milestone_swimlanes"),
		SQLite:        "ALTER TABLE collections ADD COLUMN public_milestone_swimlanes BOOLEAN NOT NULL DEFAULT false",
		Postgres:      "ALTER TABLE collections ADD COLUMN IF NOT EXISTS public_milestone_swimlanes BOOLEAN NOT NULL DEFAULT false",
	},
	{
		Version:       "20261107_custom_widgets",
		Name:          "Store user-authored OpenUI dashboard widgets",
		CheckSQLite:   sqliteTableCheck("custom_widgets"),
		CheckPostgres: pgTableCheck("custom_widgets"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS custom_widgets (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_id INTEGER,
				owner_user_id INTEGER,
				name TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				program TEXT NOT NULL,
				lang_version TEXT NOT NULL DEFAULT '',
				library_version TEXT NOT NULL DEFAULT '',
				queries TEXT NOT NULL DEFAULT '{}',
				visibility TEXT NOT NULL DEFAULT 'private',
				created_by INTEGER NOT NULL,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (owner_user_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_custom_widgets_owner ON custom_widgets(owner_user_id);
			CREATE INDEX IF NOT EXISTS idx_custom_widgets_workspace ON custom_widgets(workspace_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS custom_widgets (
				id SERIAL PRIMARY KEY,
				workspace_id INTEGER REFERENCES workspaces(id) ON DELETE CASCADE,
				owner_user_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
				name TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				program TEXT NOT NULL,
				lang_version TEXT NOT NULL DEFAULT '',
				library_version TEXT NOT NULL DEFAULT '',
				queries TEXT NOT NULL DEFAULT '{}',
				visibility TEXT NOT NULL DEFAULT 'private',
				created_by INTEGER NOT NULL,
				created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
			);
			CREATE INDEX IF NOT EXISTS idx_custom_widgets_owner ON custom_widgets(owner_user_id);
			CREATE INDEX IF NOT EXISTS idx_custom_widgets_workspace ON custom_widgets(workspace_id);
		`,
	},
	{
		Version:       "20261108_jira_connection_soft_delete",
		Name:          "Retain Jira import connections referenced by history when removed",
		CheckSQLite:   sqliteColumnCheck("jira_import_connections", "deleted_at"),
		CheckPostgres: pgColumnCheck("jira_import_connections", "deleted_at"),
		SQLite:        `ALTER TABLE jira_import_connections ADD COLUMN deleted_at DATETIME;`,
		Postgres:      `ALTER TABLE jira_import_connections ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;`,
	},
	{
		Version:       "20261109_jira_import_job_hidden_at",
		Name:          "Let operators clear a Jira import from the history without deleting data",
		CheckSQLite:   sqliteColumnCheck("jira_import_jobs", "hidden_at"),
		CheckPostgres: pgColumnCheck("jira_import_jobs", "hidden_at"),
		SQLite:        `ALTER TABLE jira_import_jobs ADD COLUMN hidden_at DATETIME;`,
		Postgres:      `ALTER TABLE jira_import_jobs ADD COLUMN IF NOT EXISTS hidden_at TIMESTAMPTZ;`,
	},
	{
		Version:       "20261109_milestone_comments",
		Name:          "Markdown comments on milestones",
		CheckSQLite:   sqliteTableCheck("milestone_comments"),
		CheckPostgres: pgTableCheck("milestone_comments"),
		SQLite: `
			CREATE TABLE milestone_comments (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				milestone_id INTEGER NOT NULL,
				author_id INTEGER NOT NULL,
				content TEXT NOT NULL,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (milestone_id) REFERENCES milestones(id) ON DELETE CASCADE,
				FOREIGN KEY (author_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX idx_milestone_comments_milestone ON milestone_comments(milestone_id, created_at, id);
			CREATE INDEX idx_milestone_comments_author ON milestone_comments(author_id);
		`,
		Postgres: `
			CREATE TABLE milestone_comments (
				id SERIAL PRIMARY KEY,
				milestone_id INTEGER NOT NULL,
				author_id INTEGER NOT NULL,
				content TEXT NOT NULL,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (milestone_id) REFERENCES milestones(id) ON DELETE CASCADE,
				FOREIGN KEY (author_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_milestone_comments_milestone ON milestone_comments(milestone_id, created_at, id);
			CREATE INDEX IF NOT EXISTS idx_milestone_comments_author ON milestone_comments(author_id);
		`,
	},
	{
		Version:       "20261109_milestone_activity",
		Name:          "Milestone history and item milestone-change index for the milestone Activity tab",
		CheckSQLite:   sqliteTableCheck("milestone_history"),
		CheckPostgres: pgTableCheck("milestone_history"),
		SQLite: `
			CREATE TABLE milestone_history (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				milestone_id INTEGER NOT NULL,
				user_id INTEGER,
				field_name TEXT NOT NULL,
				old_value TEXT,
				new_value TEXT,
				changed_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (milestone_id) REFERENCES milestones(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE RESTRICT
			);
			CREATE INDEX idx_milestone_history_milestone ON milestone_history(milestone_id, changed_at, id);
			CREATE INDEX idx_milestone_history_user ON milestone_history(user_id);
			CREATE INDEX IF NOT EXISTS idx_item_history_milestones
				ON item_history(changed_at DESC, id DESC)
				WHERE field_name = 'milestones';
		`,
		Postgres: `
			CREATE TABLE milestone_history (
				id SERIAL PRIMARY KEY,
				milestone_id INTEGER NOT NULL,
				user_id INTEGER,
				field_name TEXT NOT NULL,
				old_value TEXT,
				new_value TEXT,
				changed_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (milestone_id) REFERENCES milestones(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE RESTRICT
			);
			CREATE INDEX IF NOT EXISTS idx_milestone_history_milestone ON milestone_history(milestone_id, changed_at, id);
			CREATE INDEX IF NOT EXISTS idx_milestone_history_user ON milestone_history(user_id);
			CREATE INDEX IF NOT EXISTS idx_item_history_milestones
				ON item_history(changed_at DESC, id DESC)
				WHERE field_name = 'milestones';
		`,
	},
	{
		Version:       "20261109_milestone_last_activity",
		Name:          "Store the time of each milestone's newest Activity entry",
		CheckSQLite:   sqliteColumnCheck("milestones", "last_activity_at"),
		CheckPostgres: pgColumnCheck("milestones", "last_activity_at"),
		SQLite:        `ALTER TABLE milestones ADD COLUMN last_activity_at DATETIME;`,
		Postgres:      `ALTER TABLE milestones ADD COLUMN IF NOT EXISTS last_activity_at TIMESTAMPTZ;`,
	},
	{
		Version:       "20261110_intake_import_existing_mail",
		Name:          "Let a new email intake start from new mail instead of importing the mailbox history (WI-1775)",
		CheckSQLite:   sqliteColumnCheck("intakes", "import_existing_mail"),
		CheckPostgres: pgColumnCheck("intakes", "import_existing_mail"),
		SQLite:        `ALTER TABLE intakes ADD COLUMN import_existing_mail BOOLEAN NOT NULL DEFAULT false`,
		Postgres:      `ALTER TABLE intakes ADD COLUMN IF NOT EXISTS import_existing_mail BOOLEAN NOT NULL DEFAULT false`,
	},
	{
		Version:       "20261111_queues_collection_scope",
		Name:          "Scope saved collection views by collection instead of workspace (WI-1870)",
		CheckSQLite:   sqliteIndexCheck("idx_queues_collection_scope"),
		CheckPostgres: pgIndexCheck("idx_queues_collection_scope"),
		// A collection scope is identified by collection_id alone; workspace_id
		// is NULL for a collection that spans multiple workspaces. SQLite cannot
		// drop NOT NULL in place, so ApplySQLite rebuilds the table. The SQLite
		// body must stay non-empty or the runner would stamp without applying.
		SQLite: "queues collection scope rebuild (applySQLiteQueuesCollectionScope)",
		Postgres: `
			ALTER TABLE queues ALTER COLUMN workspace_id DROP NOT NULL;
			CREATE INDEX IF NOT EXISTS idx_queues_collection_scope ON queues(collection_id, position);
		`,
		ApplySQLite: applySQLiteQueuesCollectionScope,
	},
	{
		Version:       "20261112_audit_logs_source",
		Name:          "Add audit_logs.source for system/SCIM/user attribution",
		CheckSQLite:   sqliteColumnCheck("audit_logs", "source"),
		CheckPostgres: pgColumnCheck("audit_logs", "source"),
		SQLite:        "ALTER TABLE audit_logs ADD COLUMN source TEXT NOT NULL DEFAULT ''",
		Postgres:      "ALTER TABLE audit_logs ADD COLUMN source TEXT NOT NULL DEFAULT ''",
	},
	{
		Version:       "20261113_item_due_reminders",
		Name:          "Record sent due-date reminders so dismissed reminders are not re-created",
		CheckSQLite:   sqliteTableCheck("item_due_reminders"),
		CheckPostgres: pgTableCheck("item_due_reminders"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS item_due_reminders (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				item_id INTEGER NOT NULL,
				user_id INTEGER NOT NULL,
				due_date TEXT NOT NULL,
				sent_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(item_id, user_id, due_date),
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_item_due_reminders_item ON item_due_reminders(item_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS item_due_reminders (
				id SERIAL PRIMARY KEY,
				item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
				user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
				due_date TEXT NOT NULL,
				sent_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(item_id, user_id, due_date)
			);
			CREATE INDEX IF NOT EXISTS idx_item_due_reminders_item ON item_due_reminders(item_id);
		`,
	},
	{
		Version:       "20261114_user_due_date_reminder_prefs",
		Name:          "Add per-user due-date reminder preferences",
		CheckSQLite:   "SELECT CASE WHEN (SELECT COUNT(*) FROM pragma_table_info('user_preferences') WHERE name IN ('due_date_reminders_enabled','due_date_reminder_days')) = 2 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='user_preferences' AND column_name IN ('due_date_reminders_enabled','due_date_reminder_days')) = 2 THEN 1 ELSE 0 END",
		SQLite: `
			ALTER TABLE user_preferences ADD COLUMN due_date_reminders_enabled BOOLEAN NOT NULL DEFAULT FALSE;
			ALTER TABLE user_preferences ADD COLUMN due_date_reminder_days INTEGER NOT NULL DEFAULT 3;
		`,
		Postgres: `
			ALTER TABLE user_preferences ADD COLUMN due_date_reminders_enabled BOOLEAN NOT NULL DEFAULT FALSE;
			ALTER TABLE user_preferences ADD COLUMN due_date_reminder_days INTEGER NOT NULL DEFAULT 3;
		`,
	},
	{
		Version: "20261115_remove_personal_labels",
		Name:    "Remove the unused personal labels feature",
		// Effect present when neither table exists, which is also true on fresh
		// installs (the tables are gone from the schema).
		CheckSQLite:   "SELECT CASE WHEN (SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('personal_labels','personal_item_labels')) = 0 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name IN ('personal_labels','personal_item_labels')) = 0 THEN 1 ELSE 0 END",
		SQLite: `
			DROP TABLE IF EXISTS personal_item_labels;
			DROP TABLE IF EXISTS personal_labels;
		`,
		Postgres: `
			DROP TABLE IF EXISTS personal_item_labels;
			DROP TABLE IF EXISTS personal_labels;
		`,
	},
	{
		Version: "20261116_item_search_prefix",
		Name:    "Index item title/description search with token-prefix FTS (WI-413)",
		// Ready only when the FTS table and all three sync triggers exist, so a
		// partially applied migration is retried rather than stamped.
		CheckSQLite: "SELECT CASE WHEN (SELECT COUNT(*) FROM sqlite_master WHERE name IN ('items_fts', 'items_fts_ai', 'items_fts_ad', 'items_fts_au')) = 4 THEN 1 ELSE 0 END",
		// Ready only for a valid index; an invalid one is a failed
		// CREATE INDEX CONCURRENTLY leftover and must be rebuilt.
		CheckPostgres: "SELECT CASE WHEN EXISTS (SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'idx_items_search' AND n.nspname = current_schema() AND i.indisvalid) THEN 1 ELSE 0 END",
		SQLite:        "applyItemSearchFTS:v1",
		Postgres:      "applyItemSearchIndexPostgres:v1",
		ApplySQLite:   applyItemSearchFTS,
		ApplyPostgres: applyItemSearchIndexPostgres,
	},
	{
		Version: "20261117_time_project_customer_backfill",
		Name:    "Backfill NULL time-project customers to the no-customer placeholder",
		// Effect present when no project lacks a customer. Projects written before
		// the no-customer placeholder existed can still carry NULL; the worklog
		// customer is now derived from the project, so the invariant must hold.
		CheckSQLite:   "SELECT CASE WHEN (SELECT COUNT(*) FROM time_projects WHERE customer_id IS NULL) = 0 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (SELECT COUNT(*) FROM time_projects WHERE customer_id IS NULL) = 0 THEN 1 ELSE 0 END",
		SQLite: `
			UPDATE time_projects
			SET customer_id = (SELECT id FROM customer_organisations WHERE builtin_key = 'no_customer')
			WHERE customer_id IS NULL;
		`,
		Postgres: `
			UPDATE time_projects
			SET customer_id = (SELECT id FROM customer_organisations WHERE builtin_key = 'no_customer')
			WHERE customer_id IS NULL;
		`,
	},
	{
		Version: "20261118_drop_time_worklog_customer",
		Name:    "Drop the denormalised customer reference from time worklogs",
		// Effect present when the column is gone. Worklogs derive their customer
		// from the project (customer -> project -> worklog), so deleting an
		// organisation can no longer cascade into worklog data.
		CheckSQLite:   "SELECT CASE WHEN (SELECT COUNT(*) FROM pragma_table_info('time_worklogs') WHERE name='customer_id') = 0 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='time_worklogs' AND column_name='customer_id') = 0 THEN 1 ELSE 0 END",
		// SQLite cannot drop a column used in a foreign key in place; the
		// ApplySQLite rebuild handles it. The SQL field is the checksum marker.
		SQLite:      "drop-time-worklog-customer:v1",
		ApplySQLite: dropTimeWorklogCustomerSQLite,
		Postgres: `
			ALTER TABLE time_worklogs DROP COLUMN IF EXISTS customer_id;
			DROP INDEX IF EXISTS idx_time_worklogs_customer_id;
		`,
	},
	{
		Version:       "20261119_workflow_transition_screen",
		Name:          "Attach a screen to a workflow transition",
		CheckSQLite:   sqliteColumnCheck("workflow_transitions", "screen_id"),
		CheckPostgres: pgColumnCheck("workflow_transitions", "screen_id"),
		// A transition has at most one screen, so the binding is a nullable FK on
		// the topology row. ON DELETE RESTRICT means an in-use screen cannot be
		// deleted and silently drop a gate; the admin unbinds instead.
		SQLite: `
			ALTER TABLE workflow_transitions ADD COLUMN screen_id INTEGER REFERENCES screens(id) ON DELETE RESTRICT;
			CREATE INDEX IF NOT EXISTS idx_workflow_transitions_screen_id ON workflow_transitions(screen_id);
		`,
		Postgres: `
			ALTER TABLE workflow_transitions ADD COLUMN IF NOT EXISTS screen_id INTEGER REFERENCES screens(id) ON DELETE RESTRICT;
			CREATE INDEX IF NOT EXISTS idx_workflow_transitions_screen_id ON workflow_transitions(screen_id);
		`,
	},
	{
		Version:         "20261120_customer_cfv_numeric_keys",
		Name:            "Key portal customer/organisation custom field values by field id",
		CheckSQLiteFn:   checkCustomerCFVNumericKeys,
		CheckPostgresFn: checkCustomerCFVNumericKeys,
		SQLite:          "applyCustomerCFVNumericKeys:v1",
		Postgres:        "applyCustomerCFVNumericKeys:v1",
		ApplySQLite:     applyCustomerCFVNumericKeys,
		ApplyPostgres:   applyCustomerCFVNumericKeys,
	},
	{
		Version:       "20261120_integration_oauth_pkce_refresh",
		Name:          "Add PKCE and refresh-token support to the integration OAuth framework",
		CheckSQLite:   sqliteColumnCheck("integration_oauth_state", "code_verifier"),
		CheckPostgres: pgColumnCheck("integration_oauth_state", "code_verifier"),
		// Public-client providers (Docmost) need a PKCE verifier on the state row
		// and refresh/expiry on the per-user token. Existing confidential-client
		// providers (Notion, Todoist) leave the new token columns NULL.
		SQLite: `
			ALTER TABLE integration_oauth_state ADD COLUMN code_verifier TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN encrypted_refresh_token TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN expires_at DATETIME;
			ALTER TABLE user_integration_tokens ADD COLUMN scopes TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN refresh_lock_until DATETIME;
			ALTER TABLE user_integration_tokens ADD COLUMN refresh_claim_owner TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN auth_method TEXT NOT NULL DEFAULT 'oauth';
			ALTER TABLE user_integration_tokens ADD COLUMN invalidated_at DATETIME;
		`,
		Postgres: `
			ALTER TABLE integration_oauth_state ADD COLUMN IF NOT EXISTS code_verifier TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN IF NOT EXISTS encrypted_refresh_token TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
			ALTER TABLE user_integration_tokens ADD COLUMN IF NOT EXISTS scopes TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN IF NOT EXISTS refresh_lock_until TIMESTAMPTZ;
			ALTER TABLE user_integration_tokens ADD COLUMN IF NOT EXISTS refresh_claim_owner TEXT;
			ALTER TABLE user_integration_tokens ADD COLUMN IF NOT EXISTS auth_method TEXT NOT NULL DEFAULT 'oauth';
			ALTER TABLE user_integration_tokens ADD COLUMN IF NOT EXISTS invalidated_at TIMESTAMPTZ;
		`,
	},
	{
		Version:       "20261121_item_due_reminders_delivered",
		Name:          "Track whether a due-date reminder was delivered so skipped candidates can be retried",
		CheckSQLite:   sqliteColumnCheck("item_due_reminders", "delivered"),
		CheckPostgres: pgColumnCheck("item_due_reminders", "delivered"),
		// Existing rows predate the distinction and are treated as delivered so
		// the sweep keeps its previous behavior. New skipped rows carry
		// delivered=false and are retried after the retry backoff.
		SQLite: `
			ALTER TABLE item_due_reminders ADD COLUMN delivered BOOLEAN NOT NULL DEFAULT TRUE;
		`,
		Postgres: `
			ALTER TABLE item_due_reminders ADD COLUMN IF NOT EXISTS delivered BOOLEAN NOT NULL DEFAULT TRUE;
		`,
	},
	{
		Version:       "20261121_theme_branding",
		Name:          "Add full-logo and brand layout columns to themes",
		CheckSQLite:   sqliteColumnCheck("themes", "brand_layout"),
		CheckPostgres: pgColumnCheck("themes", "brand_layout"),
		SQLite: `
			ALTER TABLE themes ADD COLUMN logo_full_url TEXT;
			ALTER TABLE themes ADD COLUMN logo_full_url_dark TEXT;
			ALTER TABLE themes ADD COLUMN brand_layout TEXT NOT NULL DEFAULT 'mark_text';
		`,
		Postgres: `
			ALTER TABLE themes ADD COLUMN IF NOT EXISTS logo_full_url TEXT;
			ALTER TABLE themes ADD COLUMN IF NOT EXISTS logo_full_url_dark TEXT;
			ALTER TABLE themes ADD COLUMN IF NOT EXISTS brand_layout TEXT NOT NULL DEFAULT 'mark_text';
		`,
	},
	{
		Version:       "20261122_plane_import_mappings",
		Name:          "External-id map for the Plane importer (idempotent re-runs, provenance)",
		CheckSQLite:   `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='plane_import_mappings'`,
		CheckPostgres: `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='plane_import_mappings'`,
		SQLite: `
CREATE TABLE IF NOT EXISTS plane_import_mappings (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	entity_type TEXT NOT NULL,
	external_id TEXT NOT NULL,
	windshift_id INTEGER NOT NULL,
	metadata_json TEXT,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE(workspace_id, entity_type, external_id)
);
CREATE INDEX IF NOT EXISTS idx_plane_import_mappings_windshift ON plane_import_mappings(workspace_id, entity_type, windshift_id);`,
		Postgres: `
CREATE TABLE IF NOT EXISTS plane_import_mappings (
	id SERIAL PRIMARY KEY,
	workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	entity_type TEXT NOT NULL,
	external_id TEXT NOT NULL,
	windshift_id INTEGER NOT NULL,
	metadata_json TEXT,
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE(workspace_id, entity_type, external_id)
);
CREATE INDEX IF NOT EXISTS idx_plane_import_mappings_windshift ON plane_import_mappings(workspace_id, entity_type, windshift_id);`,
	},
	{
		Version:       "20261113_sso_github_organization",
		Name:          "Add optional GitHub login organization restriction",
		CheckSQLite:   sqliteColumnCheck("sso_providers", "github_organization"),
		CheckPostgres: pgColumnCheck("sso_providers", "github_organization"),
		SQLite:        "ALTER TABLE sso_providers ADD COLUMN github_organization TEXT NOT NULL DEFAULT ''",
		Postgres:      "ALTER TABLE sso_providers ADD COLUMN github_organization TEXT NOT NULL DEFAULT ''",
	},
	{
		Version:       "20261113_customer_resource_access",
		Name:          "Add customer-only identity providers and resource-scoped customer access",
		CheckSQLite:   sqliteColumnCheck("sso_providers", "account_type"),
		CheckPostgres: pgColumnCheck("sso_providers", "account_type"),
		SQLite:        customerAccessMigration,
		Postgres:      strings.ReplaceAll(customerAccessMigration, "DATETIME", "TIMESTAMPTZ"),
	},
	{
		Version: "20261123_action_definition_revisions",
		Name:    "Persist immutable action definition revisions and bind executions",
		CheckSQLite: `SELECT CASE WHEN
			EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='action_definition_revisions')
			AND EXISTS (SELECT 1 FROM pragma_table_info('actions') WHERE name='current_revision_id')
			AND EXISTS (SELECT 1 FROM pragma_table_info('action_execution_logs') WHERE name='definition_revision_id')
		THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN
			EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='action_definition_revisions')
			AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='actions' AND column_name='current_revision_id')
			AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='action_execution_logs' AND column_name='definition_revision_id')
		THEN 1 ELSE 0 END`,
		SQLite:        "applyActionDefinitionRevisionsSQLite:v1",
		Postgres:      "applyActionDefinitionRevisionsPostgres:v1",
		ApplySQLite:   applyActionDefinitionRevisions,
		ApplyPostgres: applyActionDefinitionRevisions,
	},
	{
		Version: "20261123_active_timer_nullable_project",
		Name:    "Allow a running timer without a project for seamless time tracking",
		// Effect present when project_id is nullable. SQLite cannot drop a NOT
		// NULL constraint in place, so ApplySQLite rebuilds the table; the SQL
		// field is the checksum marker.
		CheckSQLite:   `SELECT CASE WHEN (SELECT "notnull" FROM pragma_table_info('active_timers') WHERE name='project_id') = 0 THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN (SELECT is_nullable FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='active_timers' AND column_name='project_id') = 'YES' THEN 1 ELSE 0 END`,
		SQLite:        "active-timer-nullable-project:v1",
		ApplySQLite:   applySQLiteActiveTimerNullableProject,
		Postgres:      `ALTER TABLE active_timers ALTER COLUMN project_id DROP NOT NULL;`,
	},
	{
		Version:       "20261124_time_worklog_drafts",
		Name:          "Persist incomplete time entries as user-owned draft worklogs",
		CheckSQLite:   `SELECT CASE WHEN (SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('time_worklog_drafts','time_worklog_bookings')) = 2 THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name IN ('time_worklog_drafts','time_worklog_bookings')) = 2 THEN 1 ELSE 0 END`,
		SQLite:        timeWorklogDraftsMigrationSQLite,
		Postgres:      timeWorklogDraftsMigrationPostgres,
	},
	{
		Version:       "20261113_operator_usage",
		Name:          "Persist instance-wide operator budget reservations",
		CheckSQLite:   sqliteTableCheck("operator_usage"),
		CheckPostgres: pgTableCheck("operator_usage"),
		SQLite:        operatorUsageSchema,
		Postgres:      operatorUsageSchema,
	},
	{
		Version:       "20261125_session_remember_me",
		Name:          "Preserve the session lifetime choice through passkey authentication",
		CheckSQLite:   sqliteColumnCheck("user_sessions", "remember_me"),
		CheckPostgres: pgColumnCheck("user_sessions", "remember_me"),
		SQLite:        "ALTER TABLE user_sessions ADD COLUMN remember_me BOOLEAN NOT NULL DEFAULT false",
		Postgres:      "ALTER TABLE user_sessions ADD COLUMN IF NOT EXISTS remember_me BOOLEAN NOT NULL DEFAULT false",
	},
	{
		Version:       "20261126_board_publication_governance",
		Name:          "Separate external board publication and standalone availability with durable governance",
		CheckSQLite:   sqliteColumnCheck("collections", "sharing_revision"),
		CheckPostgres: pgColumnCheck("collections", "sharing_revision"),
		SQLite:        boardPublicationMigration,
		Postgres:      boardPublicationMigration,
	},
	{
		Version:       "20261126_board_portal_placements",
		Name:          "Add native portal board placements with independently narrower audiences",
		CheckSQLite:   `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'board_placements'`,
		CheckPostgres: `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'board_placements'`,
		SQLite:        boardPlacementSchema,
		Postgres:      boardPlacementSchema,
	},
	{
		Version:       "20261127_time_project_currency",
		Name:          "Allow a time project to bill in its own currency",
		CheckSQLite:   sqliteColumnCheck("time_projects", "currency"),
		CheckPostgres: pgColumnCheck("time_projects", "currency"),
		// Empty currency inherits the instance setting, matching the existing
		// single-currency behavior for projects that never set one.
		SQLite:   `ALTER TABLE time_projects ADD COLUMN currency TEXT NOT NULL DEFAULT ''`,
		Postgres: `ALTER TABLE time_projects ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT ''`,
	},
	{
		Version:       "20261127_domain_event_claimable_index",
		Name:          "Add a partial claimable-delivery index and align leased eligibility",
		CheckSQLite:   sqliteIndexCheck("idx_domain_event_deliveries_claimable"),
		CheckPostgres: pgIndexCheck("idx_domain_event_deliveries_claimable"),
		SQLite:        domainEventClaimableIndexMigration,
		Postgres:      domainEventClaimableIndexMigration,
	},
	{
		// Item lists and their total count always exclude merged duplicates.
		// Without the partial predicate the count scans the whole items table
		// (reading every description and JSON payload) and the ranked page
		// selection fetches the table row for every skipped offset entry.
		Version:       "20261128_items_active_list_indexes",
		Name:          "Index the active item list and workspace count",
		CheckSQLite:   sqliteIndexCheck("idx_items_workspace_id_active"),
		CheckPostgres: pgIndexCheck("idx_items_workspace_id_active"),
		SQLite: `
			CREATE INDEX IF NOT EXISTS idx_items_workspace_id_active ON items(workspace_id) WHERE merged_into_item_id IS NULL;
			CREATE INDEX IF NOT EXISTS idx_items_workspace_frac_index_active ON items(workspace_id, frac_index) WHERE merged_into_item_id IS NULL;
		`,
		Postgres: `
			CREATE INDEX IF NOT EXISTS idx_items_workspace_id_active ON items(workspace_id) WHERE merged_into_item_id IS NULL;
			CREATE INDEX IF NOT EXISTS idx_items_workspace_frac_index_active ON items(workspace_id, frac_index) WHERE merged_into_item_id IS NULL;
		`,
	},
	{
		// The board's Bubble Mode sorts by the null-safe recency expression,
		// which the narrower (workspace_id, last_active_at) index cannot supply:
		// both engines fall back to a workspace scan plus a temporary sort. The
		// partial expression index matches the exact ORDER BY, so page selection
		// becomes an ordered index search, and it replaces the index it supersedes.
		Version:       "20261129_items_workspace_activity_index",
		Name:          "Index the active item list by workspace recency",
		CheckSQLite:   sqliteIndexCheck("idx_items_workspace_activity_active"),
		CheckPostgres: pgIndexCheck("idx_items_workspace_activity_active"),
		SQLite: `
			DROP INDEX IF EXISTS idx_items_workspace_last_active;
			CREATE INDEX IF NOT EXISTS idx_items_workspace_activity_active ON items(workspace_id, COALESCE(last_active_at, updated_at, created_at), id) WHERE merged_into_item_id IS NULL;
		`,
		Postgres: `
			DROP INDEX IF EXISTS idx_items_workspace_last_active;
			CREATE INDEX IF NOT EXISTS idx_items_workspace_activity_active ON items(workspace_id, COALESCE(last_active_at, updated_at, created_at), id) WHERE merged_into_item_id IS NULL;
		`,
	},
	{
		// Long-form custom fields (multi-line and rich text) can render in the
		// item detail main column under the description instead of the
		// sidebar. Existing rows keep the sidebar, so no layout changes.
		Version:       "20261130_screen_field_placement",
		Name:          "Add main-column placement for screen fields",
		CheckSQLite:   sqliteColumnCheck("screen_fields", "placement"),
		CheckPostgres: pgColumnCheck("screen_fields", "placement"),
		SQLite:        `ALTER TABLE screen_fields ADD COLUMN placement TEXT NOT NULL DEFAULT 'sidebar'`,
		Postgres:      `ALTER TABLE screen_fields ADD COLUMN IF NOT EXISTS placement TEXT NOT NULL DEFAULT 'sidebar'`,
	},
	{
		// The (workspace_id, workspace_item_number) UNIQUE constraint already
		// backs a unique index on both engines, so the explicit indexes only
		// added a second B-tree (and, on SQLite, a third) for the same key.
		// The constraint predates the 0.8.5 checkpoint, so every supported
		// upgrade path keeps uniqueness through it and the two-column lookup
		// still resolves to the constraint-backed index.
		Version: "20261201_drop_redundant_item_key_indexes",
		Name:    "Drop item key indexes backed by the unique constraint",
		// Effect present when the explicit indexes are gone; the checks return
		// 1 on a fresh install so the runner stamps without dropping again.
		CheckSQLite: `SELECT CASE WHEN
			NOT EXISTS (SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_items_workspace_item_number')
			AND NOT EXISTS (SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_items_workspace_item_number_unique')
		THEN 1 ELSE 0 END`,
		CheckPostgres: "SELECT CASE WHEN (SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind='i' AND c.relname='idx_items_workspace_item_number' AND n.nspname=current_schema()) = 0 THEN 1 ELSE 0 END",
		SQLite: `
			DROP INDEX IF EXISTS idx_items_workspace_item_number;
			DROP INDEX IF EXISTS idx_items_workspace_item_number_unique;
		`,
		Postgres: `DROP INDEX IF EXISTS idx_items_workspace_item_number`,
	},
	{
		// Every index below is an explicit lookup index whose exact key,
		// ordering, collation and predicate are already covered by a UNIQUE
		// constraint (or, for collections.public_slug, a table-level UNIQUE)
		// that backs its own index. The explicit copy only adds a second B-tree
		// that every insert, update and delete has to maintain, so drop it and
		// let the constraint-backed index serve the same reads.
		//
		// The strict left-prefix overlaps from the findings are intentionally
		// left alone: the shorter index can be smaller or provide a useful
		// tie-break order, and the report marks them for workload review rather
		// than confirmed waste.
		//
		// Two explicit unique indexes are cleaned up only on fresh installs, not
		// on upgrade. Databases upgraded from the pre-0.8.5 layouts have a
		// two-column UNIQUE(configuration_set_id, notification_setting_id) on
		// configuration_set_notification_settings and a plain public_slug column
		// on collections; there the named single-column index and
		// idx_collections_public_slug are the only uniqueness guarantees, so the
		// migration must leave them in place.
		Version: "20261202_drop_unique_covered_indexes",
		Name:    "Drop lookup indexes already covered by a unique constraint",
		CheckSQLite: `SELECT CASE WHEN (
			SELECT COUNT(*) FROM sqlite_master
			WHERE type='index' AND name IN (
				'idx_api_tokens_token_hash', 'idx_asset_management_sets_name', 'idx_asset_permissions_key',
				'idx_asset_roles_name', 'idx_calendar_feed_tokens_token',
				'idx_calendar_feed_tokens_user_id', 'idx_cli_auth_codes_code',
				'idx_collection_categories_name', 'idx_config_set_notification_settings_config_set',
				'idx_contact_roles_name', 'idx_email_channel_state_channel_id',
				'idx_email_oauth_state_state', 'idx_email_providers_slug', 'idx_hierarchy_levels_level',
				'idx_integration_oauth_state_state', 'idx_integration_providers_slug',
				'idx_issue_sync_configs_repo', 'idx_jira_mappings_lookup', 'idx_native_auth_codes_code',
				'idx_oauth_authorization_codes_code', 'idx_oauth_clients_client_id',
				'idx_oauth_refresh_tokens_token_hash', 'idx_permissions_key', 'idx_plugin_registry_name',
				'idx_portal_magic_links_token', 'idx_portal_sessions_token', 'idx_portal_customers_email',
				'idx_recurrence_instances_item', 'idx_recurrence_instances_rule_date',
				'idx_recurrence_rules_template', 'idx_scm_oauth_state_state', 'idx_scm_providers_slug',
				'idx_sla_goal_targets_goal', 'idx_sla_goals_metric', 'idx_sla_metric_conditions_metric',
				'idx_sso_providers_slug', 'idx_sso_state_tokens_state', 'idx_system_settings_key',
				'idx_todoist_task_links_item', 'idx_user_external_accounts_provider',
				'idx_user_invitations_token', 'idx_user_preferences_user_id', 'idx_user_sessions_token',
				'idx_users_email', 'idx_users_username', 'idx_workspace_configuration_sets_workspace_id',
				'idx_workspace_roles_name'
			)
		) = 0 THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN (
			SELECT COUNT(*) FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind = 'i' AND n.nspname = current_schema()
			  AND c.relname IN (
				'idx_api_tokens_token_hash', 'idx_asset_management_sets_name', 'idx_asset_permissions_key',
				'idx_asset_roles_name', 'idx_calendar_feed_tokens_token',
				'idx_calendar_feed_tokens_user_id', 'idx_cli_auth_codes_code',
				'idx_collection_categories_name', 'idx_config_set_notification_settings_config_set',
				'idx_contact_roles_name', 'idx_email_channel_state_channel_id',
				'idx_email_oauth_state_state', 'idx_email_providers_slug', 'idx_hierarchy_levels_level',
				'idx_integration_oauth_state_state', 'idx_integration_providers_slug',
				'idx_issue_sync_configs_repo', 'idx_jira_mappings_lookup', 'idx_native_auth_codes_code',
				'idx_oauth_authorization_codes_code', 'idx_oauth_clients_client_id',
				'idx_oauth_refresh_tokens_token_hash', 'idx_permissions_key', 'idx_plugin_registry_name',
				'idx_portal_magic_links_token', 'idx_portal_sessions_token', 'idx_portal_customers_email',
				'idx_recurrence_instances_item', 'idx_recurrence_instances_rule_date',
				'idx_recurrence_rules_template', 'idx_scm_oauth_state_state', 'idx_scm_providers_slug',
				'idx_sla_goal_targets_goal', 'idx_sla_goals_metric', 'idx_sla_metric_conditions_metric',
				'idx_sso_providers_slug', 'idx_sso_state_tokens_state', 'idx_system_settings_key',
				'idx_teams_name', 'idx_todoist_task_links_item', 'idx_user_external_accounts_provider',
				'idx_user_invitations_token', 'idx_user_preferences_user_id', 'idx_user_sessions_token',
				'idx_users_email', 'idx_users_username', 'idx_workspace_configuration_sets_workspace_id',
				'idx_workspace_roles_name'
			)
		) = 0 THEN 1 ELSE 0 END`,
		SQLite: `
			DROP INDEX IF EXISTS idx_api_tokens_token_hash;
			DROP INDEX IF EXISTS idx_asset_management_sets_name;
			DROP INDEX IF EXISTS idx_asset_permissions_key;
			DROP INDEX IF EXISTS idx_asset_roles_name;
			DROP INDEX IF EXISTS idx_calendar_feed_tokens_token;
			DROP INDEX IF EXISTS idx_calendar_feed_tokens_user_id;
			DROP INDEX IF EXISTS idx_cli_auth_codes_code;
			DROP INDEX IF EXISTS idx_collection_categories_name;
			DROP INDEX IF EXISTS idx_config_set_notification_settings_config_set;
			DROP INDEX IF EXISTS idx_contact_roles_name;
			DROP INDEX IF EXISTS idx_email_channel_state_channel_id;
			DROP INDEX IF EXISTS idx_email_oauth_state_state;
			DROP INDEX IF EXISTS idx_email_providers_slug;
			DROP INDEX IF EXISTS idx_hierarchy_levels_level;
			DROP INDEX IF EXISTS idx_integration_oauth_state_state;
			DROP INDEX IF EXISTS idx_integration_providers_slug;
			DROP INDEX IF EXISTS idx_issue_sync_configs_repo;
			DROP INDEX IF EXISTS idx_jira_mappings_lookup;
			DROP INDEX IF EXISTS idx_native_auth_codes_code;
			DROP INDEX IF EXISTS idx_oauth_authorization_codes_code;
			DROP INDEX IF EXISTS idx_oauth_clients_client_id;
			DROP INDEX IF EXISTS idx_oauth_refresh_tokens_token_hash;
			DROP INDEX IF EXISTS idx_permissions_key;
			DROP INDEX IF EXISTS idx_plugin_registry_name;
			DROP INDEX IF EXISTS idx_portal_magic_links_token;
			DROP INDEX IF EXISTS idx_portal_sessions_token;
			DROP INDEX IF EXISTS idx_portal_customers_email;
			DROP INDEX IF EXISTS idx_recurrence_instances_item;
			DROP INDEX IF EXISTS idx_recurrence_instances_rule_date;
			DROP INDEX IF EXISTS idx_recurrence_rules_template;
			DROP INDEX IF EXISTS idx_scm_oauth_state_state;
			DROP INDEX IF EXISTS idx_scm_providers_slug;
			DROP INDEX IF EXISTS idx_sla_goal_targets_goal;
			DROP INDEX IF EXISTS idx_sla_goals_metric;
			DROP INDEX IF EXISTS idx_sla_metric_conditions_metric;
			DROP INDEX IF EXISTS idx_sso_providers_slug;
			DROP INDEX IF EXISTS idx_sso_state_tokens_state;
			DROP INDEX IF EXISTS idx_system_settings_key;
			DROP INDEX IF EXISTS idx_todoist_task_links_item;
			DROP INDEX IF EXISTS idx_user_external_accounts_provider;
			DROP INDEX IF EXISTS idx_user_invitations_token;
			DROP INDEX IF EXISTS idx_user_preferences_user_id;
			DROP INDEX IF EXISTS idx_user_sessions_token;
			DROP INDEX IF EXISTS idx_users_email;
			DROP INDEX IF EXISTS idx_users_username;
			DROP INDEX IF EXISTS idx_workspace_configuration_sets_workspace_id;
			DROP INDEX IF EXISTS idx_workspace_roles_name;
		`,
		Postgres: `
DO $$
DECLARE
	idx text;
BEGIN
	FOREACH idx IN ARRAY ARRAY[
				'idx_api_tokens_token_hash', 'idx_asset_management_sets_name', 'idx_asset_permissions_key',
				'idx_asset_roles_name', 'idx_calendar_feed_tokens_token',
				'idx_calendar_feed_tokens_user_id', 'idx_cli_auth_codes_code',
				'idx_collection_categories_name', 'idx_config_set_notification_settings_config_set',
				'idx_contact_roles_name', 'idx_email_channel_state_channel_id',
				'idx_email_oauth_state_state', 'idx_email_providers_slug', 'idx_hierarchy_levels_level',
				'idx_integration_oauth_state_state', 'idx_integration_providers_slug',
				'idx_issue_sync_configs_repo', 'idx_jira_mappings_lookup', 'idx_native_auth_codes_code',
				'idx_oauth_authorization_codes_code', 'idx_oauth_clients_client_id',
				'idx_oauth_refresh_tokens_token_hash', 'idx_permissions_key', 'idx_plugin_registry_name',
				'idx_portal_magic_links_token', 'idx_portal_sessions_token', 'idx_portal_customers_email',
				'idx_recurrence_instances_item', 'idx_recurrence_instances_rule_date',
				'idx_recurrence_rules_template', 'idx_scm_oauth_state_state', 'idx_scm_providers_slug',
				'idx_sla_goal_targets_goal', 'idx_sla_goals_metric', 'idx_sla_metric_conditions_metric',
				'idx_sso_providers_slug', 'idx_sso_state_tokens_state', 'idx_system_settings_key',
				'idx_teams_name', 'idx_todoist_task_links_item', 'idx_user_external_accounts_provider',
				'idx_user_invitations_token', 'idx_user_preferences_user_id', 'idx_user_sessions_token',
				'idx_users_email', 'idx_users_username', 'idx_workspace_configuration_sets_workspace_id',
				'idx_workspace_roles_name'
	] LOOP
		-- Scope the drop to the schema the check inspected so a
		-- same-named index on an earlier search_path entry cannot be
		-- removed.
		EXECUTE format('DROP INDEX IF EXISTS %I.%I', current_schema(), idx);
	END LOOP;
END $$;
		`,
	},
	{
		// A priority catalog must have at most one default. The partial unique
		// index makes that a database invariant instead of a per-transaction
		// convention, so two concurrent saves cannot both win. Existing
		// duplicates from before the index are collapsed to the lowest id.
		Version: "20261203_priorities_single_default",
		Name:    "Enforce a single default priority",
		CheckSQLite: `SELECT CASE WHEN EXISTS (
			SELECT 1 FROM sqlite_master WHERE type='index' AND name='uq_priorities_single_default'
		) THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN (SELECT COUNT(*) FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind = 'i' AND c.relname = 'uq_priorities_single_default' AND n.nspname = current_schema()) > 0
			THEN 1 ELSE 0 END`,
		SQLite: `
			UPDATE priorities SET is_default = false
			WHERE is_default = true
			  AND id <> (SELECT id FROM priorities WHERE is_default = true ORDER BY id LIMIT 1);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_priorities_single_default ON priorities(is_default) WHERE is_default = true;
		`,
		Postgres: `
			UPDATE priorities SET is_default = false
			WHERE is_default = true
			  AND id <> (SELECT id FROM priorities WHERE is_default = true ORDER BY id LIMIT 1);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_priorities_single_default ON priorities(is_default) WHERE is_default = true;
		`,
	},
	{
		// WI-2362: inbound mail authenticated its From address only through the
		// attacker-controlled header. sender_auth records the SPF/DKIM/DMARC
		// outcome on each tracking row, and intakes.sender_authentication lets an
		// operator relax the default strict policy per intake. Empty
		// sender_authentication means strict, so existing intakes need no backfill;
		// operators whose provider does not add authentication headers must set it
		// to 'off' explicitly.
		Version: "20261204_email_sender_authentication",
		Name:    "Record inbound sender authentication and per-intake policy (WI-2362)",
		CheckSQLite: "SELECT CASE WHEN (" + sqliteColumnCheck("email_message_tracking", "sender_auth") +
			") > 0 AND (" + sqliteColumnCheck("intakes", "sender_authentication") + ") > 0 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (" + pgColumnCheck("email_message_tracking", "sender_auth") +
			") > 0 AND (" + pgColumnCheck("intakes", "sender_authentication") + ") > 0 THEN 1 ELSE 0 END",
		SQLite: `
			ALTER TABLE email_message_tracking ADD COLUMN sender_auth TEXT;
			ALTER TABLE intakes ADD COLUMN sender_authentication TEXT NOT NULL DEFAULT '';
		`,
		Postgres: `
			ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS sender_auth TEXT;
			ALTER TABLE intakes ADD COLUMN IF NOT EXISTS sender_authentication TEXT NOT NULL DEFAULT '';
		`,
	},
	{
		// WI-2365: only a recipient-bound outbound Message-ID may authorize an
		// email reply. key_generation marks rows issued under that scheme (>= 1);
		// pre-upgrade rows default to 0 and never authorize. The marker lives on
		// the tracking row too so it survives outbox pruning. contact_email/
		// contact_name keep an unverified inbound sender off the customer's
		// portal identity until a reply key proves control of the address.
		Version: "20261205_email_reply_keys",
		Name:    "Recipient-bound reply keys and unverified email contacts (WI-2365)",
		CheckSQLite: "SELECT CASE WHEN (" + sqliteColumnCheck("email_reply_outbox", "key_generation") +
			") > 0 AND (" + sqliteColumnCheck("email_message_tracking", "key_generation") +
			") > 0 AND (" + sqliteColumnCheck("items", "contact_email") +
			") > 0 AND (" + sqliteIndexCheck("idx_email_reply_outbox_message_id") + ") > 0 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (" + pgColumnCheck("email_reply_outbox", "key_generation") +
			") > 0 AND (" + pgColumnCheck("email_message_tracking", "key_generation") +
			") > 0 AND (" + pgColumnCheck("items", "contact_email") +
			") > 0 AND (" + pgIndexCheck("idx_email_reply_outbox_message_id") + ") > 0 THEN 1 ELSE 0 END",
		SQLite: `
			ALTER TABLE email_reply_outbox ADD COLUMN key_generation INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE email_message_tracking ADD COLUMN key_generation INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE items ADD COLUMN contact_email TEXT;
			ALTER TABLE items ADD COLUMN contact_name TEXT;
			CREATE INDEX IF NOT EXISTS idx_email_reply_outbox_message_id ON email_reply_outbox(message_id);
			CREATE INDEX IF NOT EXISTS idx_email_reply_outbox_item_created ON email_reply_outbox(item_id, created_at);
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_key_generation ON email_message_tracking(key_generation);
		`,
		Postgres: `
			ALTER TABLE email_reply_outbox ADD COLUMN IF NOT EXISTS key_generation INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS key_generation INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE items ADD COLUMN IF NOT EXISTS contact_email TEXT;
			ALTER TABLE items ADD COLUMN IF NOT EXISTS contact_name TEXT;
			CREATE INDEX IF NOT EXISTS idx_email_reply_outbox_message_id ON email_reply_outbox(message_id);
			CREATE INDEX IF NOT EXISTS idx_email_reply_outbox_item_created ON email_reply_outbox(item_id, created_at);
			CREATE INDEX IF NOT EXISTS idx_email_message_tracking_key_generation ON email_message_tracking(key_generation);
		`,
	},
	{
		// WI-2366: base_tables_postgres.sql declared these tables before their
		// owning domain files, so CREATE TABLE IF NOT EXISTS silently discarded
		// four cascading foreign keys and the stricter iteration_types shape on
		// PostgreSQL. Reconcile rows whose parents are gone, restore the keys,
		// and align iteration_types with the SQLite/Go definition.
		Version: "20261205_postgres_schema_authority",
		Name:    "Restore dropped PostgreSQL cascades and align iteration_types (WI-2366)",
		CheckPostgres: `SELECT CASE WHEN
			NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='iteration_types' AND column_name='duration_days')
			AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='iteration_types' AND column_name='color' AND is_nullable='NO' AND column_default IS NULL)
			AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='board_configurations'::regclass AND conname='board_configurations_workspace_id_fkey')
			AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='board_configurations'::regclass AND conname='board_configurations_collection_id_fkey')
			AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='test_folders'::regclass AND conname='test_folders_workspace_id_fkey')
			AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='test_labels'::regclass AND conname='test_labels_workspace_id_fkey')
		THEN 1 ELSE 0 END`,
		Postgres: `
			DELETE FROM board_configurations bc
			WHERE (bc.workspace_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.id = bc.workspace_id))
			   OR (bc.collection_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM collections c WHERE c.id = bc.collection_id));

			DELETE FROM test_folders tf
			WHERE NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.id = tf.workspace_id);

			DELETE FROM test_labels tl
			WHERE NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.id = tl.workspace_id);

			DO $$
			BEGIN
				IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='board_configurations'::regclass AND conname='board_configurations_workspace_id_fkey') THEN
					ALTER TABLE board_configurations ADD CONSTRAINT board_configurations_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE;
				END IF;
				IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='board_configurations'::regclass AND conname='board_configurations_collection_id_fkey') THEN
					ALTER TABLE board_configurations ADD CONSTRAINT board_configurations_collection_id_fkey FOREIGN KEY (collection_id) REFERENCES collections(id) ON DELETE CASCADE;
				END IF;
				IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='test_folders'::regclass AND conname='test_folders_workspace_id_fkey') THEN
					ALTER TABLE test_folders ADD CONSTRAINT test_folders_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE;
				END IF;
				IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='test_labels'::regclass AND conname='test_labels_workspace_id_fkey') THEN
					ALTER TABLE test_labels ADD CONSTRAINT test_labels_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE;
				END IF;
			END $$;

			UPDATE iteration_types SET color = '#6b7280' WHERE color IS NULL;
			ALTER TABLE iteration_types ALTER COLUMN color SET NOT NULL;
			-- The old base_tables stub defaulted color; the fresh schema requires an
			-- explicit value, so drop it to keep both paths identical.
			ALTER TABLE iteration_types ALTER COLUMN color DROP DEFAULT;
			ALTER TABLE iteration_types DROP COLUMN IF EXISTS duration_days;
		`,
	},
	{
		// WI-2366: SQLite declared workspace_agent_bindings.created_by_user_id
		// NOT NULL while its foreign key was ON DELETE SET NULL, so deleting a
		// distinct creator failed on SQLite but succeeded (leaving NULL) on
		// PostgreSQL. The creator is a soft audit ref, matching
		// workspace_agent_skills and runner_registration_tokens: the binding
		// survives and the reference becomes NULL. SQLite cannot drop NOT NULL
		// in place, so ApplySQLite rebuilds the table.
		Version:       "20261206_agent_binding_creator_nullable",
		Name:          "Let an agent binding outlive its creator on SQLite (WI-2366)",
		CheckSQLite:   `SELECT CASE WHEN (SELECT "notnull" FROM pragma_table_info('workspace_agent_bindings') WHERE name='created_by_user_id') = 0 THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN (SELECT is_nullable FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='workspace_agent_bindings' AND column_name='created_by_user_id') = 'YES' THEN 1 ELSE 0 END`,
		SQLite:        "agent-binding-creator-nullable:v1",
		ApplySQLite:   applySQLiteBindingCreatorNullable,
		Postgres:      `ALTER TABLE workspace_agent_bindings ALTER COLUMN created_by_user_id DROP NOT NULL;`,
	},
	{
		// WI-2365 review: the legacy (generation 0) fallback must stay closed on a
		// ticket that has issued a recipient-bound key, even after the outbox row
		// is pruned. Outbox rows are deleted 90 days after delivery, so a guard
		// that only looks there reopens the legacy path once the last key is
		// pruned. This per-item marker is never pruned.
		Version: "20261206_email_reply_key_marker",
		Name:    "Record that a ticket issued a recipient-bound reply key (WI-2365)",
		CheckSQLite: "SELECT CASE WHEN (" + sqliteColumnCheck("items", "reply_key_issued_at") +
			") > 0 THEN 1 ELSE 0 END",
		CheckPostgres: "SELECT CASE WHEN (" + pgColumnCheck("items", "reply_key_issued_at") +
			") > 0 THEN 1 ELSE 0 END",
		SQLite: `
			ALTER TABLE items ADD COLUMN reply_key_issued_at DATETIME;
		`,
		Postgres: `
			ALTER TABLE items ADD COLUMN IF NOT EXISTS reply_key_issued_at TIMESTAMPTZ;
		`,
	},
	{
		// WI-2366: a board configuration belongs to exactly one workspace or
		// collection, but neither engine enforced that, so an ownerless row or
		// two rows for one owner made the single-row owner lookup
		// nondeterministic. Merge duplicates by moving their columns onto the
		// surviving configuration, drop unreachable ownerless rows, then add the
		// exactly-one-owner check and one unique key per owner.
		Version:       "20261207_board_configuration_ownership",
		Name:          "Enforce one owner and one configuration per board owner (WI-2366)",
		CheckSQLite:   `SELECT CASE WHEN (SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('uq_board_configurations_workspace','uq_board_configurations_collection')) = 2 THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN (SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind='i' AND c.relname IN ('uq_board_configurations_workspace','uq_board_configurations_collection') AND n.nspname=current_schema()) = 2 THEN 1 ELSE 0 END`,
		SQLite:        "board-configuration-ownership:v1",
		ApplySQLite:   applySQLiteBoardConfigurationOwnership,
		Postgres:      boardConfigurationOwnershipPostgres,
	},
	{
		// WI-2366: item type membership lived in two places. The junction
		// configuration_set_item_types carries per-set workflow overrides and is
		// the intended source of truth; item_types.configuration_set_id was a
		// scalar mirror. Backfill the junction only for custom (non-built-in)
		// scalar-only rows: built-in membership is defined by the seed, which
		// deliberately leaves Initiative out of the simplified default set, so a
		// blind backfill would change that. Then drop the scalar and its index.
		Version:       "20261208_item_type_membership_authority",
		Name:          "Make configuration_set_item_types the item-type membership source (WI-2366)",
		CheckSQLite:   `SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM pragma_table_info('item_types') WHERE name='configuration_set_id') THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='item_types' AND column_name='configuration_set_id') THEN 1 ELSE 0 END`,
		SQLite: `
			INSERT INTO configuration_set_item_types (configuration_set_id, item_type_id)
			SELECT it.configuration_set_id, it.id
			FROM item_types it
			JOIN configuration_sets cs ON cs.id = it.configuration_set_id
			WHERE it.configuration_set_id IS NOT NULL
			  AND it.builtin_key IS NULL
			  AND NOT EXISTS (
				SELECT 1 FROM configuration_set_item_types csit WHERE csit.item_type_id = it.id
			  );
			DROP INDEX IF EXISTS idx_item_types_configuration_set_id;
			ALTER TABLE item_types DROP COLUMN configuration_set_id;
		`,
		Postgres: `
			INSERT INTO configuration_set_item_types (configuration_set_id, item_type_id)
			SELECT it.configuration_set_id, it.id
			FROM item_types it
			JOIN configuration_sets cs ON cs.id = it.configuration_set_id
			WHERE it.configuration_set_id IS NOT NULL
			  AND it.builtin_key IS NULL
			  AND NOT EXISTS (
				SELECT 1 FROM configuration_set_item_types csit WHERE csit.item_type_id = it.id
			  );
			DROP INDEX IF EXISTS idx_item_types_configuration_set_id;
			ALTER TABLE item_types DROP COLUMN configuration_set_id;
		`,
	},
	{
		// WI-2366: PostgreSQL declared both UNIQUE(configuration_set_id,
		// notification_setting_id) and a single-column unique index on
		// configuration_set_id. The single-column key is the upsert target and
		// already rejects everything the two-column rule does. Collapse duplicate
		// sets first (the two-column rule allowed them), then drop the constraint.
		Version: "20261209_notification_setting_unique",
		Name:    "Drop the redundant two-column notification-setting uniqueness (WI-2366)",
		CheckPostgres: `SELECT CASE WHEN
			EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind='i' AND c.relname='uq_config_set_notification_setting_one_per_set' AND n.nspname=current_schema())
			AND NOT EXISTS (
				SELECT 1 FROM pg_constraint c
				WHERE c.conrelid='configuration_set_notification_settings'::regclass AND c.contype='u'
				  AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum) = ARRAY['configuration_set_id','notification_setting_id']
			)
		THEN 1 ELSE 0 END`,
		Postgres: `
			DELETE FROM configuration_set_notification_settings
			WHERE id NOT IN (
				SELECT MIN(id) FROM configuration_set_notification_settings GROUP BY configuration_set_id
			);
			CREATE UNIQUE INDEX IF NOT EXISTS uq_config_set_notification_setting_one_per_set
				ON configuration_set_notification_settings(configuration_set_id);
			DO $$
			DECLARE cname text;
			BEGIN
				SELECT c.conname INTO cname
				FROM pg_constraint c
				WHERE c.conrelid='configuration_set_notification_settings'::regclass AND c.contype='u'
				  AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum) = ARRAY['configuration_set_id','notification_setting_id']
				LIMIT 1;
				IF cname IS NOT NULL THEN
					EXECUTE format('ALTER TABLE configuration_set_notification_settings DROP CONSTRAINT %I', cname);
				END IF;
			END $$;
		`,
	},
	{
		// ProcessPendingReplies filters on delivered_at, discarded_at and
		// next_attempt_at together. After the recipient-bound reply-key indexes
		// were added, SQLite stopped using the two-column pending index for that
		// query and scanned the table instead. Widening the index covers the
		// whole predicate (WI-2365).
		Version: "20261210_email_reply_outbox_pending_index",
		Name:    "Cover the reply-outbox dispatcher predicate in the pending index (WI-2365)",
		CheckSQLite: `SELECT CASE WHEN EXISTS (
			SELECT 1 FROM sqlite_master
			WHERE type='index' AND name='idx_email_reply_outbox_pending' AND sql LIKE '%discarded_at%'
		) THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname=current_schema() AND indexname='idx_email_reply_outbox_pending' AND indexdef LIKE '%discarded_at%'
		) THEN 1 ELSE 0 END`,
		SQLite: `
			DROP INDEX IF EXISTS idx_email_reply_outbox_pending;
			CREATE INDEX idx_email_reply_outbox_pending
				ON email_reply_outbox(delivered_at, discarded_at, next_attempt_at, created_at);
		`,
		Postgres: `
			DROP INDEX IF EXISTS idx_email_reply_outbox_pending;
			CREATE INDEX idx_email_reply_outbox_pending
				ON email_reply_outbox(delivered_at, discarded_at, next_attempt_at, created_at);
		`,
	},
	{
		Version:       "20261211_collection_default_sort",
		Name:          "Persist the ordered default sort of an imported collection (WI-2371)",
		CheckSQLite:   sqliteColumnCheck("collections", "default_sort"),
		CheckPostgres: pgColumnCheck("collections", "default_sort"),
		SQLite:        "ALTER TABLE collections ADD COLUMN default_sort TEXT",
		Postgres:      "ALTER TABLE collections ADD COLUMN IF NOT EXISTS default_sort TEXT",
	}, {
		Version:       "20261212_jira_csv_people",
		Name:          "Remember source-qualified identity decisions for Jira CSV imports",
		CheckSQLite:   sqliteTableCheck("jira_csv_people"),
		CheckPostgres: pgTableCheck("jira_csv_people"),
		SQLite:        jiraCSVPeopleSQL,
		Postgres:      jiraCSVPeopleSQL,
	},
	{
		Version: "20261212_postgres_cover_ranked_item_page",
		Name:    "Cover ranked workspace page IDs on PostgreSQL (WI-2382)",
		CheckPostgres: `SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema()
			AND tablename = 'items' AND indexname = 'idx_items_workspace_frac_index_active'
			AND indexdef LIKE '%(workspace_id, frac_index) INCLUDE (id) WHERE (merged_into_item_id IS NULL)'`,
		Postgres: `
			CREATE INDEX idx_items_workspace_frac_index_active_new ON items(workspace_id, frac_index)
				INCLUDE (id) WHERE merged_into_item_id IS NULL;
			DROP INDEX IF EXISTS idx_items_workspace_frac_index_active;
			ALTER INDEX idx_items_workspace_frac_index_active_new RENAME TO idx_items_workspace_frac_index_active;
		`,
	},
	{
		// Optional per-screen input guidance for free-text fields, shown as the
		// field's placeholder. NULL keeps the existing behavior.
		Version:       "20261213_screen_field_hint",
		Name:          "Add per-screen field hints",
		CheckSQLite:   sqliteColumnCheck("screen_fields", "hint"),
		CheckPostgres: pgColumnCheck("screen_fields", "hint"),
		SQLite:        `ALTER TABLE screen_fields ADD COLUMN hint TEXT`,
		Postgres:      `ALTER TABLE screen_fields ADD COLUMN IF NOT EXISTS hint TEXT`,
	},
	{
		// Optional strict assignee roster: when true, only explicit Editor and
		// Administrator role holders may be assigned items in the workspace.
		Version:       "20261214_workspace_assignee_restriction",
		Name:          "Add the strict assignee roster switch (WI-2526)",
		CheckSQLite:   sqliteColumnCheck("workspaces", "restrict_assignees_to_members"),
		CheckPostgres: pgColumnCheck("workspaces", "restrict_assignees_to_members"),
		SQLite:        `ALTER TABLE workspaces ADD COLUMN restrict_assignees_to_members BOOLEAN DEFAULT false`,
		Postgres:      `ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS restrict_assignees_to_members BOOLEAN DEFAULT false`,
	},
	{
		// Item workspace moves clear item SCM links, which used to be the only
		// storage for the PR-body smart-commit marker. Keep the marker at PR
		// level and backfill it from existing marked links so a retried sync
		// cannot replay merged PR body actions.
		Version:       "20261215_scm_pr_body_processing",
		Name:          "Persist PR-body smart-commit markers independently of item links",
		CheckSQLite:   sqliteTableCheck("scm_pr_body_processing"),
		CheckPostgres: pgTableCheck("scm_pr_body_processing"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS scm_pr_body_processing (
				workspace_repository_id INTEGER NOT NULL,
				pr_external_id TEXT NOT NULL,
				applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				PRIMARY KEY (workspace_repository_id, pr_external_id),
				FOREIGN KEY (workspace_repository_id) REFERENCES workspace_repositories(id) ON DELETE CASCADE
			);
			INSERT INTO scm_pr_body_processing (workspace_repository_id, pr_external_id, applied_at)
			SELECT workspace_repository_id, external_id, MIN(smart_commits_applied_at)
			FROM item_scm_links
			WHERE link_type = 'pull_request' AND smart_commits_applied_at IS NOT NULL
			GROUP BY workspace_repository_id, external_id
			ON CONFLICT (workspace_repository_id, pr_external_id) DO NOTHING;
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS scm_pr_body_processing (
				workspace_repository_id INTEGER NOT NULL,
				pr_external_id TEXT NOT NULL,
				applied_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
				PRIMARY KEY (workspace_repository_id, pr_external_id),
				FOREIGN KEY (workspace_repository_id) REFERENCES workspace_repositories(id) ON DELETE CASCADE
			);
			INSERT INTO scm_pr_body_processing (workspace_repository_id, pr_external_id, applied_at)
			SELECT workspace_repository_id, external_id, MIN(smart_commits_applied_at)
			FROM item_scm_links
			WHERE link_type = 'pull_request' AND smart_commits_applied_at IS NOT NULL
			GROUP BY workspace_repository_id, external_id
			ON CONFLICT (workspace_repository_id, pr_external_id) DO NOTHING;
		`,
	},
	{
		Version:       "20261216_scm_github_app_manifest",
		Name:          "Store GitHub App Manifest registrations and one-time setup state",
		CheckSQLite:   sqliteColumnCheck("scm_providers", "github_app_slug"),
		CheckPostgres: pgColumnCheck("scm_providers", "github_app_slug"),
		SQLite: `
			ALTER TABLE scm_providers ADD COLUMN github_app_slug TEXT;
			ALTER TABLE scm_providers ADD COLUMN github_app_html_url TEXT;
			ALTER TABLE scm_providers ADD COLUMN github_app_owner_login TEXT;
			ALTER TABLE scm_providers ADD COLUMN github_app_installation_login TEXT;
			ALTER TABLE scm_providers ADD COLUMN github_app_webhook_secret_encrypted TEXT;
			CREATE TABLE IF NOT EXISTS scm_github_app_setup_states (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				state_hash TEXT NOT NULL UNIQUE,
				provider_id INTEGER NOT NULL,
				user_id INTEGER NOT NULL,
				action TEXT NOT NULL,
				flow TEXT NOT NULL,
				consumed_at DATETIME,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				expires_at DATETIME NOT NULL,
				FOREIGN KEY (provider_id) REFERENCES scm_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_scm_github_app_setup_states_expires
				ON scm_github_app_setup_states(expires_at);
		`,
		Postgres: `
			ALTER TABLE scm_providers ADD COLUMN IF NOT EXISTS github_app_slug TEXT;
			ALTER TABLE scm_providers ADD COLUMN IF NOT EXISTS github_app_html_url TEXT;
			ALTER TABLE scm_providers ADD COLUMN IF NOT EXISTS github_app_owner_login TEXT;
			ALTER TABLE scm_providers ADD COLUMN IF NOT EXISTS github_app_installation_login TEXT;
			ALTER TABLE scm_providers ADD COLUMN IF NOT EXISTS github_app_webhook_secret_encrypted TEXT;
			CREATE TABLE IF NOT EXISTS scm_github_app_setup_states (
				id SERIAL PRIMARY KEY,
				state_hash TEXT NOT NULL UNIQUE,
				provider_id INTEGER NOT NULL,
				user_id INTEGER NOT NULL,
				action TEXT NOT NULL,
				flow TEXT NOT NULL,
				consumed_at TIMESTAMPTZ,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				expires_at TIMESTAMPTZ NOT NULL,
				FOREIGN KEY (provider_id) REFERENCES scm_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_scm_github_app_setup_states_expires
				ON scm_github_app_setup_states(expires_at);
		`,
	},
	{
		Version:       "20261216_setup_wizard_state",
		Name:          "Add post-setup wizard continuation state",
		CheckSQLite:   "SELECT COUNT(*) FROM system_settings WHERE key='setup_wizard_completed'",
		CheckPostgres: "SELECT COUNT(*) FROM system_settings WHERE key='setup_wizard_completed'",
		SQLite: `
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_wizard_completed', 'true', 'boolean', 'Whether the post-setup assistant has finished', 'setup')
			ON CONFLICT(key) DO NOTHING;
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_wizard_step', 'source_control', 'string', 'Current post-setup assistant step', 'setup')
			ON CONFLICT(key) DO NOTHING;
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_github_provider_id', '', 'string', 'SCM provider created by the setup assistant', 'setup')
			ON CONFLICT(key) DO NOTHING;
		`,
		Postgres: `
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_wizard_completed', 'true', 'boolean', 'Whether the post-setup assistant has finished', 'setup')
			ON CONFLICT(key) DO NOTHING;
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_wizard_step', 'source_control', 'string', 'Current post-setup assistant step', 'setup')
			ON CONFLICT(key) DO NOTHING;
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_github_provider_id', '', 'string', 'SCM provider created by the setup assistant', 'setup')
			ON CONFLICT(key) DO NOTHING;
		`,
	},
	{
		Version: "20261217_item_history_iteration_membership",
		Name:    "Index iteration membership changes for burndown reconstruction",
		CheckSQLite: `SELECT CASE WHEN
				(SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_item_history_iteration_old') > 0
				AND (SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_item_history_iteration_new') > 0
			THEN 1 ELSE 0 END`,
		CheckPostgres: `SELECT CASE WHEN
				(SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
					WHERE c.relkind='i' AND c.relname='idx_item_history_iteration_old' AND n.nspname=current_schema()) > 0
				AND (SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
					WHERE c.relkind='i' AND c.relname='idx_item_history_iteration_new' AND n.nspname=current_schema()) > 0
			THEN 1 ELSE 0 END`,
		SQLite: `
			CREATE INDEX IF NOT EXISTS idx_item_history_iteration_old
				ON item_history(old_value, item_id)
				WHERE field_name = 'iteration_id';
			CREATE INDEX IF NOT EXISTS idx_item_history_iteration_new
				ON item_history(new_value, item_id)
				WHERE field_name = 'iteration_id';
		`,
		Postgres: `
			CREATE INDEX IF NOT EXISTS idx_item_history_iteration_old
				ON item_history(old_value, item_id)
				WHERE field_name = 'iteration_id';
			CREATE INDEX IF NOT EXISTS idx_item_history_iteration_new
				ON item_history(new_value, item_id)
				WHERE field_name = 'iteration_id';
		`,
	},
	{
		Version:       "20261218_scm_webhook_pending_cleanup",
		Name:          "Track remote webhook deletions still owed after rotation",
		CheckSQLite:   sqliteColumnCheck("scm_webhooks", "pending_external_id"),
		CheckPostgres: pgColumnCheck("scm_webhooks", "pending_external_id"),
		SQLite:        "ALTER TABLE scm_webhooks ADD COLUMN pending_external_id TEXT",
		Postgres:      "ALTER TABLE scm_webhooks ADD COLUMN IF NOT EXISTS pending_external_id TEXT",
	},
	{
		Version:       "20261218_issue_comment_backfill_pending",
		Name:          "Persist pending full-thread comment backfills",
		CheckSQLite:   sqliteColumnCheck("issue_sync_items", "comment_backfill_pending"),
		CheckPostgres: pgColumnCheck("issue_sync_items", "comment_backfill_pending"),
		SQLite:        "ALTER TABLE issue_sync_items ADD COLUMN comment_backfill_pending BOOLEAN NOT NULL DEFAULT FALSE",
		Postgres:      "ALTER TABLE issue_sync_items ADD COLUMN IF NOT EXISTS comment_backfill_pending BOOLEAN NOT NULL DEFAULT FALSE",
	},
	{
		Version:       "20261218_setup_wizard_workspace_id",
		Name:          "Persist the workspace created by the setup assistant",
		CheckSQLite:   "SELECT COUNT(*) FROM system_settings WHERE key='setup_workspace_id'",
		CheckPostgres: "SELECT COUNT(*) FROM system_settings WHERE key='setup_workspace_id'",
		SQLite: `
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_workspace_id', '', 'string', 'Workspace created by the setup assistant', 'setup')
			ON CONFLICT(key) DO NOTHING;
		`,
		Postgres: `
			INSERT INTO system_settings (key, value, value_type, description, category)
			VALUES ('setup_workspace_id', '', 'string', 'Workspace created by the setup assistant', 'setup')
			ON CONFLICT(key) DO NOTHING;
		`,
	},
	{
		Version:       "20261219_action_triggers",
		Name:          "Support multiple triggers per action with OR semantics",
		CheckSQLite:   sqliteTableCheck("action_triggers"),
		CheckPostgres: pgTableCheck("action_triggers"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS action_triggers (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				action_id INTEGER NOT NULL,
				position INTEGER NOT NULL DEFAULT 0,
				trigger_type TEXT NOT NULL,
				trigger_config TEXT,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (action_id) REFERENCES actions(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_action_triggers_action_id ON action_triggers(action_id);
			CREATE INDEX IF NOT EXISTS idx_action_triggers_trigger_type ON action_triggers(trigger_type);
			INSERT INTO action_triggers (action_id, position, trigger_type, trigger_config)
			SELECT a.id, 0, a.trigger_type, a.trigger_config FROM actions a
			WHERE NOT EXISTS (SELECT 1 FROM action_triggers t WHERE t.action_id = a.id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS action_triggers (
				id SERIAL PRIMARY KEY,
				action_id INTEGER NOT NULL,
				position INTEGER NOT NULL DEFAULT 0,
				trigger_type TEXT NOT NULL,
				trigger_config TEXT,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (action_id) REFERENCES actions(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_action_triggers_action_id ON action_triggers(action_id);
			CREATE INDEX IF NOT EXISTS idx_action_triggers_trigger_type ON action_triggers(trigger_type);
			INSERT INTO action_triggers (action_id, position, trigger_type, trigger_config)
			SELECT a.id, 0, a.trigger_type, a.trigger_config FROM actions a
			WHERE NOT EXISTS (SELECT 1 FROM action_triggers t WHERE t.action_id = a.id);
		`,
	},
	{
		Version:       "20261219_action_execution_trigger_position",
		Name:          "Record which action trigger fired on each execution",
		CheckSQLite:   sqliteColumnCheck("action_execution_logs", "trigger_position"),
		CheckPostgres: pgColumnCheck("action_execution_logs", "trigger_position"),
		SQLite:        "ALTER TABLE action_execution_logs ADD COLUMN trigger_position INTEGER",
		Postgres:      "ALTER TABLE action_execution_logs ADD COLUMN IF NOT EXISTS trigger_position INTEGER",
	},
	{
		Version:       "20261219_scm_link_head_sha",
		Name:          "Track pull-request head/base revisions and draft state on SCM links",
		CheckSQLite:   sqliteColumnCheck("item_scm_links", "head_sha"),
		CheckPostgres: pgColumnCheck("item_scm_links", "head_sha"),
		SQLite: `
			ALTER TABLE item_scm_links ADD COLUMN head_sha TEXT;
			ALTER TABLE item_scm_links ADD COLUMN base_sha TEXT;
			ALTER TABLE item_scm_links ADD COLUMN is_draft BOOLEAN NOT NULL DEFAULT FALSE;
			ALTER TABLE item_scm_links ADD COLUMN head_seq INTEGER NOT NULL DEFAULT 0;
		`,
		Postgres: `
			ALTER TABLE item_scm_links ADD COLUMN IF NOT EXISTS head_sha TEXT;
			ALTER TABLE item_scm_links ADD COLUMN IF NOT EXISTS base_sha TEXT;
			ALTER TABLE item_scm_links ADD COLUMN IF NOT EXISTS is_draft BOOLEAN NOT NULL DEFAULT FALSE;
			ALTER TABLE item_scm_links ADD COLUMN IF NOT EXISTS head_seq INTEGER NOT NULL DEFAULT 0;
		`,
	},
	{
		Version:       "20261219_action_trigger_mark_position",
		Name:          "Key inactivity marks by trigger identity",
		CheckSQLite:   sqliteColumnCheck("action_trigger_marks", "trigger_key"),
		CheckPostgres: pgColumnCheck("action_trigger_marks", "trigger_key"),
		SQLite:        "applyActionTriggerMarkKeySQLite:v1",
		Postgres:      "applyActionTriggerMarkKeyPostgres:v1",
		ApplySQLite:   applyActionTriggerMarkKeySQLite,
		ApplyPostgres: applyActionTriggerMarkKeyPostgres,
	},
	{
		Version:       "20261220_agent_pr_reviews",
		Name:          "Deduplicate review-only coding-agent dispatches by action and revision",
		CheckSQLite:   sqliteTableCheck("agent_pr_reviews"),
		CheckPostgres: pgTableCheck("agent_pr_reviews"),
		SQLite: `
			CREATE TABLE IF NOT EXISTS agent_pr_reviews (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_id INTEGER NOT NULL,
				action_id INTEGER NOT NULL,
				execution_log_id INTEGER,
				item_id INTEGER NOT NULL,
				workspace_repository_id INTEGER NOT NULL,
				repo_slug TEXT NOT NULL,
				pr_number INTEGER NOT NULL,
				base_sha TEXT NOT NULL,
				head_sha TEXT NOT NULL,
				author_user_id INTEGER,
				marker TEXT NOT NULL UNIQUE,
				agent_run_id INTEGER,
				status TEXT NOT NULL DEFAULT 'queued'
					CHECK (status IN ('queued','posting','posted','failed')),
				comment_id INTEGER,
				last_error TEXT,
				attempts INTEGER NOT NULL DEFAULT 0,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(action_id, item_id, workspace_repository_id, pr_number, head_sha),
				FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
				FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
				FOREIGN KEY (workspace_repository_id) REFERENCES workspace_repositories(id) ON DELETE CASCADE
			);
			CREATE INDEX IF NOT EXISTS idx_agent_pr_reviews_status ON agent_pr_reviews(status, updated_at);
			CREATE INDEX IF NOT EXISTS idx_agent_pr_reviews_run ON agent_pr_reviews(agent_run_id);
		`,
		Postgres: `
			CREATE TABLE IF NOT EXISTS agent_pr_reviews (
				id SERIAL PRIMARY KEY,
				workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
				action_id INTEGER NOT NULL,
				execution_log_id INTEGER,
				item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
				workspace_repository_id INTEGER NOT NULL REFERENCES workspace_repositories(id) ON DELETE CASCADE,
				repo_slug TEXT NOT NULL,
				pr_number INTEGER NOT NULL,
				base_sha TEXT NOT NULL,
				head_sha TEXT NOT NULL,
				author_user_id INTEGER,
				marker TEXT NOT NULL UNIQUE,
				agent_run_id INTEGER,
				status TEXT NOT NULL DEFAULT 'queued'
					CHECK (status IN ('queued','posting','posted','failed')),
				comment_id INTEGER,
				last_error TEXT,
				attempts INTEGER NOT NULL DEFAULT 0,
				created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(action_id, item_id, workspace_repository_id, pr_number, head_sha)
			);
			CREATE INDEX IF NOT EXISTS idx_agent_pr_reviews_status ON agent_pr_reviews(status, updated_at);
			CREATE INDEX IF NOT EXISTS idx_agent_pr_reviews_run ON agent_pr_reviews(agent_run_id);
		`,
	}}

// actionTriggerMarkKeyRow is one pre-migration inactivity mark with the
// action's original trigger identity, used to backfill the canonical key.
type actionTriggerMarkKeyRow struct {
	actionID, itemID       int
	lastActivity, markedAt time.Time
	key                    string
}

// applyActionTriggerMarkKeySQLite rebuilds action_trigger_marks with the
// canonical trigger key and backfills existing marks from the action's trigger
// identity, so an upgrade does not re-fire an unchanged item.
func applyActionTriggerMarkKeySQLite(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin action trigger mark rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	marks, err := loadActionTriggerMarkKeys(ctx, tx)
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE action_trigger_marks_migration (
			action_id INTEGER NOT NULL,
			item_id INTEGER NOT NULL,
			trigger_key TEXT NOT NULL DEFAULT '',
			last_activity_at DATETIME NOT NULL,
			marked_at DATETIME NOT NULL,
			PRIMARY KEY (action_id, item_id, trigger_key),
			FOREIGN KEY (action_id) REFERENCES actions(id) ON DELETE CASCADE,
			FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
		)
	`); err != nil {
		return fmt.Errorf("create action trigger marks migration table: %w", err)
	}
	for _, mark := range marks {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO action_trigger_marks_migration (action_id, item_id, trigger_key, last_activity_at, marked_at)
			VALUES (?, ?, ?, ?, ?)
		`, mark.actionID, mark.itemID, mark.key, mark.lastActivity, mark.markedAt); err != nil {
			return fmt.Errorf("copy action trigger mark: %w", err)
		}
	}
	for _, statement := range []string{
		`DROP TABLE action_trigger_marks`,
		`ALTER TABLE action_trigger_marks_migration RENAME TO action_trigger_marks`,
		`CREATE INDEX IF NOT EXISTS idx_action_trigger_marks_item ON action_trigger_marks(item_id)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild action trigger marks: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit action trigger mark rebuild: %w", err)
	}
	return nil
}

// applyActionTriggerMarkKeyPostgres adds the canonical trigger key and
// backfills existing marks from the action's trigger identity.
func applyActionTriggerMarkKeyPostgres(db Database) error {
	return WithTx(db, func(tx Tx) error {
		if _, err := tx.Exec(`ALTER TABLE action_trigger_marks ADD COLUMN IF NOT EXISTS trigger_key TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add action trigger mark key: %w", err)
		}
		marks, err := loadActionTriggerMarkKeys(context.Background(), tx)
		if err != nil {
			return err
		}
		for _, mark := range marks {
			if _, err := tx.Exec(`UPDATE action_trigger_marks SET trigger_key = ? WHERE action_id = ? AND item_id = ?`, mark.key, mark.actionID, mark.itemID); err != nil {
				return fmt.Errorf("backfill action trigger mark key: %w", err)
			}
		}
		if _, err := tx.Exec(`ALTER TABLE action_trigger_marks DROP CONSTRAINT IF EXISTS action_trigger_marks_pkey`); err != nil {
			return fmt.Errorf("drop action trigger mark primary key: %w", err)
		}
		if _, err := tx.Exec(`ALTER TABLE action_trigger_marks ADD PRIMARY KEY (action_id, item_id, trigger_key)`); err != nil {
			return fmt.Errorf("add action trigger mark primary key: %w", err)
		}
		return nil
	})
}

// queryContexter is the query surface shared by database.Tx and *sql.Tx.
type queryContexter interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// loadActionTriggerMarkKeys reads every mark with the canonical key of the
// action's original trigger.
func loadActionTriggerMarkKeys(ctx context.Context, q queryContexter) ([]actionTriggerMarkKeyRow, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT m.action_id, m.item_id, m.last_activity_at, m.marked_at,
		       COALESCE(a.trigger_type, ''), COALESCE(a.trigger_config, '')
		FROM action_trigger_marks m
		LEFT JOIN actions a ON a.id = m.action_id
	`)
	if err != nil {
		return nil, fmt.Errorf("load action trigger marks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	marks := []actionTriggerMarkKeyRow{}
	for rows.Next() {
		var mark actionTriggerMarkKeyRow
		var triggerType, triggerConfig string
		if err := rows.Scan(&mark.actionID, &mark.itemID, &mark.lastActivity, &mark.markedAt, &triggerType, &triggerConfig); err != nil {
			return nil, fmt.Errorf("scan action trigger mark: %w", err)
		}
		mark.key = models.ActionTriggerKey(models.ActionTriggerType(triggerType), triggerConfig)
		marks = append(marks, mark)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate action trigger marks: %w", err)
	}
	return marks, nil
}

const jiraCSVPeopleSQL = `CREATE TABLE IF NOT EXISTS jira_csv_people (
	source_ref TEXT PRIMARY KEY,
	user_id INTEGER REFERENCES users(id) ON DELETE SET NULL
)`

// boardConfigurationReconcileSQL normalizes board configurations to exactly one
// owner, merges duplicates onto the lowest-id survivor, and deletes unreachable
// ownerless rows. Moving a duplicate's board_columns first keeps them; a plain
// delete would cascade them away with the configuration.
const boardConfigurationReconcileSQL = `
-- A dual-owner row is invalid. Keep the workspace owner (the repository's
-- create precedence) and drop the collection owner so the exactly-one-owner
-- check can hold.
UPDATE board_configurations SET collection_id = NULL
WHERE workspace_id IS NOT NULL AND collection_id IS NOT NULL;

UPDATE board_columns
SET board_configuration_id = (
	SELECT MIN(survivor.id)
	FROM board_configurations dup
	JOIN board_configurations survivor
	  ON (dup.workspace_id IS NOT NULL AND survivor.workspace_id = dup.workspace_id)
	  OR (dup.collection_id IS NOT NULL AND survivor.collection_id = dup.collection_id)
	WHERE dup.id = board_columns.board_configuration_id
)
WHERE board_configuration_id IN (
	SELECT dup.id FROM board_configurations dup
	WHERE (dup.workspace_id IS NOT NULL AND dup.id <> (SELECT MIN(s.id) FROM board_configurations s WHERE s.workspace_id = dup.workspace_id))
	   OR (dup.collection_id IS NOT NULL AND dup.id <> (SELECT MIN(s.id) FROM board_configurations s WHERE s.collection_id = dup.collection_id))
);

DELETE FROM board_configurations
WHERE (workspace_id IS NOT NULL AND id <> (SELECT MIN(s.id) FROM board_configurations s WHERE s.workspace_id = board_configurations.workspace_id))
   OR (collection_id IS NOT NULL AND id <> (SELECT MIN(s.id) FROM board_configurations s WHERE s.collection_id = board_configurations.collection_id))
   OR (workspace_id IS NULL AND collection_id IS NULL);

-- SQLite runs this with foreign keys off, so the deletes above do not cascade.
-- Remove columns (and their status mappings) left without a configuration so a
-- later board that reuses the freed id cannot inherit them.
DELETE FROM board_columns
WHERE NOT EXISTS (SELECT 1 FROM board_configurations cfg WHERE cfg.id = board_columns.board_configuration_id);

DELETE FROM board_column_statuses
WHERE NOT EXISTS (SELECT 1 FROM board_columns bc WHERE bc.id = board_column_statuses.board_column_id);
`

const boardConfigurationOwnershipPostgres = boardConfigurationReconcileSQL + `
DO $$
BEGIN
	IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='board_configurations'::regclass AND conname='board_configurations_exactly_one_owner') THEN
		ALTER TABLE board_configurations ADD CONSTRAINT board_configurations_exactly_one_owner CHECK (
			(workspace_id IS NOT NULL AND collection_id IS NULL) OR
			(workspace_id IS NULL AND collection_id IS NOT NULL)
		);
	END IF;
END $$;

DROP INDEX IF EXISTS idx_board_configurations_workspace_id;
DROP INDEX IF EXISTS idx_board_configurations_collection_id;
CREATE UNIQUE INDEX IF NOT EXISTS uq_board_configurations_workspace ON board_configurations(workspace_id) WHERE workspace_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_board_configurations_collection ON board_configurations(collection_id) WHERE collection_id IS NOT NULL;
`

// domainEventClaimableIndexMigration adds the partial index the claim query
// orders by, and makes next_attempt_at the single eligibility time for leased
// rows so the claim can use that index across pending, retry, and leased.
const domainEventClaimableIndexMigration = `
CREATE INDEX IF NOT EXISTS idx_domain_event_deliveries_claimable
	ON domain_event_deliveries(consumer_key, next_attempt_at, event_id)
	WHERE state IN ('pending', 'retry', 'leased');
UPDATE domain_event_deliveries
	SET next_attempt_at = lease_expires_at
	WHERE state = 'leased' AND lease_expires_at IS NOT NULL AND next_attempt_at < lease_expires_at;
`

const timeWorklogDraftsMigrationSQLite = `
CREATE TABLE IF NOT EXISTS time_worklog_drafts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL,
	project_id INTEGER,
	item_id INTEGER,
	workspace_id INTEGER,
	description TEXT,
	date INTEGER,
	start_time INTEGER,
	end_time INTEGER,
	duration_minutes INTEGER,
	source TEXT NOT NULL DEFAULT 'manual',
	source_timer_id INTEGER,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	version INTEGER NOT NULL DEFAULT 1,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
	FOREIGN KEY (project_id) REFERENCES time_projects(id) ON DELETE SET NULL,
	FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE SET NULL,
	FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS idx_time_worklog_drafts_user_id ON time_worklog_drafts(user_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_time_worklog_drafts_source_timer ON time_worklog_drafts(user_id, source_timer_id) WHERE source_timer_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS time_worklog_bookings (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL,
	idempotency_key TEXT NOT NULL,
	worklog_id INTEGER NOT NULL,
	draft_id INTEGER,
	created_at INTEGER NOT NULL,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
	FOREIGN KEY (worklog_id) REFERENCES time_worklogs(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_time_worklog_bookings_user_key ON time_worklog_bookings(user_id, idempotency_key);
`

const timeWorklogDraftsMigrationPostgres = `
CREATE TABLE IF NOT EXISTS time_worklog_drafts (
	id SERIAL PRIMARY KEY,
	user_id INTEGER NOT NULL,
	project_id INTEGER,
	item_id INTEGER,
	workspace_id INTEGER,
	description TEXT,
	date INTEGER,
	start_time INTEGER,
	end_time INTEGER,
	duration_minutes INTEGER,
	source TEXT NOT NULL DEFAULT 'manual',
	source_timer_id INTEGER,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	version INTEGER NOT NULL DEFAULT 1,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
	FOREIGN KEY (project_id) REFERENCES time_projects(id) ON DELETE SET NULL,
	FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE SET NULL,
	FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS idx_time_worklog_drafts_user_id ON time_worklog_drafts(user_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_time_worklog_drafts_source_timer ON time_worklog_drafts(user_id, source_timer_id) WHERE source_timer_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS time_worklog_bookings (
	id SERIAL PRIMARY KEY,
	user_id INTEGER NOT NULL,
	idempotency_key TEXT NOT NULL,
	worklog_id INTEGER NOT NULL,
	draft_id INTEGER,
	created_at INTEGER NOT NULL,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
	FOREIGN KEY (worklog_id) REFERENCES time_worklogs(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_time_worklog_bookings_user_key ON time_worklog_bookings(user_id, idempotency_key);
`

const customerAccessMigration = `
ALTER TABLE sso_providers ADD COLUMN account_type TEXT NOT NULL DEFAULT 'internal';
ALTER TABLE sso_providers ADD COLUMN customer_organisation_id INTEGER REFERENCES customer_organisations(id) ON DELETE RESTRICT;
ALTER TABLE sso_state_tokens ADD COLUMN resource_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE sso_state_tokens ADD COLUMN resource_id INTEGER NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS customer_resource_access (
 resource_kind TEXT NOT NULL CHECK(resource_kind IN ('portal', 'board')),
 resource_id INTEGER NOT NULL, mode TEXT NOT NULL CHECK(mode IN ('public', 'organisations')),
 organisation_ids TEXT NOT NULL DEFAULT '[]', PRIMARY KEY(resource_kind, resource_id)
);
CREATE TABLE IF NOT EXISTS customer_external_accounts (
 provider_id INTEGER NOT NULL REFERENCES sso_providers(id) ON DELETE CASCADE,
 external_id TEXT NOT NULL, customer_id INTEGER NOT NULL REFERENCES portal_customers(id) ON DELETE CASCADE,
 PRIMARY KEY(provider_id, external_id)
);
CREATE TABLE IF NOT EXISTS customer_resource_sessions (
 token TEXT PRIMARY KEY, resource_kind TEXT NOT NULL, resource_id INTEGER NOT NULL,
 customer_id INTEGER NOT NULL REFERENCES portal_customers(id) ON DELETE CASCADE,
 expires_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_customer_resource_sessions_expires ON customer_resource_sessions(expires_at);
CREATE TABLE IF NOT EXISTS customer_resource_tokens (
 token TEXT PRIMARY KEY, purpose TEXT NOT NULL, payload TEXT NOT NULL DEFAULT '', resource_kind TEXT NOT NULL, resource_id INTEGER NOT NULL,
 customer_id INTEGER REFERENCES portal_customers(id) ON DELETE CASCADE, expires_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_customer_resource_tokens_expires ON customer_resource_tokens(expires_at);
`

// isNumericJSONKey reports whether a custom-field value key is a numeric field
// id (the canonical form) rather than a legacy name key.
func isNumericJSONKey(key string) bool {
	_, err := strconv.Atoi(key)
	return err == nil
}

// checkCustomerCFVNumericKeys reports whether every stored customer custom-field
// value is already keyed by numeric field id (nothing left to migrate). Fresh
// installs have no rows, so the migration is stamped without running.
func checkCustomerCFVNumericKeys(db Database) (bool, error) {
	for _, table := range []string{"portal_customers", "customer_organisations"} {
		rows, err := db.Query(fmt.Sprintf(`SELECT custom_field_values FROM %s
			WHERE custom_field_values IS NOT NULL
			  AND CAST(custom_field_values AS TEXT) != ''`, table))
		if err != nil {
			return false, fmt.Errorf("check %s custom field values: %w", table, err)
		}
		for rows.Next() {
			var raw sql.NullString
			if err := rows.Scan(&raw); err != nil {
				_ = rows.Close()
				return false, fmt.Errorf("scan %s custom field values: %w", table, err)
			}
			if !raw.Valid || raw.String == "" {
				continue
			}
			decoder := json.NewDecoder(strings.NewReader(raw.String))
			decoder.UseNumber()
			var cfv map[string]any
			if err := decoder.Decode(&cfv); err != nil {
				continue
			}
			for key := range cfv {
				if !isNumericJSONKey(key) {
					_ = rows.Close()
					return false, nil
				}
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("iterate %s custom field values: %w", table, err)
		}
		_ = rows.Close()
	}
	return true, nil
}

// applyCustomerCFVNumericKeys rewrites portal_customers.custom_field_values and
// customer_organisations.custom_field_values from name keys to numeric field-id
// keys (WI-2025). The legacy name key is kept as a downgrade mirror for fields
// whose name is unique in the scope; ambiguous and orphan names are left
// untouched. Idempotent: a second pass finds only numeric keys and no-ops.
func applyCustomerCFVNumericKeys(db Database) error {
	indexByTable := map[string]map[string][]int{
		"portal_customers":       {},
		"customer_organisations": {},
	}
	nameByID := map[int]string{}

	rows, err := db.Query(`SELECT id, name, applies_to_portal_customers, applies_to_customer_organisations FROM custom_field_definitions`)
	if err != nil {
		return fmt.Errorf("load custom fields: %w", err)
	}
	for rows.Next() {
		var id int
		var name string
		var portal, org sql.NullBool
		if err := rows.Scan(&id, &name, &portal, &org); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan custom field: %w", err)
		}
		nameByID[id] = name
		lower := strings.ToLower(name)
		if portal.Valid && portal.Bool {
			indexByTable["portal_customers"][lower] = append(indexByTable["portal_customers"][lower], id)
		}
		if org.Valid && org.Bool {
			indexByTable["customer_organisations"][lower] = append(indexByTable["customer_organisations"][lower], id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate custom fields: %w", err)
	}
	_ = rows.Close()

	for _, table := range []string{"portal_customers", "customer_organisations"} {
		if err := migrateCustomerCFVTable(db, table, indexByTable[table], nameByID); err != nil {
			return err
		}
	}
	return nil
}

// migrateCustomerCFVTable migrates one JSON column in keyset-paginated batches.
func migrateCustomerCFVTable(db Database, table string, index map[string][]int, nameByID map[int]string) error {
	const batchSize = 500
	lastID := 0
	for {
		rows, err := db.Query(fmt.Sprintf(`SELECT id, custom_field_values FROM %s
			WHERE id > ? AND custom_field_values IS NOT NULL
			  AND CAST(custom_field_values AS TEXT) != ''
			ORDER BY id ASC LIMIT ?`, table), lastID, batchSize)
		if err != nil {
			return fmt.Errorf("read %s custom field values: %w", table, err)
		}

		type update struct {
			id    int
			value string
		}
		var updates []update
		batch := 0
		for rows.Next() {
			var id int
			var raw sql.NullString
			if err := rows.Scan(&id, &raw); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan %s row: %w", table, err)
			}
			batch++
			lastID = id
			if !raw.Valid || raw.String == "" {
				continue
			}

			decoder := json.NewDecoder(strings.NewReader(raw.String))
			decoder.UseNumber()
			var cfv map[string]any
			if err := decoder.Decode(&cfv); err != nil {
				// Malformed JSON is left for the read path to skip.
				continue
			}

			changed := false
			// 1. Legacy name keys become id keys; the name key stays as the mirror.
			for key, value := range cfv {
				if isNumericJSONKey(key) {
					continue
				}
				ids := index[strings.ToLower(key)]
				switch len(ids) {
				case 0:
					// Orphan (renamed/deleted field): leave alone.
				case 1:
					idKey := strconv.Itoa(ids[0])
					if _, exists := cfv[idKey]; !exists {
						cfv[idKey] = value
						changed = true
					}
				default:
					slog.Warn("customer cfv migration: ambiguous custom field name",
						"table", table, "id", id, "name", key)
				}
			}
			// 2. Refresh unique-name mirrors from the authoritative id keys.
			for key, value := range cfv {
				fieldID, err := strconv.Atoi(key)
				if err != nil {
					continue
				}
				name, ok := nameByID[fieldID]
				if !ok || len(index[strings.ToLower(name)]) != 1 {
					continue
				}
				if existing, exists := cfv[name]; !exists || !reflect.DeepEqual(existing, value) {
					cfv[name] = value
					changed = true
				}
			}

			if !changed {
				continue
			}
			encoded, err := json.Marshal(cfv)
			if err != nil {
				_ = rows.Close()
				return fmt.Errorf("encode %s row %d: %w", table, id, err)
			}
			updates = append(updates, update{id: id, value: string(encoded)})
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate %s rows: %w", table, err)
		}
		_ = rows.Close()

		for _, u := range updates {
			if _, err := db.Exec(fmt.Sprintf(`UPDATE %s SET custom_field_values = ? WHERE id = ?`, table), u.value, u.id); err != nil {
				return fmt.Errorf("update %s row %d: %w", table, u.id, err)
			}
		}

		if batch < batchSize {
			return nil
		}
	}
}

// dropTimeWorklogCustomerSQLite rebuilds time_worklogs without the customer_id
// column and its foreign key for SQLite, which cannot drop a column referenced
// by a foreign key in place.
func dropTimeWorklogCustomerSQLite(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin time_worklogs rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE time_worklogs_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			project_id INTEGER NOT NULL,
			user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
			item_id INTEGER REFERENCES items(id) ON DELETE SET NULL,
			description TEXT NOT NULL,
			date INTEGER NOT NULL,
			start_time INTEGER NOT NULL,
			end_time INTEGER NOT NULL,
			duration_minutes INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY (project_id) REFERENCES time_projects(id) ON DELETE CASCADE
		)`,
		`INSERT INTO time_worklogs_migration (id, project_id, user_id, item_id, description, date, start_time, end_time, duration_minutes, created_at, updated_at)
			SELECT id, project_id, user_id, item_id, description, date, start_time, end_time, duration_minutes, created_at, updated_at FROM time_worklogs`,
		`DROP TABLE time_worklogs`,
		`ALTER TABLE time_worklogs_migration RENAME TO time_worklogs`,
		`CREATE INDEX IF NOT EXISTS idx_time_worklogs_project_id ON time_worklogs(project_id)`,
		`CREATE INDEX IF NOT EXISTS idx_time_worklogs_date ON time_worklogs(date)`,
		`CREATE INDEX IF NOT EXISTS idx_time_worklogs_item_id ON time_worklogs(item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_time_worklogs_user_id ON time_worklogs(user_id)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild time_worklogs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit time_worklogs rebuild: %w", err)
	}
	return nil
}

// itemSearchIndexName is the PostgreSQL GIN index backing token-prefix item
// search. The index and the query must use the identical expression.
const itemSearchIndexName = "idx_items_search"

// itemSearchExpression is the exact text expression the PostgreSQL GIN index
// indexes. itemTextSearchPredicate in the repository reproduces it verbatim so
// the planner can use the index. Punctuation is collapsed to spaces because the
// default parser keeps hyphenated numbers ("2026-09-18") and dotted versions
// ("v1.2.3") as single tokens, which would not match the per-word terms the
// query builder emits.
const itemSearchExpression = `regexp_replace(ws_unaccent(coalesce(title,'') || ' ' || coalesce(description,'')), '[[:space:][:punct:]]+', ' ', 'g')`

// applyItemSearchFTS creates the SQLite FTS5 index over item title and
// description and rebuilds it from existing rows. External-content FTS keeps
// only the inverted index; the triggers keep it in sync with items.
func applyItemSearchFTS(db Database) error {
	statements := []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS items_fts USING fts5(
			title, description,
			content='items', content_rowid='id',
			tokenize='unicode61'
		)`,
		`CREATE TRIGGER IF NOT EXISTS items_fts_ai AFTER INSERT ON items BEGIN
			INSERT INTO items_fts(rowid, title, description)
			VALUES (new.id, new.title, new.description);
		END`,
		`CREATE TRIGGER IF NOT EXISTS items_fts_ad AFTER DELETE ON items BEGIN
			INSERT INTO items_fts(items_fts, rowid, title, description)
			VALUES ('delete', old.id, old.title, old.description);
		END`,
		// Only reindex when the indexed columns change; item updates touch
		// last_active_at and other columns far more often than the text.
		`CREATE TRIGGER IF NOT EXISTS items_fts_au AFTER UPDATE OF title, description ON items BEGIN
			INSERT INTO items_fts(items_fts, rowid, title, description)
			VALUES ('delete', old.id, old.title, old.description);
			INSERT INTO items_fts(rowid, title, description)
			VALUES (new.id, new.title, new.description);
		END`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("item search FTS ddl: %w", err)
		}
	}
	// Idempotent: rebuilds the whole index from the content table, so a retry
	// after a partial failure (or a large upgrade) converges on the same state.
	if _, err := db.Exec(`INSERT INTO items_fts(items_fts) VALUES ('rebuild')`); err != nil {
		return fmt.Errorf("rebuild item search FTS index: %w", err)
	}
	return nil
}

// itemSearchUnaccentBody returns the SQL body of the immutable ws_unaccent
// wrapper: a schema-qualified unaccent call when the extension is available,
// otherwise a bare lower(). The extension can already be installed in a schema
// outside search_path (managed Postgres often keeps extensions in a dedicated
// schema), where CREATE EXTENSION IF NOT EXISTS is a no-op and the unqualified
// name does not resolve, so the call is qualified with the extension's actual
// schema. The single-argument form is used because the two-argument form would
// additionally need the 'unaccent' text-search dictionary on search_path.
func itemSearchUnaccentBody(db Database) string {
	if _, err := db.Exec(`CREATE EXTENSION IF NOT EXISTS unaccent`); err != nil {
		slog.Warn("unaccent extension unavailable; item search will not fold accents",
			slog.String("component", "database"), slog.Any("error", err))
		return "lower($1)"
	}
	var schema string
	if err := db.QueryRow(`
		SELECT n.nspname FROM pg_extension e
		JOIN pg_namespace n ON n.oid = e.extnamespace
		WHERE e.extname = 'unaccent'
	`).Scan(&schema); err != nil {
		slog.Warn("unaccent extension schema unresolved; item search will not fold accents",
			slog.String("component", "database"), slog.Any("error", err))
		return "lower($1)"
	}
	return fmt.Sprintf("lower(%s.unaccent($1))", pq.QuoteIdentifier(schema))
}

// applyItemSearchIndexPostgres builds the GIN index over item title and
// description. It is created concurrently so a large items table is not locked
// for the duration of the build. Accent folding is enabled when the unaccent
// extension is installable; otherwise the same immutable wrapper degrades to
// lowercasing only, keeping the index and query expressions identical.
func applyItemSearchIndexPostgres(db Database) error {
	body := itemSearchUnaccentBody(db)
	if _, err := db.Exec(`CREATE OR REPLACE FUNCTION ws_unaccent(text) RETURNS text
		LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$ SELECT ` + body + ` $$`); err != nil {
		return fmt.Errorf("create ws_unaccent: %w", err)
	}

	// Drop an invalid leftover from a previously failed concurrent build;
	// CREATE INDEX CONCURRENTLY IF NOT EXISTS would otherwise keep it.
	var invalid int
	if err := db.QueryRow(`
		SELECT COUNT(*) FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = ? AND n.nspname = current_schema() AND NOT i.indisvalid
	`, itemSearchIndexName).Scan(&invalid); err != nil {
		return fmt.Errorf("check item search index: %w", err)
	}
	if invalid > 0 {
		if _, err := db.Exec(`DROP INDEX IF EXISTS ` + itemSearchIndexName); err != nil {
			return fmt.Errorf("drop invalid item search index: %w", err)
		}
	}

	indexSQL := fmt.Sprintf(
		`CREATE INDEX CONCURRENTLY IF NOT EXISTS %s ON items USING gin (to_tsvector('simple', %s))`,
		itemSearchIndexName, itemSearchExpression,
	)
	if _, err := db.Exec(indexSQL); err != nil {
		return fmt.Errorf("create item search index: %w", err)
	}
	return nil
}

// applyAssetReportsWorkspacePinned backfills form-mode asset reports that have
// no workspace and changes the asset_reports FKs so a workspace delete removes
// the report (CASCADE) and an item-type delete is refused (RESTRICT) instead of
// silently unpinning the report.
func applyAssetReportsWorkspacePinned(db Database) error {
	if err := backfillAssetReportWorkspaces(db); err != nil {
		return err
	}
	if db.GetDriverName() == driverPostgres {
		for _, constraint := range []string{"asset_reports_item_type_id_fkey", "asset_reports_workspace_id_fkey"} {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE asset_reports DROP CONSTRAINT IF EXISTS %q", constraint)); err != nil {
				return fmt.Errorf("drop asset_reports constraint %s: %w", constraint, err)
			}
		}
		if _, err := db.Exec(`
			ALTER TABLE asset_reports
				ADD CONSTRAINT asset_reports_item_type_id_fkey FOREIGN KEY (item_type_id) REFERENCES item_types(id) ON DELETE RESTRICT,
				ADD CONSTRAINT asset_reports_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE`); err != nil {
			return fmt.Errorf("pin asset_reports FKs: %w", err)
		}
		return nil
	}
	return rebuildAssetReportsWorkspacePinned(db)
}

// backfillAssetReportWorkspaces pins every form-mode asset report that has no
// workspace to the portal's first served workspace. A report whose channel
// serves no workspace stays NULL and is rejected at runtime rather than
// deleted.
func backfillAssetReportWorkspaces(db Database) error {
	rows, err := db.Query(`
		SELECT ar.id, COALESCE(c.config, '{}')
		FROM asset_reports ar
		JOIN channels c ON c.id = ar.channel_id
		WHERE ar.run_mode = 'form' AND ar.workspace_id IS NULL
	`)
	if err != nil {
		return fmt.Errorf("list unpinned asset reports: %w", err)
	}
	type unpinned struct {
		id         int
		configJSON string
	}
	var pending []unpinned
	for rows.Next() {
		var row unpinned
		if err := rows.Scan(&row.id, &row.configJSON); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan unpinned asset report: %w", err)
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate unpinned asset reports: %w", err)
	}
	_ = rows.Close()

	for _, row := range pending {
		var cfg struct {
			PortalWorkspaceIDs []int `json:"portal_workspace_ids"`
		}
		if err := json.Unmarshal([]byte(row.configJSON), &cfg); err != nil {
			return fmt.Errorf("parse channel config for asset report %d: %w", row.id, err)
		}
		if len(cfg.PortalWorkspaceIDs) == 0 {
			slog.Warn("asset report has no workspace to pin; leaving it unpinned",
				"component", "migrations", "asset_report_id", row.id)
			continue
		}
		if _, err := db.ExecWrite(`UPDATE asset_reports SET workspace_id = ? WHERE id = ?`, cfg.PortalWorkspaceIDs[0], row.id); err != nil {
			return fmt.Errorf("pin asset report %d: %w", row.id, err)
		}
	}
	return nil
}

// rebuildAssetReportsWorkspacePinned rebuilds asset_reports for SQLite, which
// cannot alter a foreign-key action in place.
func rebuildAssetReportsWorkspacePinned(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin asset_reports rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE asset_reports_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel_id INTEGER NOT NULL,
			asset_set_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			description TEXT DEFAULT '',
			cql_query TEXT DEFAULT '',
			icon TEXT DEFAULT 'Table2',
			color TEXT DEFAULT '#6b7280',
			display_order INTEGER DEFAULT 0,
			is_active BOOLEAN DEFAULT TRUE,
			column_config TEXT DEFAULT NULL,
			visibility_group_ids TEXT DEFAULT NULL,
			visibility_org_ids TEXT DEFAULT NULL,
			run_mode TEXT NOT NULL DEFAULT 'direct',
			item_type_id INTEGER DEFAULT NULL,
			workspace_id INTEGER DEFAULT NULL,
			config TEXT DEFAULT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (channel_id) REFERENCES channels(id) ON DELETE CASCADE,
			FOREIGN KEY (asset_set_id) REFERENCES asset_management_sets(id) ON DELETE CASCADE,
			FOREIGN KEY (item_type_id) REFERENCES item_types(id) ON DELETE RESTRICT,
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE
		)`,
		`INSERT INTO asset_reports_migration (id, channel_id, asset_set_id, name, description, cql_query, icon, color, display_order, is_active, column_config, visibility_group_ids, visibility_org_ids, run_mode, item_type_id, workspace_id, config, created_at, updated_at)
			SELECT id, channel_id, asset_set_id, name, description, cql_query, icon, color, display_order, is_active, column_config, visibility_group_ids, visibility_org_ids, run_mode, item_type_id, workspace_id, config, created_at, updated_at FROM asset_reports`,
		`DROP TABLE asset_reports`,
		`ALTER TABLE asset_reports_migration RENAME TO asset_reports`,
		`CREATE INDEX IF NOT EXISTS idx_asset_reports_channel_id ON asset_reports(channel_id)`,
		`CREATE INDEX IF NOT EXISTS idx_asset_reports_asset_set_id ON asset_reports(asset_set_id)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild asset_reports: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit asset_reports rebuild: %w", err)
	}
	return nil
}

// applyRequestTypeWorkspacePinned removes the implicit "first served
// workspace" fallback for request types. It backfills legacy NULL routes from
// the channel's configured workspaces and changes the workspace FK from
// ON DELETE SET NULL to ON DELETE CASCADE so deleting a workspace can never
// leave a route unpinned. A route whose channel serves no workspace is left
// NULL and rejected at runtime rather than deleted.
func applyRequestTypeWorkspacePinned(db Database) error {
	if err := backfillRequestTypeWorkspaces(db); err != nil {
		return err
	}
	if db.GetDriverName() == driverPostgres {
		var constraintName string
		err := db.QueryRow(`SELECT conname FROM pg_constraint
			WHERE conrelid = 'request_types'::regclass AND contype = 'f'
				AND pg_get_constraintdef(oid) LIKE '%workspace_id%'`).Scan(&constraintName)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("find request_types workspace constraint: %w", err)
		}
		if constraintName != "" {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE request_types DROP CONSTRAINT %q", constraintName)); err != nil {
				return fmt.Errorf("drop request_types workspace constraint: %w", err)
			}
		}
		if _, err := db.Exec(`ALTER TABLE request_types ADD CONSTRAINT request_types_workspace_id_fkey
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE`); err != nil {
			return fmt.Errorf("cascade request_types workspace: %w", err)
		}
		return nil
	}
	return rebuildRequestTypesWorkspacePinned(db)
}

// backfillRequestTypeWorkspaces assigns a concrete workspace to every legacy
// NULL route that can have one. A single-workspace channel is unambiguous; a
// multi-workspace channel keeps today's behavior by pinning the first
// configured workspace. A route whose channel serves no workspace stays NULL
// and is rejected at runtime instead of being deleted.
func backfillRequestTypeWorkspaces(db Database) error {
	rows, err := db.Query(`
		SELECT rt.id, c.type, COALESCE(c.config, '{}')
		FROM request_types rt
		JOIN channels c ON c.id = rt.channel_id
		WHERE rt.workspace_id IS NULL
	`)
	if err != nil {
		return fmt.Errorf("list unpinned request types: %w", err)
	}
	type unpinned struct {
		id          int
		channelType string
		configJSON  string
	}
	var pending []unpinned
	for rows.Next() {
		var row unpinned
		if err := rows.Scan(&row.id, &row.channelType, &row.configJSON); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan unpinned request type: %w", err)
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate unpinned request types: %w", err)
	}
	_ = rows.Close()

	for _, row := range pending {
		var cfg struct {
			PortalWorkspaceIDs []int `json:"portal_workspace_ids"`
			FormWorkspaceIDs   []int `json:"form_workspace_ids"`
		}
		if err := json.Unmarshal([]byte(row.configJSON), &cfg); err != nil {
			return fmt.Errorf("parse channel config for request type %d: %w", row.id, err)
		}
		served := cfg.PortalWorkspaceIDs
		if row.channelType == "form" {
			served = cfg.FormWorkspaceIDs
		}
		if len(served) == 0 {
			slog.Warn("request type has no workspace to pin; leaving it unpinned",
				"component", "migrations", "request_type_id", row.id)
			continue
		}
		if _, err := db.ExecWrite(`UPDATE request_types SET workspace_id = ? WHERE id = ?`, served[0], row.id); err != nil {
			return fmt.Errorf("pin request type %d: %w", row.id, err)
		}
	}
	return nil
}

// rebuildRequestTypesWorkspacePinned rebuilds request_types for SQLite, which
// cannot alter a foreign-key action in place.
func rebuildRequestTypesWorkspacePinned(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin request_types rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE request_types_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			description TEXT DEFAULT '',
			item_type_id INTEGER NOT NULL,
			icon TEXT DEFAULT 'FileText',
			color TEXT DEFAULT '#6b7280',
			display_order INTEGER DEFAULT 0,
			is_active BOOLEAN DEFAULT TRUE,
			config TEXT DEFAULT NULL,
			visibility_group_ids TEXT DEFAULT NULL,
			visibility_org_ids TEXT DEFAULT NULL,
			workspace_id INTEGER DEFAULT NULL,
			title_template TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT '',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (channel_id) REFERENCES channels(id) ON DELETE CASCADE,
			FOREIGN KEY (item_type_id) REFERENCES item_types(id) ON DELETE RESTRICT,
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE
		)`,
		`INSERT INTO request_types_migration (id, channel_id, name, description, item_type_id, icon, color, display_order, is_active, config, visibility_group_ids, visibility_org_ids, workspace_id, title_template, kind, created_at, updated_at)
			SELECT id, channel_id, name, description, item_type_id, icon, color, display_order, is_active, config, visibility_group_ids, visibility_org_ids, workspace_id, title_template, kind, created_at, updated_at FROM request_types`,
		`DROP TABLE request_types`,
		`ALTER TABLE request_types_migration RENAME TO request_types`,
		`CREATE INDEX IF NOT EXISTS idx_request_types_name ON request_types(name)`,
		`CREATE INDEX IF NOT EXISTS idx_request_types_display_order ON request_types(display_order)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild request_types: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit request_types rebuild: %w", err)
	}
	return nil
}

// checkEmailTrackingCompletedBackfill reports whether the completed_at backfill
// has nothing left to do. A fresh install (empty table) and an already-migrated
// database both return true, so the UPDATE only runs on an upgrade that still
// has legacy rows. The predicate mirrors the UPDATE exactly.
func checkEmailTrackingCompletedBackfill(db Database) (bool, error) {
	stale := "datetime('now', '-1 hour')"
	if db.GetDriverName() == driverPostgres {
		stale = "NOW() - INTERVAL '1 hour'"
	}
	var pending int
	err := db.QueryRow(`
		SELECT COUNT(*) FROM email_message_tracking
		WHERE completed_at IS NULL
		  AND rate_limited_at IS NULL
		  AND (item_id IS NOT NULL
		       OR comment_id IS NOT NULL
		       OR processed_at < ` + stale + `)
	`).Scan(&pending)
	if err != nil {
		return false, err
	}
	return pending == 0, nil
}

// checkNotificationDigestLinksMigration reports the migration as already
// applied when the digest template already renders the action URL. Trivially
// true on fresh installs, where the table is empty at migration time.
func checkNotificationDigestLinksMigration(db Database) (bool, error) {
	var stale int
	err := db.QueryRow(`
		SELECT COUNT(*) FROM notification_templates
		WHERE name = 'notification_batch' AND content NOT LIKE '%ActionURL%'
	`).Scan(&stale)
	if err != nil {
		return false, err
	}
	return stale == 0, nil
}

// notificationDigestLinksMigration rewrites the shipped digest template so the
// action URL the sender now provides becomes a clickable link. Each REPLACE is
// scoped to the exact shipped markup, so admin edits elsewhere survive and
// re-running is a no-op.
const notificationDigestLinksMigration = `
UPDATE notification_templates
SET content = REPLACE(
    REPLACE(
        content,
        '<div style="font-weight:600;font-size:14px;color:#0f172a;margin-bottom:4px;">{{.Title}}</div>',
        '<div style="font-weight:600;font-size:14px;color:#0f172a;margin-bottom:4px;">{{if .ActionURL}}<a href="{{.ActionURL}}" style="color:#0f172a;text-decoration:none;">{{.Title}}</a>{{else}}{{.Title}}{{end}}</div>'
    ),
    '<div style="font-size:12px;color:#9ca3af;margin-top:8px;">{{.FormattedTime}}</div>
</td>',
    '<div style="font-size:12px;color:#9ca3af;margin-top:8px;">{{.FormattedTime}}</div>{{if .ActionURL}}<div style="font-size:13px;margin-top:8px;"><a href="{{.ActionURL}}" style="color:#2874bb;text-decoration:underline;">View in Windshift</a></div>{{end}}
</td>'
)
WHERE name = 'notification_batch';
UPDATE notification_templates
SET text_body = REPLACE(
    text_body,
    '  {{.FormattedTime}}

{{end}}',
    '  {{.FormattedTime}}{{if .ActionURL}}
  View: {{.ActionURL}}{{end}}

{{end}}'
)
WHERE name = 'notification_batch';
`

// checkPortalReplyMarkdownMigration reports the migration as already applied
// when the portal reply template no longer renders raw {{.Content}}. Trivially
// true on fresh installs, where the table is empty at migration time.
func checkPortalReplyMarkdownMigration(db Database) (bool, error) {
	var stale int
	err := db.QueryRow(`
		SELECT COUNT(*) FROM notification_templates
		WHERE name = 'portal_reply' AND content LIKE '%{{.Content}}%'
	`).Scan(&stale)
	if err != nil {
		return false, err
	}
	return stale == 0, nil
}

// portalReplyMarkdownCSS styles the rendered Markdown block for email clients.
// Kept quote-free so it embeds cleanly in the migration's SQL string literal.
const portalReplyMarkdownCSS = `<style>
.ws-md p{margin:0 0 12px;}
.ws-md p:last-child{margin-bottom:0;}
.ws-md a{color:#2874bb;text-decoration:underline;}
.ws-md h1,.ws-md h2,.ws-md h3{margin:16px 0 8px;color:#0f172a;}
.ws-md ul,.ws-md ol{margin:0 0 12px;padding-left:22px;}
.ws-md li{margin:0 0 4px;}
.ws-md table{border-collapse:collapse;width:100%;margin:0 0 12px;}
.ws-md th,.ws-md td{border:1px solid #d1d5db;padding:6px 10px;text-align:left;vertical-align:top;}
.ws-md th{background:#f3f4f6;font-weight:600;}
.ws-md code{font-family:ui-monospace,monospace;font-size:13px;background:#f3f4f6;padding:1px 4px;border-radius:3px;}
.ws-md pre{background:#f3f4f6;padding:12px;border-radius:6px;overflow-x:auto;}
.ws-md pre code{background:none;padding:0;}
.ws-md blockquote{margin:0 0 12px;padding:0 12px;border-left:3px solid #d1d5db;color:#4b5563;}
</style>`

// portalReplyMarkdownMigration switches the shipped portal reply template to
// render Markdown as HTML, and injects the matching styles into templates that
// predate the shared shell's <style> block. Both statements are idempotent and
// scoped so admin edits elsewhere survive.
const portalReplyMarkdownMigration = `
UPDATE notification_templates
SET content = REPLACE(content, '<title>{{.Subject}}</title>', '<title>{{.Subject}}</title>` + portalReplyMarkdownCSS + `')
WHERE content LIKE '%<title>{{.Subject}}</title>%' AND content NOT LIKE '%ws-md table%';
UPDATE notification_templates
SET content = REPLACE(REPLACE(content, '{{.Content}}', '{{markdown .Content}}'), 'white-space:pre-wrap;', '')
WHERE name = 'portal_reply';
`

// checkTransactionalEmailCopyMigration reports the migration as already applied
// when no shipped template still carries the old copy. Trivially true on fresh
// installs, where the table is empty at migration time (templates are seeded
// afterwards).
func checkTransactionalEmailCopyMigration(db Database) (bool, error) {
	var stale int
	err := db.QueryRow(`
		SELECT COUNT(*) FROM notification_templates
		WHERE (name IN ('magic_link', 'approval_requested') AND (content LIKE '%valid for 15 minutes%' OR text_body LIKE '%valid for 15 minutes%'))
		   OR (name = 'email_verification' AND (content LIKE '%expires in 24 hours%' OR text_body LIKE '%expires in 24 hours%'))
		   OR (name = 'invitation' AND (content LIKE '%expires in 7 days%' OR text_body LIKE '%expires in 7 days%'))
		   OR (name = 'portal_reply' AND content LIKE '%please do not reply%')
	`).Scan(&stale)
	if err != nil {
		return false, err
	}
	return stale == 0, nil
}

// transactionalEmailCopyMigration rewrites the shipped transactional email copy
// in place. Each REPLACE targets only the exact phrase the default used to
// contain, so admin edits to other parts of a template survive and re-running is
// a no-op. Templates that no longer carry the phrase are left untouched.
const transactionalEmailCopyMigration = `
UPDATE notification_templates SET content = REPLACE(content, 'The link is valid for 15 minutes.', 'The link is valid for {{.ExpiresIn}}.'), text_body = REPLACE(text_body, 'The link is valid for 15 minutes:', 'The link is valid for {{.ExpiresIn}}:') WHERE name = 'magic_link';
UPDATE notification_templates SET content = REPLACE(content, 'The link is valid for 15 minutes.', 'The link is valid for {{.ExpiresIn}}.'), text_body = REPLACE(text_body, 'The link is valid for 15 minutes:', 'The link is valid for {{.ExpiresIn}}:') WHERE name = 'approval_requested';
UPDATE notification_templates SET content = REPLACE(content, 'This link expires in 24 hours.', 'This link expires in {{.ExpiresIn}}.'), text_body = REPLACE(text_body, 'This link expires in 24 hours.', 'This link expires in {{.ExpiresIn}}.') WHERE name = 'email_verification';
UPDATE notification_templates SET content = REPLACE(content, 'This invitation expires in 7 days.', 'This invitation expires in {{.ExpiresIn}}.'), text_body = REPLACE(text_body, 'This invitation expires in 7 days.', 'This invitation expires in {{.ExpiresIn}}.') WHERE name = 'invitation';
UPDATE notification_templates SET content = REPLACE(content, 'This is an automated email — please do not reply.', 'You''re receiving this because you have an open request with us.') WHERE name = 'portal_reply';
`

// viewSettingsToolsBackfillIDs lists the workspace tools ids as they existed
// when the migration shipped. The list is deliberately frozen: later id
// additions must not change what this one-time backfill does.
var viewSettingsToolsBackfillIDs = []string{
	"queue", "agents", "iterations", "milestones", "analytics", "actions", "pages",
}

// checkViewSettingsToolsBackfill reports the migration as already applied
// when no workspace-scope override lacks the tools ids — trivially true on
// fresh installs, where no board configuration rows exist yet.
func checkViewSettingsToolsBackfill(db Database) (bool, error) {
	rows, err := db.Query(
		`SELECT view_settings FROM board_configurations WHERE workspace_id IS NOT NULL AND view_settings IS NOT NULL`,
	)
	if err != nil {
		return false, fmt.Errorf("read board configuration view settings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return false, fmt.Errorf("scan view settings: %w", err)
		}
		var settings struct {
			EnabledViews *[]string `json:"enabled_views"`
		}
		if err := json.Unmarshal([]byte(raw), &settings); err != nil {
			continue
		}
		if settings.EnabledViews == nil || len(*settings.EnabledViews) == 0 {
			continue
		}
		needsBackfill := !slices.ContainsFunc(*settings.EnabledViews, func(id string) bool {
			return slices.Contains(viewSettingsToolsBackfillIDs, id)
		})
		if needsBackfill {
			return false, nil
		}
	}
	return rows.Err() == nil, rows.Err()
}

// applyViewSettingsToolsBackfill appends the tools ids to workspace-scope
// view-visibility overrides that predate toggleable tools entries. Such
// overrides can only hold the six collection views; without the backfill the
// tools entries would read as deliberately disabled. Idempotent: rows that
// already name any tools id are left alone.
func applyViewSettingsToolsBackfill(db Database) error {
	rows, err := db.Query(
		`SELECT id, view_settings FROM board_configurations WHERE workspace_id IS NOT NULL AND view_settings IS NOT NULL`,
	)
	if err != nil {
		return fmt.Errorf("read board configuration view settings: %w", err)
	}
	defer rows.Close()

	type backfill struct {
		id   int
		next string
	}
	var updates []backfill
	for rows.Next() {
		var id int
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return fmt.Errorf("scan view settings: %w", err)
		}
		var settings struct {
			EnabledViews *[]string `json:"enabled_views"`
		}
		if err := json.Unmarshal([]byte(raw), &settings); err != nil {
			// Unreadable legacy payload: read-side normalization already
			// tolerates it, so there is nothing to backfill.
			continue
		}
		if settings.EnabledViews == nil || len(*settings.EnabledViews) == 0 {
			continue
		}
		hasTools := slices.ContainsFunc(*settings.EnabledViews, func(id string) bool {
			return slices.Contains(viewSettingsToolsBackfillIDs, id)
		})
		if hasTools {
			continue
		}
		merged := append(slices.Clone(*settings.EnabledViews), viewSettingsToolsBackfillIDs...)
		out, err := json.Marshal(struct {
			EnabledViews []string `json:"enabled_views"`
		}{merged})
		if err != nil {
			return fmt.Errorf("marshal backfilled view settings: %w", err)
		}
		updates = append(updates, backfill{id: id, next: string(out)})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate view settings: %w", err)
	}
	for _, u := range updates {
		if _, err := db.Exec(
			`UPDATE board_configurations SET view_settings = ? WHERE id = ?`, u.next, u.id,
		); err != nil {
			return fmt.Errorf("backfill view settings for configuration %d: %w", u.id, err)
		}
	}
	return nil
}

func applySQLiteEmailReplyOutboxPerRecipient(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin email_reply_outbox rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE email_reply_outbox_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			comment_id INTEGER NOT NULL,
			channel_id INTEGER NOT NULL,
			item_id INTEGER NOT NULL,
			to_email TEXT NOT NULL,
			to_name TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL,
			html_body TEXT NOT NULL,
			text_body TEXT NOT NULL,
			message_id TEXT NOT NULL,
			in_reply_to TEXT NOT NULL DEFAULT '',
			references_json TEXT NOT NULL DEFAULT '[]',
			from_email TEXT NOT NULL,
			from_name TEXT NOT NULL DEFAULT '',
			attempt_count INTEGER NOT NULL DEFAULT 0,
			next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			lease_owner TEXT,
			last_error TEXT,
			delivered_at DATETIME,
			discarded_at DATETIME,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (comment_id) REFERENCES comments(id) ON DELETE CASCADE,
			FOREIGN KEY (channel_id) REFERENCES channels(id) ON DELETE CASCADE,
			FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
		)`,
		`INSERT INTO email_reply_outbox_migration (
			id, comment_id, channel_id, item_id, to_email, to_name, subject, html_body, text_body,
			message_id, in_reply_to, references_json, from_email, from_name, attempt_count,
			next_attempt_at, lease_owner, last_error, delivered_at, discarded_at, created_at, updated_at
		)
		SELECT id, comment_id, channel_id, item_id, to_email, to_name, subject, html_body, text_body,
			message_id, in_reply_to, references_json, from_email, from_name, attempt_count,
			next_attempt_at, lease_owner, last_error, delivered_at, discarded_at, created_at, updated_at
		FROM email_reply_outbox`,
		`DROP TABLE email_reply_outbox`,
		`ALTER TABLE email_reply_outbox_migration RENAME TO email_reply_outbox`,
		`CREATE INDEX idx_email_reply_outbox_pending ON email_reply_outbox(delivered_at, next_attempt_at)`,
		`CREATE UNIQUE INDEX uq_email_reply_outbox_comment_recipient ON email_reply_outbox(comment_id, to_email)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild email_reply_outbox: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit email_reply_outbox rebuild: %w", err)
	}
	return nil
}

// applySQLiteEmailReplyOutboxConfirmation rebuilds email_reply_outbox with a
// nullable comment_id, a kind discriminator, and the partial unique indexes
// that keep replies and intake receipts idempotent (WI-1769). SQLite cannot
// drop a NOT NULL constraint in place, so the rows are copied into a fresh
// table and swapped. Existing rows are comment replies.
func applySQLiteEmailReplyOutboxConfirmation(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin email_reply_outbox confirmation rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE email_reply_outbox_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL DEFAULT 'reply',
			comment_id INTEGER,
			channel_id INTEGER NOT NULL,
			item_id INTEGER NOT NULL,
			to_email TEXT NOT NULL,
			to_name TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL,
			html_body TEXT NOT NULL,
			text_body TEXT NOT NULL,
			message_id TEXT NOT NULL,
			in_reply_to TEXT NOT NULL DEFAULT '',
			references_json TEXT NOT NULL DEFAULT '[]',
			from_email TEXT NOT NULL,
			from_name TEXT NOT NULL DEFAULT '',
			reply_to_email TEXT NOT NULL DEFAULT '',
			reply_to_name TEXT NOT NULL DEFAULT '',
			attempt_count INTEGER NOT NULL DEFAULT 0,
			next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			lease_owner TEXT,
			last_error TEXT,
			delivered_at DATETIME,
			discarded_at DATETIME,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (comment_id) REFERENCES comments(id) ON DELETE CASCADE,
			FOREIGN KEY (channel_id) REFERENCES channels(id) ON DELETE CASCADE,
			FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
		)`,
		`INSERT INTO email_reply_outbox_migration (
			id, kind, comment_id, channel_id, item_id, to_email, to_name, subject, html_body, text_body,
			message_id, in_reply_to, references_json, from_email, from_name, reply_to_email, reply_to_name,
			attempt_count, next_attempt_at, lease_owner, last_error, delivered_at, discarded_at, created_at, updated_at
		)
		SELECT id, 'reply', comment_id, channel_id, item_id, to_email, to_name, subject, html_body, text_body,
			message_id, in_reply_to, references_json, from_email, from_name, reply_to_email, reply_to_name,
			attempt_count, next_attempt_at, lease_owner, last_error, delivered_at, discarded_at, created_at, updated_at
		FROM email_reply_outbox`,
		`DROP TABLE email_reply_outbox`,
		`ALTER TABLE email_reply_outbox_migration RENAME TO email_reply_outbox`,
		`CREATE INDEX idx_email_reply_outbox_pending ON email_reply_outbox(delivered_at, next_attempt_at)`,
		`CREATE UNIQUE INDEX uq_email_reply_outbox_comment_recipient ON email_reply_outbox(comment_id, to_email) WHERE comment_id IS NOT NULL`,
		`CREATE UNIQUE INDEX uq_email_reply_outbox_confirmation ON email_reply_outbox(item_id) WHERE kind = 'intake_confirmation'`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild email_reply_outbox for confirmations: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit email_reply_outbox confirmation rebuild: %w", err)
	}
	return nil
}

// applySQLiteItemHistoryPortalActors rebuilds item_history with a nullable
// user_id plus the actor_kind / actor_portal_customer_id columns. SQLite
// cannot drop a NOT NULL constraint in place, so the rows are copied into a
// fresh table and swapped. Existing rows all had a user actor, so they keep
// user_id and the default actor_kind 'user'.
func applySQLiteItemHistoryPortalActors(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin item_history rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE item_history_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			item_id INTEGER NOT NULL,
			user_id INTEGER,
			actor_kind TEXT NOT NULL DEFAULT 'user',
			actor_portal_customer_id INTEGER,
			changed_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			field_name TEXT NOT NULL,
			old_value TEXT,
			new_value TEXT,
			FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE RESTRICT,
			FOREIGN KEY (actor_portal_customer_id) REFERENCES portal_customers(id) ON DELETE SET NULL
		)`,
		`INSERT INTO item_history_migration (id, item_id, user_id, actor_kind, changed_at, field_name, old_value, new_value)
			SELECT id, item_id, user_id, 'user', changed_at, field_name, old_value, new_value FROM item_history`,
		`DROP TABLE item_history`,
		`ALTER TABLE item_history_migration RENAME TO item_history`,
		`CREATE INDEX idx_item_history_item_id_changed_at ON item_history(item_id, changed_at DESC)`,
		`CREATE INDEX idx_item_history_current_status_latest
			ON item_history(item_id, new_value, changed_at DESC)
			WHERE field_name = 'status_id'`,
		`CREATE INDEX idx_item_history_user_id ON item_history(user_id)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild item_history: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit item_history rebuild: %w", err)
	}

	return nil
}

func applySQLiteSSOAttributeMappingDefault(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin SSO provider rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE sso_providers_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			slug TEXT UNIQUE NOT NULL,
			name TEXT NOT NULL,
			provider_type TEXT NOT NULL DEFAULT 'oidc',
			enabled BOOLEAN DEFAULT FALSE,
			is_default BOOLEAN DEFAULT FALSE,
			issuer_url TEXT,
			client_id TEXT,
			client_secret_encrypted TEXT,
			scopes TEXT DEFAULT 'openid email profile',
			auto_provision_users BOOLEAN DEFAULT FALSE,
			require_verified_email BOOLEAN DEFAULT TRUE,
			attribute_mapping TEXT DEFAULT '{"email":"email","name":"name","given_name":"given_name","family_name":"family_name","username":"preferred_username","email_verified":"email_verified"}',
			saml_idp_metadata_url TEXT,
			saml_idp_sso_url TEXT,
			saml_idp_certificate TEXT,
			saml_sp_entity_id TEXT,
			saml_sign_requests BOOLEAN DEFAULT FALSE,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`INSERT INTO sso_providers_migration (
			id, slug, name, provider_type, enabled, is_default,
			issuer_url, client_id, client_secret_encrypted, scopes,
			auto_provision_users, require_verified_email, attribute_mapping,
			saml_idp_metadata_url, saml_idp_sso_url, saml_idp_certificate,
			saml_sp_entity_id, saml_sign_requests, created_at, updated_at
		) SELECT
			id, slug, name, provider_type, enabled, is_default,
			issuer_url, client_id, client_secret_encrypted, scopes,
			auto_provision_users, require_verified_email, attribute_mapping,
			saml_idp_metadata_url, saml_idp_sso_url, saml_idp_certificate,
			saml_sp_entity_id, saml_sign_requests, created_at, updated_at
		FROM sso_providers`,
		`DROP TABLE sso_providers`,
		`ALTER TABLE sso_providers_migration RENAME TO sso_providers`,
		`CREATE INDEX idx_sso_providers_slug ON sso_providers(slug)`,
		`CREATE INDEX idx_sso_providers_enabled ON sso_providers(enabled)`,
		`CREATE INDEX idx_sso_providers_default ON sso_providers(is_default)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild sso_providers: %w", err)
		}
	}

	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("check foreign keys after SSO provider rebuild: %w", err)
	}
	if rows.Next() {
		var table, parent string
		var rowID any
		var foreignKeyID int
		if err := rows.Scan(&table, &rowID, &parent, &foreignKeyID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read foreign key violation after SSO provider rebuild: %w", err)
		}
		_ = rows.Close()
		return fmt.Errorf("foreign key violation after SSO provider rebuild: table %s row %v references %s constraint %d", table, rowID, parent, foreignKeyID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("check foreign keys after SSO provider rebuild: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close foreign key check after SSO provider rebuild: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SSO provider rebuild: %w", err)
	}

	return nil
}

// checkIntakeSplitMigration reports whether the intake split has been applied.
func checkIntakeSplitMigration(db Database) (bool, error) {
	var tableCheck, trackingCol, itemsCol string
	if db.GetDriverName() == driverPostgres {
		tableCheck = pgTableCheck("intakes")
		trackingCol = pgColumnCheck("email_message_tracking", "intake_id")
		itemsCol = pgColumnCheck("items", "intake_id")
	} else {
		tableCheck = sqliteTableCheck("intakes")
		trackingCol = sqliteColumnCheck("email_message_tracking", "intake_id")
		itemsCol = sqliteColumnCheck("items", "intake_id")
	}
	for _, q := range []string{tableCheck, trackingCol, itemsCol} {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			return false, err
		}
		if n == 0 {
			return false, nil
		}
	}
	return true, nil
}

const intakesTableSQLite = `CREATE TABLE IF NOT EXISTS intakes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	mailbox_id INTEGER NOT NULL,
	folder TEXT NOT NULL DEFAULT 'INBOX',
	target_type TEXT NOT NULL,
	target_id INTEGER NOT NULL,
	request_type_id INTEGER,
	item_type_id INTEGER,
	rate_limit_per_hour INTEGER,
	processing_disposition TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'enabled',
	created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (mailbox_id) REFERENCES channels(id) ON DELETE CASCADE
)`

const intakesTablePostgres = `CREATE TABLE IF NOT EXISTS intakes (
	id SERIAL PRIMARY KEY,
	mailbox_id INTEGER NOT NULL,
	folder TEXT NOT NULL DEFAULT 'INBOX',
	target_type TEXT NOT NULL,
	target_id INTEGER NOT NULL,
	request_type_id INTEGER,
	item_type_id INTEGER,
	rate_limit_per_hour INTEGER,
	processing_disposition TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'enabled',
	created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
	updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (mailbox_id) REFERENCES channels(id) ON DELETE CASCADE
)`

const intakeStateTableSQLite = `CREATE TABLE IF NOT EXISTS email_intake_state (
	intake_id INTEGER PRIMARY KEY,
	last_uid INTEGER DEFAULT 0,
	uid_validity INTEGER DEFAULT 0,
	failed_message_uid INTEGER NOT NULL DEFAULT 0,
	failed_message_uid_validity INTEGER NOT NULL DEFAULT 0,
	failed_message_count INTEGER NOT NULL DEFAULT 0,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (intake_id) REFERENCES intakes(id) ON DELETE CASCADE
)`

const intakeStateTablePostgres = `CREATE TABLE IF NOT EXISTS email_intake_state (
	intake_id INTEGER PRIMARY KEY,
	last_uid INTEGER DEFAULT 0,
	uid_validity BIGINT DEFAULT 0,
	failed_message_uid INTEGER NOT NULL DEFAULT 0,
	failed_message_uid_validity BIGINT NOT NULL DEFAULT 0,
	failed_message_count INTEGER NOT NULL DEFAULT 0,
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (intake_id) REFERENCES intakes(id) ON DELETE CASCADE
)`

// applyIntakeSplitMigration creates the intake tables, adds provenance columns,
// and mints one intake per existing email channel from its routing config. The
// legacy routing fields stay in the channel config but are no longer read; the
// watermark moves to the per-intake state.
func applyIntakeSplitMigration(db Database) error {
	statements := make([]string, 0, 7)
	if db.GetDriverName() == driverPostgres {
		statements = append(statements,
			intakesTablePostgres,
			intakeStateTablePostgres,
			`ALTER TABLE email_message_tracking ADD COLUMN IF NOT EXISTS intake_id INTEGER`,
			`ALTER TABLE items ADD COLUMN IF NOT EXISTS intake_id INTEGER`,
		)
	} else {
		statements = append(statements,
			intakesTableSQLite,
			intakeStateTableSQLite,
			`ALTER TABLE email_message_tracking ADD COLUMN intake_id INTEGER`,
			`ALTER TABLE items ADD COLUMN intake_id INTEGER`,
		)
	}
	statements = append(statements,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_intakes_mailbox_folder ON intakes(mailbox_id, folder)`,
		`CREATE INDEX IF NOT EXISTS idx_intakes_target ON intakes(target_type, target_id)`,
		`CREATE INDEX IF NOT EXISTS idx_items_intake_id ON items(intake_id)`,
	)
	for _, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("intake split ddl: %w", err)
		}
	}
	return backfillIntakesFromChannels(db)
}

// applyIntakeWorkspacePortalMigration reshapes intakes from the
// portal-XOR-workspace target into explicit workspace routing plus an optional
// portal link. Existing rows are preserved: workspace intakes keep their target
// workspace, and portal intakes keep the portal while gaining the workspace and
// item type their system Email request type already resolved. The apply is
// idempotent so a partial run can be retried without a transaction.
func applyIntakeWorkspacePortalMigration(db Database) error {
	pg := db.GetDriverName() == driverPostgres
	addColumn := func(column, typ string) error {
		if pg {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE intakes ADD COLUMN IF NOT EXISTS %s %s", column, typ)); err != nil {
				return fmt.Errorf("add intakes.%s: %w", column, err)
			}
			return nil
		}
		exists, err := intakeColumnExists(db, column)
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
		if _, err := db.Exec(fmt.Sprintf("ALTER TABLE intakes ADD COLUMN %s %s", column, typ)); err != nil {
			return fmt.Errorf("add intakes.%s: %w", column, err)
		}
		return nil
	}

	for _, col := range []struct{ name, typ string }{
		{"workspace_id", "INTEGER"},
		{"portal_channel_id", "INTEGER"},
		{"status_reason", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := addColumn(col.name, col.typ); err != nil {
			return err
		}
	}

	if err := backfillIntakeWorkspacePortal(db); err != nil {
		return err
	}

	if _, err := db.Exec(`DROP INDEX IF EXISTS idx_intakes_target`); err != nil {
		return fmt.Errorf("drop idx_intakes_target: %w", err)
	}
	for _, column := range []string{"target_type", "target_id"} {
		exists, err := intakeColumnExists(db, column)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if _, err := db.Exec("ALTER TABLE intakes DROP COLUMN " + column); err != nil {
			return fmt.Errorf("drop intakes.%s: %w", column, err)
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_intakes_portal ON intakes(portal_channel_id)`); err != nil {
		return fmt.Errorf("create idx_intakes_portal: %w", err)
	}
	return nil
}

// checkIntakeWorkspacePortalMigration reports whether the reshape is complete:
// the new columns exist and the legacy target columns are gone. A partial run
// leaves it false so the apply is retried instead of stamped.
func checkIntakeWorkspacePortalMigration(db Database) (bool, error) {
	workspace, err := intakeColumnExists(db, "workspace_id")
	if err != nil {
		return false, err
	}
	portal, err := intakeColumnExists(db, "portal_channel_id")
	if err != nil {
		return false, err
	}
	targetType, err := intakeColumnExists(db, "target_type")
	if err != nil {
		return false, err
	}
	targetID, err := intakeColumnExists(db, "target_id")
	if err != nil {
		return false, err
	}
	return workspace && portal && !targetType && !targetID, nil
}

func intakeColumnExists(db Database, column string) (bool, error) {
	var count int
	query := sqliteColumnCheck("intakes", column)
	if db.GetDriverName() == driverPostgres {
		query = pgColumnCheck("intakes", column)
	}
	if err := db.QueryRow(query).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// backfillIntakeWorkspacePortal copies the legacy target into the new columns.
// Workspace intakes keep their workspace; portal intakes keep the portal and
// inherit the workspace and item type of the portal's system Email request
// type. Rows that cannot be resolved are parked as needs_attention rather than
// silently dropped or routed somewhere wrong.
func backfillIntakeWorkspacePortal(db Database) error {
	rows, err := db.Query(`SELECT id, target_type, target_id FROM intakes`)
	if err != nil {
		return fmt.Errorf("list intakes for workspace/portal backfill: %w", err)
	}
	type legacyIntake struct {
		id         int
		targetType string
		targetID   int
	}
	var legacy []legacyIntake
	for rows.Next() {
		var in legacyIntake
		if err := rows.Scan(&in.id, &in.targetType, &in.targetID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan intake for workspace/portal backfill: %w", err)
		}
		legacy = append(legacy, in)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate intakes for workspace/portal backfill: %w", err)
	}
	_ = rows.Close()

	for _, in := range legacy {
		switch in.targetType {
		case "workspace":
			if _, err := db.ExecWrite(`UPDATE intakes SET workspace_id = ? WHERE id = ?`, in.targetID, in.id); err != nil {
				return fmt.Errorf("backfill workspace intake %d: %w", in.id, err)
			}
		case "portal":
			workspaceID, itemTypeID, ok := migrationLegacyPortalRouting(db, in.targetID)
			if !ok {
				if _, err := db.ExecWrite(`
					UPDATE intakes
					SET portal_channel_id = ?, status = 'needs_attention',
					    status_reason = 'Portal no longer resolves a workspace; re-point this intake'
					WHERE id = ?
				`, in.targetID, in.id); err != nil {
					return fmt.Errorf("flag portal intake %d: %w", in.id, err)
				}
				continue
			}
			if _, err := db.ExecWrite(`
				UPDATE intakes
				SET portal_channel_id = ?, workspace_id = ?, item_type_id = COALESCE(item_type_id, ?)
				WHERE id = ?
			`, in.targetID, workspaceID, itemTypeID, in.id); err != nil {
				return fmt.Errorf("backfill portal intake %d: %w", in.id, err)
			}
		default:
			if _, err := db.ExecWrite(`
				UPDATE intakes SET status = 'needs_attention',
					status_reason = 'Unknown legacy intake target; re-point this intake'
				WHERE id = ?
			`, in.id); err != nil {
				return fmt.Errorf("flag legacy intake %d: %w", in.id, err)
			}
		}
	}
	return nil
}

// migrationLegacyPortalRouting resolves the workspace and item type a legacy
// portal intake was routing to, preferring the portal's system Email request
// type and falling back to the portal's single served workspace default.
func migrationLegacyPortalRouting(db Database, portalID int) (workspaceID, itemTypeID int, ok bool) {
	var rtWorkspace, rtItemType sql.NullInt64
	err := db.QueryRow(`
		SELECT workspace_id, item_type_id FROM request_types
		WHERE channel_id = ? AND kind = 'email'
		ORDER BY id
		LIMIT 1
	`, portalID).Scan(&rtWorkspace, &rtItemType)
	if err == nil && rtWorkspace.Valid && rtItemType.Valid {
		return int(rtWorkspace.Int64), int(rtItemType.Int64), true
	}

	var configJSON string
	if err := db.QueryRow(`SELECT COALESCE(config, '{}') FROM channels WHERE id = ?`, portalID).Scan(&configJSON); err != nil {
		return 0, 0, false
	}
	var cfg struct {
		PortalWorkspaceIDs []int `json:"portal_workspace_ids"`
	}
	if json.Unmarshal([]byte(configJSON), &cfg) != nil || len(cfg.PortalWorkspaceIDs) != 1 {
		return 0, 0, false
	}
	itemType, err := migrationDefaultItemTypeForWorkspace(db, cfg.PortalWorkspaceIDs[0])
	if err != nil {
		return 0, 0, false
	}
	return cfg.PortalWorkspaceIDs[0], itemType, true
}

func migrationDefaultItemTypeForWorkspace(db Database, workspaceID int) (int, error) {
	var itemTypeID int
	err := db.QueryRow(`
		SELECT cs.default_item_type_id FROM configuration_sets cs
		INNER JOIN workspace_configuration_sets wcs ON cs.id = wcs.configuration_set_id
		INNER JOIN configuration_set_item_types csit
			ON csit.configuration_set_id = cs.id AND csit.item_type_id = cs.default_item_type_id
		WHERE wcs.workspace_id = ? AND cs.default_item_type_id IS NOT NULL
		ORDER BY cs.is_default DESC
		LIMIT 1
	`, workspaceID).Scan(&itemTypeID)
	if err != nil {
		err = db.QueryRow(`
			SELECT csit.item_type_id FROM configuration_set_item_types csit
			INNER JOIN workspace_configuration_sets wcs ON wcs.configuration_set_id = csit.configuration_set_id
			WHERE wcs.workspace_id = ?
			ORDER BY csit.item_type_id
			LIMIT 1
		`, workspaceID).Scan(&itemTypeID)
	}
	if err != nil {
		err = db.QueryRow(`SELECT id FROM item_types WHERE is_default = true ORDER BY id LIMIT 1`).Scan(&itemTypeID)
	}
	return itemTypeID, err
}

// backfillIntakesFromChannels creates one intake per inbound email channel and
// copies the channel's watermark into the new per-intake state so no mail is
// refetched.
func backfillIntakesFromChannels(db Database) error {
	rows, err := db.Query(`
		SELECT id, COALESCE(config, '{}') FROM channels
		WHERE type = 'email' AND direction = 'inbound'
	`)
	if err != nil {
		return fmt.Errorf("list email channels for intake backfill: %w", err)
	}
	type created struct {
		channelID int
		intakeID  int
	}
	type channelRow struct {
		channelID  int
		configJSON string
	}
	var channels []channelRow
	for rows.Next() {
		var cr channelRow
		if err := rows.Scan(&cr.channelID, &cr.configJSON); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan email channel for intake backfill: %w", err)
		}
		channels = append(channels, cr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate email channels for intake backfill: %w", err)
	}
	// Release the cursor before inserting intakes: holding it while the
	// write-returning query runs deadlocks PostgreSQL's shared pool.
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close email channels for intake backfill: %w", err)
	}
	var createdIntakes []created
	for _, cr := range channels {
		channelID, configJSON := cr.channelID, cr.configJSON
		var cfg struct {
			EmailConnectedPortalID     *int   `json:"email_connected_portal_id"`
			EmailWorkspaceID           int    `json:"email_workspace_id"`
			EmailItemTypeID            *int   `json:"email_item_type_id"`
			EmailMailbox               string `json:"email_mailbox"`
			EmailRateLimitPerHour      *int   `json:"email_rate_limit_per_hour"`
			EmailProcessingDisposition string `json:"email_processing_disposition"`
			EmailMarkAsRead            bool   `json:"email_mark_as_read"`
			EmailDeleteAfterProcess    bool   `json:"email_delete_after_process"`
		}
		if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
			continue
		}

		var targetType string
		var targetID int
		var itemTypeID *int
		switch {
		case cfg.EmailConnectedPortalID != nil:
			targetType = "portal"
			targetID = *cfg.EmailConnectedPortalID
		case cfg.EmailWorkspaceID > 0:
			targetType = "workspace"
			targetID = cfg.EmailWorkspaceID
			itemTypeID = cfg.EmailItemTypeID
		default:
			continue
		}
		folder := cfg.EmailMailbox
		if folder == "" {
			folder = "INBOX"
		}
		disposition := cfg.EmailProcessingDisposition
		if disposition == "" {
			switch {
			case cfg.EmailDeleteAfterProcess:
				disposition = "delete"
			case cfg.EmailMarkAsRead:
				disposition = "mark_read"
			default:
				disposition = "leave"
			}
		}

		var intakeID int
		err := db.QueryRowWrite(`
			INSERT INTO intakes (
				mailbox_id, folder, target_type, target_id, request_type_id, item_type_id,
				rate_limit_per_hour, processing_disposition, status, created_at, updated_at
			) VALUES (?, ?, ?, ?, NULL, ?, ?, ?, 'enabled', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
			RETURNING id
		`, channelID, folder, targetType, targetID, itemTypeID, cfg.EmailRateLimitPerHour, disposition).Scan(&intakeID)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("create intake for channel %d: %w", channelID, err)
		}
		createdIntakes = append(createdIntakes, created{channelID: channelID, intakeID: intakeID})
	}

	for _, c := range createdIntakes {
		if _, err := db.ExecWrite(`
			INSERT INTO email_intake_state (
				intake_id, last_uid, uid_validity,
				failed_message_uid, failed_message_uid_validity, failed_message_count,
				created_at, updated_at
			)
			SELECT ?, last_uid, uid_validity,
			       failed_message_uid, failed_message_uid_validity, failed_message_count,
			       CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
			FROM email_channel_state WHERE channel_id = ?
			ON CONFLICT(intake_id) DO NOTHING
		`, c.intakeID, c.channelID); err != nil {
			return fmt.Errorf("copy channel %d watermark to intake %d: %w", c.channelID, c.intakeID, err)
		}
	}

	// Provenance for already-ingested mail: attribute historical rows to the
	// single intake that now represents their channel.
	if _, err := db.ExecWrite(`
		UPDATE email_message_tracking SET intake_id = (
			SELECT i.id FROM intakes i WHERE i.mailbox_id = email_message_tracking.channel_id ORDER BY i.id LIMIT 1
		)
		WHERE intake_id IS NULL AND channel_id IN (SELECT id FROM channels WHERE type = 'email')
	`); err != nil {
		return fmt.Errorf("backfill tracking intake_id: %w", err)
	}
	if _, err := db.ExecWrite(`
		UPDATE items SET intake_id = (
			SELECT i.id FROM intakes i WHERE i.mailbox_id = items.channel_id ORDER BY i.id LIMIT 1
		)
		WHERE intake_id IS NULL AND channel_id IN (SELECT id FROM channels WHERE type = 'email')
	`); err != nil {
		return fmt.Errorf("backfill item intake_id: %w", err)
	}
	return nil
}

func (m Migration) checksum(driver string) string {
	var body string
	switch driver {
	case driverSQLite:
		body = m.SQLite
	case driverPostgres:
		body = m.Postgres
	}
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// runPendingMigrations applies catalog entries that aren't yet stamped in
// schema_migrations. For each pending migration: if its backend-specific
// Check predicate reports the effect is already present, the row is stamped
// without re-running the DDL (retroactive backfill); otherwise the DDL runs
// inside a transaction that ends with the stamp INSERT so the pair is
// atomic.
//
// Errors abort startup. There is no log-and-continue.
func runPendingMigrations(db Database, catalog []Migration) error {
	driver := db.GetDriverName()

	applied, err := loadAppliedMigrations(db)
	if err != nil {
		return fmt.Errorf("load applied migrations: %w", err)
	}

	for _, m := range catalog {
		if checksum, ok := applied[m.Version]; ok {
			expected := m.checksum(driver)
			if checksum != "" && checksum != expected && !m.ReconcileChecksum && !m.acceptsSuperseded(checksum) {
				return fmt.Errorf(
					"migration %s (%s): checksum mismatch: stored %s, expected %s",
					m.Version, m.Name, checksum, expected,
				)
			}
			// Backfill an unstamped row and bring recognized historical or
			// intentionally mutable checksums forward to the current value.
			if checksum != expected {
				if _, err := db.Exec(
					"UPDATE schema_migrations SET name = ?, checksum = ? WHERE version = ?",
					m.Name, expected, m.Version,
				); err != nil {
					return fmt.Errorf("migration %s (%s): restamp checksum: %w", m.Version, m.Name, err)
				}
			}
			continue
		}
		if err := applyMigration(db, driver, m); err != nil {
			return fmt.Errorf("migration %s (%s): %w", m.Version, m.Name, err)
		}
	}
	return nil
}

func loadAppliedMigrations(db Database) (map[string]string, error) {
	rows, err := db.Query("SELECT version, checksum FROM schema_migrations")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := map[string]string{}
	for rows.Next() {
		var version, checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, err
		}
		out[version] = checksum
	}
	return out, rows.Err()
}

func applyMigration(db Database, driver string, m Migration) error {
	var checkSQL, body string
	var check func(Database) (bool, error)
	var apply func(Database) error
	switch driver {
	case driverSQLite:
		checkSQL, check, body, apply = m.CheckSQLite, m.CheckSQLiteFn, m.SQLite, m.ApplySQLite
	case driverPostgres:
		checkSQL, check, body, apply = m.CheckPostgres, m.CheckPostgresFn, m.Postgres, m.ApplyPostgres
	default:
		return fmt.Errorf("unknown driver %q", driver)
	}

	// Migration is a no-op on this backend — stamp without running anything.
	if body == "" {
		return stampMigration(db, m, driver)
	}

	// Retroactive backfill: if the effect is already present, stamp without
	// re-running. Migrations with no Check always run.
	if check != nil {
		alreadyApplied, err := check(db)
		if err != nil {
			return fmt.Errorf("check: %w", err)
		}
		if alreadyApplied {
			return stampMigration(db, m, driver)
		}
	} else if checkSQL != "" {
		var count int
		if err := db.QueryRow(checkSQL).Scan(&count); err != nil {
			return fmt.Errorf("check: %w", err)
		}
		if count > 0 {
			return stampMigration(db, m, driver)
		}
	}
	if apply != nil {
		if err := apply(db); err != nil {
			return fmt.Errorf("apply: %w", err)
		}
		return stampMigration(db, m, driver)
	}

	return WithTx(db, func(tx Tx) error {
		if _, err := tx.Exec(body); err != nil {
			return fmt.Errorf("apply: %w", err)
		}
		_, err := tx.Exec(
			"INSERT INTO schema_migrations(version, name, checksum) VALUES(?, ?, ?)",
			m.Version, m.Name, m.checksum(driver),
		)
		return err
	})
}

func stampMigration(db Database, m Migration, driver string) error {
	_, err := db.Exec(
		"INSERT INTO schema_migrations(version, name, checksum) VALUES(?, ?, ?)",
		m.Version, m.Name, m.checksum(driver),
	)
	return err
}

// applySQLiteQueuesCollectionScope rebuilds queues with a nullable
// workspace_id so a collection that spans multiple workspaces can own saved
// views, and adds the collection-scope index. A collection scope is keyed by
// collection_id alone; workspace_id only identifies the workspace default
// view. SQLite cannot drop a NOT NULL constraint in place, so the rows are
// copied into a fresh table and swapped.
func applySQLiteQueuesCollectionScope(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin queues scope rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE queues_scope_rebuild (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			workspace_id INTEGER,
			collection_id INTEGER,
			name TEXT NOT NULL,
			ql_query TEXT NOT NULL,
			filter_state TEXT,
			position INTEGER NOT NULL DEFAULT 0,
			created_by INTEGER,
			builtin_key TEXT,
			is_hidden BOOLEAN NOT NULL DEFAULT false,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
			FOREIGN KEY (collection_id) REFERENCES collections(id) ON DELETE CASCADE,
			FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
		)`,
		`INSERT INTO queues_scope_rebuild (id, workspace_id, collection_id, name, ql_query, filter_state, position, created_by, builtin_key, is_hidden, created_at, updated_at)
			SELECT id, workspace_id, collection_id, name, ql_query, filter_state, position, created_by, builtin_key, is_hidden, created_at, updated_at FROM queues`,
		`DROP TABLE queues`,
		`ALTER TABLE queues_scope_rebuild RENAME TO queues`,
		`CREATE INDEX IF NOT EXISTS idx_queues_workspace_scope ON queues(workspace_id, collection_id, position)`,
		`CREATE INDEX IF NOT EXISTS idx_queues_collection_scope ON queues(collection_id, position)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_queues_ws_builtin ON queues(workspace_id, builtin_key) WHERE collection_id IS NULL AND builtin_key IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_queues_coll_builtin ON queues(collection_id, builtin_key) WHERE collection_id IS NOT NULL AND builtin_key IS NOT NULL`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild queues for collection scope: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit queues scope rebuild: %w", err)
	}
	return nil
}

// actionDefinitionRevisionTableSQL returns the backend-specific DDL that adds
// immutable action definition revisions, the live-revision pointer on actions,
// and the executed-revision pointer on execution logs.
func actionDefinitionRevisionTableSQL(driver string) []string {
	postgres := driver == driverPostgres
	timestamp := "DATETIME"
	if postgres {
		timestamp = "TIMESTAMPTZ"
	}
	serial := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if postgres {
		serial = "SERIAL PRIMARY KEY"
	}
	createTable := `
		CREATE TABLE IF NOT EXISTS action_definition_revisions (
			id ` + serial + `,
			action_id INTEGER NOT NULL,
			workspace_id INTEGER NOT NULL,
			revision_number INTEGER NOT NULL,
			source TEXT NOT NULL,
			editor_user_id INTEGER,
			editor_username TEXT NOT NULL DEFAULT '',
			editor_source TEXT NOT NULL DEFAULT '',
			change_summary TEXT NOT NULL DEFAULT '',
			changed_fields TEXT NOT NULL DEFAULT '[]',
			snapshot TEXT NOT NULL,
			created_at ` + timestamp + ` DEFAULT CURRENT_TIMESTAMP,
			UNIQUE (action_id, revision_number),
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
			FOREIGN KEY (editor_user_id) REFERENCES users(id) ON DELETE SET NULL
		)`
	addRevisionColumn := "ALTER TABLE actions ADD COLUMN current_revision_id INTEGER"
	addExecutionColumn := "ALTER TABLE action_execution_logs ADD COLUMN definition_revision_id INTEGER"
	if postgres {
		addRevisionColumn = "ALTER TABLE actions ADD COLUMN IF NOT EXISTS current_revision_id INTEGER"
		addExecutionColumn = "ALTER TABLE action_execution_logs ADD COLUMN IF NOT EXISTS definition_revision_id INTEGER"
	}
	return []string{
		createTable,
		addRevisionColumn,
		addExecutionColumn,
		`CREATE INDEX IF NOT EXISTS idx_action_definition_revisions_action_id
			ON action_definition_revisions(action_id, revision_number DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_action_definition_revisions_workspace_id
			ON action_definition_revisions(workspace_id, created_at DESC)`,
	}
}

// applyActionDefinitionRevisions adds the revision tables/columns and writes a
// clearly marked baseline revision for every existing action, so an upgraded
// install has a reconstructable definition without inventing authorship.
func applyActionDefinitionRevisions(db Database) error {
	return WithTx(db, func(tx Tx) error {
		for _, statement := range actionDefinitionRevisionTableSQL(db.GetDriverName()) {
			if _, err := tx.Exec(statement); err != nil {
				return fmt.Errorf("apply action definition revision schema: %w", err)
			}
		}
		return backfillActionDefinitionRevisions(tx)
	})
}

type baselineActionRow struct {
	id            int
	workspaceID   int
	name          string
	description   sql.NullString
	isEnabled     bool
	triggerType   string
	triggerConfig sql.NullString
	actorUserID   sql.NullInt64
}

func backfillActionDefinitionRevisions(tx Tx) error {
	rows, err := tx.Query(`
		SELECT id, workspace_id, name, description, is_enabled, trigger_type, trigger_config, actor_user_id
		FROM actions
		WHERE current_revision_id IS NULL
		ORDER BY id
	`)
	if err != nil {
		return fmt.Errorf("load actions for revision backfill: %w", err)
	}
	var actions []baselineActionRow
	for rows.Next() {
		var row baselineActionRow
		if err := rows.Scan(
			&row.id, &row.workspaceID, &row.name, &row.description, &row.isEnabled,
			&row.triggerType, &row.triggerConfig, &row.actorUserID,
		); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan action for revision backfill: %w", err)
		}
		actions = append(actions, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate actions for revision backfill: %w", err)
	}
	// Release the cursor before the nested per-action reads: a one-connection
	// read pool deadlocks if a query is held open while another runs.
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close action backfill cursor: %w", err)
	}

	for _, row := range actions {
		nodes, err := baselineNodes(tx, row.id)
		if err != nil {
			return err
		}
		edges, err := baselineEdges(tx, row.id)
		if err != nil {
			return err
		}
		roles, err := baselineAllowedRoleIDs(tx, row.id)
		if err != nil {
			return err
		}
		action := &models.Action{
			ID:             row.id,
			WorkspaceID:    row.workspaceID,
			Name:           row.name,
			IsEnabled:      row.isEnabled,
			TriggerType:    models.ActionTriggerType(row.triggerType),
			AllowedRoleIDs: roles,
		}
		if row.description.Valid {
			action.Description = row.description.String
		}
		if row.triggerConfig.Valid {
			action.TriggerConfig = row.triggerConfig.String
		}
		if row.actorUserID.Valid {
			actor := int(row.actorUserID.Int64)
			action.ActorUserID = &actor
		}
		snapshot := models.NewActionDefinitionSnapshot(action, nodes, edges)
		encoded, err := json.Marshal(snapshot)
		if err != nil {
			return fmt.Errorf("encode baseline revision for action %d: %w", row.id, err)
		}
		var revisionID int
		if err := tx.QueryRow(`
			INSERT INTO action_definition_revisions (
				action_id, workspace_id, revision_number, source, editor_user_id,
				editor_username, editor_source, change_summary, changed_fields, snapshot, created_at
			) VALUES (?, ?, 1, 'baseline', NULL, '', 'system', ?, '[]', ?, CURRENT_TIMESTAMP)
			RETURNING id
		`, row.id, row.workspaceID, "baseline snapshot for pre-existing definition", string(encoded)).Scan(&revisionID); err != nil {
			return fmt.Errorf("insert baseline revision for action %d: %w", row.id, err)
		}
		if _, err := tx.Exec(`UPDATE actions SET current_revision_id = ? WHERE id = ?`, revisionID, row.id); err != nil {
			return fmt.Errorf("bind baseline revision for action %d: %w", row.id, err)
		}
	}
	return nil
}

func baselineNodes(tx Tx, actionID int) ([]models.ActionNode, error) {
	rows, err := tx.Query(`
		SELECT id, action_id, node_type, node_config, position_x, position_y
		FROM action_nodes
		WHERE action_id = ?
		ORDER BY id
	`, actionID)
	if err != nil {
		return nil, fmt.Errorf("load nodes for revision backfill: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var nodes []models.ActionNode
	for rows.Next() {
		var node models.ActionNode
		var nodeType string
		if err := rows.Scan(&node.ID, &node.ActionID, &nodeType, &node.NodeConfig, &node.PositionX, &node.PositionY); err != nil {
			return nil, fmt.Errorf("scan node for revision backfill: %w", err)
		}
		node.NodeType = models.ActionNodeType(nodeType)
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate nodes for revision backfill: %w", err)
	}
	return nodes, nil
}

func baselineEdges(tx Tx, actionID int) ([]models.ActionEdge, error) {
	rows, err := tx.Query(`
		SELECT id, action_id, source_node_id, target_node_id, edge_type, source_handle, target_handle
		FROM action_edges
		WHERE action_id = ?
		ORDER BY id
	`, actionID)
	if err != nil {
		return nil, fmt.Errorf("load edges for revision backfill: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var edges []models.ActionEdge
	for rows.Next() {
		var edge models.ActionEdge
		var sourceHandle, targetHandle sql.NullString
		if err := rows.Scan(
			&edge.ID, &edge.ActionID, &edge.SourceNodeID, &edge.TargetNodeID,
			&edge.EdgeType, &sourceHandle, &targetHandle,
		); err != nil {
			return nil, fmt.Errorf("scan edge for revision backfill: %w", err)
		}
		if sourceHandle.Valid {
			edge.SourceHandle = sourceHandle.String
		}
		if targetHandle.Valid {
			edge.TargetHandle = targetHandle.String
		}
		edges = append(edges, edge)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate edges for revision backfill: %w", err)
	}
	return edges, nil
}

func baselineAllowedRoleIDs(tx Tx, actionID int) ([]int, error) {
	rows, err := tx.Query(`SELECT role_id FROM action_allowed_roles WHERE action_id = ? ORDER BY role_id`, actionID)
	if err != nil {
		return nil, fmt.Errorf("load allowed roles for revision backfill: %w", err)
	}
	defer func() { _ = rows.Close() }()
	roleIDs := []int{}
	for rows.Next() {
		var roleID int
		if err := rows.Scan(&roleID); err != nil {
			return nil, fmt.Errorf("scan allowed role for revision backfill: %w", err)
		}
		roleIDs = append(roleIDs, roleID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate allowed roles for revision backfill: %w", err)
	}
	return roleIDs, nil
}

// applySQLiteActiveTimerNullableProject rebuilds active_timers with a nullable
// project_id so a timer can run before booking information is known. SQLite
// cannot drop a NOT NULL constraint in place, so the rows are copied into a
// fresh table and swapped. The unique timer-per-user index is recreated.
func applySQLiteActiveTimerNullableProject(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin active_timers rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE active_timers_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			workspace_id INTEGER NOT NULL,
			item_id INTEGER,
			project_id INTEGER,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			description TEXT NOT NULL,
			start_time_utc INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
			FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE SET NULL,
			FOREIGN KEY (project_id) REFERENCES time_projects(id) ON DELETE CASCADE
		)`,
		`INSERT INTO active_timers_migration (id, workspace_id, item_id, project_id, user_id, description, start_time_utc, created_at)
			SELECT id, workspace_id, item_id, project_id, user_id, description, start_time_utc, created_at FROM active_timers`,
		`DROP TABLE active_timers`,
		`ALTER TABLE active_timers_migration RENAME TO active_timers`,
		`CREATE INDEX IF NOT EXISTS idx_active_timers_workspace_id ON active_timers(workspace_id)`,
		`CREATE INDEX IF NOT EXISTS idx_active_timers_item_id ON active_timers(item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_active_timers_project_id ON active_timers(project_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_active_timers_user_id ON active_timers(user_id)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild active_timers: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit active_timers rebuild: %w", err)
	}
	return nil
}

// readSQLiteSequence returns the AUTOINCREMENT high-water mark for table. It
// reports false when the table has no sqlite_sequence row (never inserted, or
// the sequence table is absent).
func readSQLiteSequence(ctx context.Context, conn *sql.Conn, table string) (int64, bool) {
	var seq int64
	if err := conn.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", table).Scan(&seq); err != nil {
		return 0, false
	}
	return seq, true
}

// sqliteSequenceFloorStatements keep a rebuilt AUTOINCREMENT table's rowid
// high-water mark at least floor. A DROP+RENAME rebuild only reflects the
// copied rows in sqlite_sequence, so without this a later insert can reuse the
// id of a row deleted before the migration. Historical references such as
// agent_runs.binding_id would then count against an unrelated new row.
func sqliteSequenceFloorStatements(table string, floor int64) []string {
	return []string{
		fmt.Sprintf("UPDATE sqlite_sequence SET seq = %d WHERE name = '%s' AND seq < %d", floor, table, floor),
		fmt.Sprintf("INSERT INTO sqlite_sequence(name, seq) SELECT '%s', %d WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = '%s')", table, floor, table),
	}
}

// applySQLiteBindingCreatorNullable rebuilds workspace_agent_bindings so
// created_by_user_id accepts NULL. The column's ON DELETE SET NULL foreign key
// and a NOT NULL declaration cannot both hold, so a creator deletion either
// failed or nulled the row depending on the engine. SQLite cannot drop the NOT
// NULL in place; copy the rows into a fresh table and swap it in, recreating
// every index.
func applySQLiteBindingCreatorNullable(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	bindingSeq, hasBindingSeq := readSQLiteSequence(ctx, conn, "workspace_agent_bindings")

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin workspace_agent_bindings rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		`CREATE TABLE workspace_agent_bindings_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			workspace_id INTEGER NOT NULL,
			acting_user_id INTEGER NOT NULL,
			acting_user_kind TEXT NOT NULL
				CHECK (acting_user_kind IN ('agent','centralized_service')),
			profile_type TEXT NOT NULL DEFAULT 'legacy'
				CHECK (profile_type IN ('standard','coding','legacy')),
			lifecycle TEXT NOT NULL DEFAULT 'ready'
				CHECK (lifecycle IN ('draft','ready','paused','archived')),
			profile_version INTEGER NOT NULL DEFAULT 1 CHECK (profile_version > 0),
			identity_class TEXT NOT NULL DEFAULT 'centralized_service'
				CHECK (identity_class IN ('user_owned','centralized_service','workspace_managed')),
			purpose TEXT NOT NULL DEFAULT '',
			capability_groups_json TEXT NOT NULL DEFAULT '[]',
			archived_at DATETIME,
			archived_by_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
			last_known_name TEXT NOT NULL DEFAULT '',
			last_known_handle TEXT NOT NULL DEFAULT '',
			last_known_avatar TEXT NOT NULL DEFAULT '',
			repo_slug TEXT,
			repo_base_ref TEXT,
			llm_connection_id INTEGER,
			token_scopes_json TEXT NOT NULL DEFAULT '[]',
			token_ttl_minutes INTEGER NOT NULL DEFAULT 60,
			max_runs_per_day INTEGER NOT NULL DEFAULT 0,
			scm_connection_id INTEGER REFERENCES workspace_scm_connections(id) ON DELETE SET NULL,
			target_pool_id INTEGER,
			instructions TEXT NOT NULL DEFAULT '',
			runner_image TEXT,
			created_by_user_id INTEGER,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
			FOREIGN KEY (acting_user_id) REFERENCES users(id) ON DELETE CASCADE,
			FOREIGN KEY (created_by_user_id) REFERENCES users(id) ON DELETE SET NULL
		)`,
		`INSERT INTO workspace_agent_bindings_migration (
			id, workspace_id, acting_user_id, acting_user_kind, profile_type, lifecycle,
			profile_version, identity_class, purpose, capability_groups_json, archived_at,
			archived_by_user_id, last_known_name, last_known_handle, last_known_avatar,
			repo_slug, repo_base_ref, llm_connection_id, token_scopes_json, token_ttl_minutes,
			max_runs_per_day, scm_connection_id, target_pool_id, instructions, runner_image,
			created_by_user_id, created_at, updated_at)
		SELECT id, workspace_id, acting_user_id, acting_user_kind, profile_type, lifecycle,
			profile_version, identity_class, purpose, capability_groups_json, archived_at,
			archived_by_user_id, last_known_name, last_known_handle, last_known_avatar,
			repo_slug, repo_base_ref, llm_connection_id, token_scopes_json, token_ttl_minutes,
			max_runs_per_day, scm_connection_id, target_pool_id, instructions, runner_image,
			created_by_user_id, created_at, updated_at FROM workspace_agent_bindings`,
		`DROP TABLE workspace_agent_bindings`,
		`ALTER TABLE workspace_agent_bindings_migration RENAME TO workspace_agent_bindings`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_workspace_agent_bindings_workspace_acting ON workspace_agent_bindings(workspace_id, acting_user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_workspace_agent_bindings_workspace ON workspace_agent_bindings(workspace_id)`,
		`CREATE INDEX IF NOT EXISTS idx_workspace_agent_bindings_workspace_lifecycle ON workspace_agent_bindings(workspace_id, lifecycle)`,
		`CREATE INDEX IF NOT EXISTS idx_workspace_agent_bindings_scm_connection ON workspace_agent_bindings(scm_connection_id)`,
	}
	if hasBindingSeq {
		statements = append(statements, sqliteSequenceFloorStatements("workspace_agent_bindings", bindingSeq)...)
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild workspace_agent_bindings: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit workspace_agent_bindings rebuild: %w", err)
	}
	return nil
}

// applySQLiteBoardConfigurationOwnership reconciles duplicate and ownerless
// board configurations, then rebuilds the table with the exactly-one-owner
// check the fresh schema declares. SQLite cannot add a CHECK constraint in
// place, so the rows are copied into a fresh table and swapped.
func applySQLiteBoardConfigurationOwnership(db Database) (retErr error) {
	sqliteDB, ok := db.(*SQLiteDB)
	if !ok {
		return fmt.Errorf("expected SQLite database, got %T", db)
	}

	ctx := context.Background()
	conn, err := sqliteDB.writeConn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire SQLite write connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var foreignKeysEnabled bool
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("read foreign_keys pragma: %w", err)
	}
	if foreignKeysEnabled {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); retErr == nil && err != nil {
				retErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}

	boardSeq, hasBoardSeq := readSQLiteSequence(ctx, conn, "board_configurations")

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin board_configurations rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statements := []string{
		boardConfigurationReconcileSQL,
		`CREATE TABLE board_configurations_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			workspace_id INTEGER,
			collection_id INTEGER,
			backlog_status_ids TEXT,
			list_columns TEXT,
			roadmap_config TEXT,
			card_fields TEXT,
			view_settings TEXT,
			show_rightmost_column_last_50 BOOLEAN DEFAULT false,
			completed_item_retention_days INTEGER,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE,
			FOREIGN KEY (collection_id) REFERENCES collections(id) ON DELETE CASCADE,
			CONSTRAINT board_configurations_exactly_one_owner CHECK (
				(workspace_id IS NOT NULL AND collection_id IS NULL) OR
				(workspace_id IS NULL AND collection_id IS NOT NULL)
			)
		)`,
		`INSERT INTO board_configurations_migration (
			id, workspace_id, collection_id, backlog_status_ids, list_columns, roadmap_config,
			card_fields, view_settings, show_rightmost_column_last_50, completed_item_retention_days,
			created_at, updated_at)
		SELECT id, workspace_id, collection_id, backlog_status_ids, list_columns, roadmap_config,
			card_fields, view_settings, show_rightmost_column_last_50, completed_item_retention_days,
			created_at, updated_at FROM board_configurations`,
		`DROP TABLE board_configurations`,
		`ALTER TABLE board_configurations_migration RENAME TO board_configurations`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_board_configurations_workspace ON board_configurations(workspace_id) WHERE workspace_id IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_board_configurations_collection ON board_configurations(collection_id) WHERE collection_id IS NOT NULL`,
	}
	if hasBoardSeq {
		statements = append(statements, sqliteSequenceFloorStatements("board_configurations", boardSeq)...)
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild board_configurations: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit board_configurations rebuild: %w", err)
	}
	return nil
}
