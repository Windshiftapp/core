package config

import (
	"embed"
	"os"
	"time"

	"windshift/internal/operatorcontrols"
)

// Config is the fully-resolved runtime configuration for the main windshift
// server. It is produced by Load (reading flags + env) and consumed by
// server.New and every handler that previously read env vars directly.
// last review: ser, 210426
type Config struct {
	OperatorPolicy operatorcontrols.Policy
	// HTTP / network
	// Host is the address the HTTP(S) listener binds to. Empty (the default)
	// binds every interface; an explicit host restricts the listener to that
	// address. It is independent of BaseURL, SSH.Host, allowed hosts/origins,
	// authentication, and proxy trust — it only controls network reachability.
	Host              string
	Port              string
	BaseURL           string
	ContextPath       string
	AllowedHosts      string
	AllowedPort       string
	FormEmbedOrigins  string
	UseProxy          bool
	UseProxyExplicit  bool
	AdditionalProxies string
	// ProxyTrustMode selects how forwarded headers (X-Forwarded-For,
	// X-Forwarded-Proto, X-Real-IP) are trusted. ProxyTrustModeLegacy is the
	// default through 0.9.7: every private, loopback, or link-local peer counts
	// as a trusted proxy. ProxyTrustModeStrict trusts only loopback and the
	// explicitly configured AdditionalProxies. 0.9.8 switches the default.
	ProxyTrustMode string
	TLSCertPath    string
	TLSKeyPath     string
	DisableCSRF    bool

	// H2CEnabled accepts unencrypted HTTP/2 (h2c) on the plain HTTP listener, so
	// a fronting proxy can multiplex streams onto one upstream connection. A TLS
	// listener already negotiates h2 via ALPN and ignores this. h2c is cleartext
	// and browsers do not use it, so it stays opt-in.
	H2CEnabled bool

	// AllowInsecureHTTP permits credentialed browser access from plain-http
	// origins other than localhost (e.g. http://lanhost:8080). Without it,
	// such a BASE_URL fails CORS middleware construction, because credentialed
	// CORS over insecure origins is interceptable. For trusted LANs and
	// testing only; unlike UseProxy it does not affect forwarded-header trust.
	AllowInsecureHTTP bool

	// AllowLocalConnections, when true, lets every server-side SSRF-safe HTTP
	// client/dialer reach loopback and private/RFC1918 destinations. It is the
	// single switch operators flip to run self-hosted SCM (Gitea / GitHub
	// Enterprise), Jira Data Center, or a local LLM gateway on a private
	// network — instead of allowlisting each endpoint's CIDR. On by default;
	// set the corresponding flag or environment variable to false to restore
	// private-address blocking.
	AllowLocalConnections bool

	// Sub-configs grouped by concern
	DB           DBConfig
	SSH          SSHConfig
	Auth         AuthConfig
	WebAuthn     WebAuthnConfig
	Logging      LoggingConfig
	Plugins      PluginsConfig
	LLM          LLMConfig
	CodingAgent  CodingAgentConfig
	Notification NotificationConfig
	Reminders    ReminderConfig
	Email        EmailConfig
	OutboundTLS  OutboundTLSConfig
	Push         PushConfig
	Jira         JiraConfig
	Memory       MemoryConfig
	Storage      StorageConfig

	// Flat fields (no logical grouping)
	AttachmentPath       string
	EnableAdminFallback  bool
	DisableIPRateLimit   bool
	MaxUserConcurrency   int
	MaxUserStreams       int
	MaxTemplateSeedItems int
	MCPEnabled           bool
	RecoverUser          string

	// MetricsToken, when non-empty (WINDSHIFT_METRICS_TOKEN), makes GET /metrics
	// require an "Authorization: Bearer <token>" header. Empty leaves the
	// endpoint public, for operators who gate it at the reverse proxy.
	MetricsToken string

	// Wire-time values (not env/flag-driven)
	FrontendFiles embed.FS
	ShutdownChan  chan os.Signal
	SilentMode    bool
}

// MemoryConfig declares the intended total memory budget for one Windshift
// process. The runtime heap target and cache allocations are derived from it.
type MemoryConfig struct {
	LimitMB int
}

// Proxy trust modes accepted by PROXY_TRUST_MODE.
const (
	// ProxyTrustModeLegacy trusts any private/loopback/link-local peer as a
	// proxy. Retained as the default for existing installations through 0.9.7.
	ProxyTrustModeLegacy = "legacy"
	// ProxyTrustModeStrict trusts only loopback and ADDITIONAL_PROXIES. An
	// unlisted peer is treated as the client and its forwarding headers are
	// ignored.
	ProxyTrustModeStrict = "strict"
)

// Storage backend names accepted by STORAGE_BACKEND.
const (
	StorageBackendLocal = "local"
	StorageBackendS3    = "s3"
)

