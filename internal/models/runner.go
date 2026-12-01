package models

import "time"

const (
	RunnerInstanceStatusActive  = "active"
	RunnerInstanceStatusRevoked = "revoked"
)

// RunnerLivenessWindow defines heartbeat freshness for scheduling and presence.
const RunnerLivenessWindow = 90 * time.Second

// RunnerRegistrationToken exposes enrollment metadata, not the secret.
type RunnerRegistrationToken struct {
	ID               int        `json:"id"`
	PoolCapabilityID int        `json:"pool_capability_id"`
	TokenPrefix      string     `json:"token_prefix"` // display only; lookup is by hash
	Description      string     `json:"description,omitempty"`
	CreatedByUserID  *int       `json:"created_by_user_id,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"` // nil = no expiry
	RevokedAt        *time.Time `json:"revoked_at,omitempty"` // nil = not revoked
}

// RunnerInstance exposes a registered runner's pool and liveness metadata.
type RunnerInstance struct {
	ID               int        `json:"id"`
	PoolCapabilityID int        `json:"pool_capability_id"`
	Name             string     `json:"name,omitempty"`
	Status           string     `json:"status"`
	RegisteredAt     time.Time  `json:"registered_at"`
	LastHeartbeatAt  *time.Time `json:"last_heartbeat_at,omitempty"`
	RevokedAt        *time.Time `json:"revoked_at,omitempty"`
}