// StorageConfig selects where attachment blobs live. Local disk stays the
// zero-config default; S3 is opt-in.
type StorageConfig struct {
	Backend   string
	LocalPath string
	S3        S3StorageConfig
}

// S3StorageConfig holds the S3-compatible bucket settings.
type S3StorageConfig struct {
	Endpoint        string
	Bucket          string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	Prefix          string
	ForcePathStyle  bool
}

// DBConfig holds database connection + pool configuration.
type DBConfig struct {
	// PostgresConn, when non-empty, selects Postgres; otherwise SQLitePath is used.
	PostgresConn       string
	SQLitePath         string
	MaxReadConns       int
	MaxWriteConns      int
	ReplicaCount       int
	ConnectionHeadroom int
	// RequestTimeout bounds database work owned by an ordinary HTTP request.
	// It stays below the server's 30s write timeout so SQL is canceled before
	// the connection can be severed while database work continues.
	RequestTimeout time.Duration
}

// SSHDatabaseMaxConnections is the fixed per-process auxiliary SQL pool used
// for SSH authentication and session lookups.
const SSHDatabaseMaxConnections = 5

// SSHConfig holds the SSH TUI server configuration.
type SSHConfig struct {
	Enabled bool
	Host    string
	Port    string
	KeyPath string
}

// Session IP-binding modes, resolved from SESSION_IP_BINDING into
// AuthConfig.SessionIPBinding. Deployments behind a load balancer with a
// changing egress IP, or with mobile clients that roam between networks, need
// a weaker binding than one serving a fixed office range.
const (
	// SessionIPBindingLog records a client-IP change on a session and serves
	// the request anyway. It is the default so the mismatch rate is observable
	// before an operator switches to strict.
	SessionIPBindingLog = "log"
	// SessionIPBindingStrict rejects a session presented from a client IP
	// other than the one it was created from.
	SessionIPBindingStrict = "strict"
	// SessionIPBindingOff skips the client-IP comparison entirely.
	SessionIPBindingOff = "off"

	// DefaultSessionIPBinding applies when SESSION_IP_BINDING is unset or empty.
	DefaultSessionIPBinding = SessionIPBindingLog
)

// AuthConfig holds session-signing / SSO credential-encryption secrets.
type AuthConfig struct {
	// SessionSecret is resolved from SSO_SECRET (preferred) with fallback to
	// SESSION_SECRET. Empty means neither env var was set — Load will fatal
	// before populating this field, so consumers can treat empty as unreachable.
	SessionSecret string
	// SessionValidationCacheTTL bounds local session/user-state staleness. Zero
	// disables retained validation entries; the default is five seconds.
	SessionValidationCacheTTL time.Duration
	// SessionIPBinding selects how a client-IP change on an existing session is
	// handled: SessionIPBindingLog, SessionIPBindingStrict or
	// SessionIPBindingOff. Load validates it, so consumers can treat any other
	// value as unreachable.
	SessionIPBinding string
}

// WebAuthnConfig holds WebAuthn relying-party identity.
type WebAuthnConfig struct {
	// RPID is the relying party ID (usually the hostname). In production it is
	// resolved from WEBAUTHN_RP_ID, then the BASE_URL hostname, with
	// os.Hostname() as a final fallback. In development the webauthn package
	// overrides this to "localhost".
	RPID string
	// RPName is the displayed RP name; defaults to "Windshift".
	RPName string
}

// LoggingConfig holds logger initialization parameters.
type LoggingConfig struct {
	Level  string // debug, info, warn, error
	Format string // text, json, logfmt
}

// PluginsConfig holds plugin-system configuration.
type PluginsConfig struct {
	Disabled  bool
	Dir       string
	ExtraDirs []string // from PLUGIN_DIRS (comma-separated)
	// LicensePubKey is the base64 Ed25519 public key that plugin license
	// tokens must verify against. Empty disables license enforcement. A
	// non-empty value that is malformed, the wrong size, or cannot be bound to
	// this install's instance identity is a startup error, never a silent
	// downgrade to enforcement-off.
	LicensePubKey string
	// AllowPublicRoutes permits plugin routes that declare auth "none". Off by
	// default: a public route is a deliberate operator opt-in.
	AllowPublicRoutes bool
}

// LLMConfig holds LLM-related configuration.
type LLMConfig struct {
	Endpoint      string
	ProvidersFile string
	PromptsDir    string
	// ReleaseNotesItemLimit caps how many completed work items the release-notes
	// generator sends to the model (AI_RELEASE_NOTES_ITEM_LIMIT). Zero keeps the
	// server default.
	ReleaseNotesItemLimit int
	// ReleaseNotesTokenBudget caps the estimated token size of the release-notes
	// input (AI_RELEASE_NOTES_TOKEN_BUDGET). Zero keeps the server default.
	ReleaseNotesTokenBudget int
}

// CodingAgentConfig configures the coding-agent harness (WI-89). The harness is
// opt-in: set --enable-coding-agent (or CODING_AGENT_ENABLED=true) to activate
// it. When enabled, the server wires the orchestration surface — the
// BindingService trigger that queues runs, the /runner/* control plane that
// remote runner pools register/claim against, and the post-run PR hook — but it
// does NOT execute agents on the orchestrator host. All runs are dispatched to
// remote runner pools (windshift-runner); there is no in-process LLM loop.
//
// The agent reaches the model only through the llm-proxy broker, so no
// provider key or provider selection is injected; it needs only an
// LLM_BASE_URL (set per-run to the run-scoped proxy) and a model id, both
// derived from the binding's LLM connection at claim time.
type CodingAgentConfig struct {
	Enabled  bool
	WSAPIURL string // URL the runner reaches this Windshift API on; defaults to BASE_URL
}

// ReminderConfig holds the due-date reminder scheduler knobs.
type ReminderConfig struct {
	// Interval is how often the scheduler scans for due-soon items
	// (WINDSHIFT_REMINDER_INTERVAL). Zero means the built-in default (1 hour).
	Interval time.Duration
	// BatchSize caps how many due items one scan handles
	// (WINDSHIFT_REMINDER_BATCH_SIZE). Zero means the built-in default (500).
	BatchSize int
}

// NotificationConfig holds the notification WriteBatcher tuning knobs.
type NotificationConfig struct {
	FlushInterval time.Duration
	BatchSize     int
	SyncInterval  time.Duration
	// BatchInterval is the email-batch scheduler cadence
	// (WINDSHIFT_NOTIFICATION_BATCH_INTERVAL). Zero means the scheduler uses
	// its built-in default.
	BatchInterval time.Duration
	// OutboxInterval is how often the dedicated outbound email pool drains the
	// threaded-reply and mention outboxes (WINDSHIFT_EMAIL_OUTBOX_INTERVAL).
	// Zero means the scheduler uses its built-in default (1 minute).
	OutboxInterval time.Duration
	// OutboxBatchSize is how many outbox rows one drain pass claims
	// (WINDSHIFT_EMAIL_OUTBOX_BATCH_SIZE). Zero means the built-in default.
	OutboxBatchSize int
}

// EmailConfig holds inbound email polling knobs.
type EmailConfig struct {
	// PollInterval is how often the scheduler polls mailboxes
	// (WINDSHIFT_EMAIL_POLL_INTERVAL). Zero means the built-in default.
	PollInterval time.Duration
	// BatchSize is how many messages one intake fetches per poll
	// (WINDSHIFT_EMAIL_BATCH_SIZE). Zero means the built-in default.
	BatchSize int
	// PollConcurrency bounds how many mailboxes poll at once
	// (WINDSHIFT_EMAIL_POLL_CONCURRENCY). Zero means the built-in default.
	PollConcurrency int
}

// OutboundTLSConfig controls process-wide certificate verification for
// outbound TLS connections.
type OutboundTLSConfig struct {
	// SkipVerify permits self-signed or otherwise untrusted certificates. It is
	// intentionally disabled by default because enabling it removes server
	// identity verification from outbound TLS connections.
	SkipVerify bool
}

// PushConfig holds Web Push (VAPID) configuration. Push is enabled only when
// both keys are present; otherwise the push endpoints and dispatch are no-ops
// and the mobile UI hides the enable-notifications affordance.
type PushConfig struct {
	VAPIDPublicKey  string
	VAPIDPrivateKey string
	// VAPIDSubject is the "sub" claim in the VAPID JWT — a mailto: or https:
	// contact URL for the push service operator. Defaults to the BaseURL.
	VAPIDSubject string
}

// Enabled reports whether Web Push can be dispatched (both keys configured).
func (p PushConfig) Enabled() bool {
	return p.VAPIDPublicKey != "" && p.VAPIDPrivateKey != ""
}

// JiraConfig holds Jira-related runtime options.
type JiraConfig struct {
	// CapturePayloadsDir, when non-empty, makes the Jira import path write
	// request/response payloads to this directory for debugging.
	CapturePayloadsDir string
	// ImportMaxDuration caps a single Jira import. Zero (the default) means no
	// overall wall-clock limit: per-request HTTP timeouts and the worker lease
	// already keep the import live, and a large project must be allowed to
	// finish. When set, an import that hits the limit stops and reports a
	// timed_out status instead of a misleading completed_with_errors.
	ImportMaxDuration time.Duration
	// ImportWatchers enables mapping Jira issue watchers to Windshift item
	// watches. It is off by default: the identities require one extra Jira
	// request per issue, which dominates large imports for a low-value mapping.
	ImportWatchers bool
	// ImportConcurrency overrides how many independent Jira requests an import
	// keeps in flight. Zero uses the built-in default.
	ImportConcurrency int
	// AttachmentTimeout bounds each attachment HTTP download attempt.
	// A non-positive value uses the five-minute default.
	AttachmentTimeout time.Duration
}
