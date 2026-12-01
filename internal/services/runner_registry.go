package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"windshift/internal/models"
	"windshift/internal/repository"
)

// RunnerRegistryService manages remote runner credentials and pool assignment.
type RunnerRegistryService struct {
	repo *repository.RunnerRepository
	now  func() time.Time

	nextRunnerMu sync.Mutex
	nextRunner   map[int]int
}

func NewRunnerRegistryService(repo *repository.RunnerRepository, now func() time.Time) *RunnerRegistryService {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &RunnerRegistryService{repo: repo, now: now, nextRunner: map[int]int{}}
}

const (
	runnerRegistrationTokenPrefix = "wsrt_"
	runnerCredentialPrefix        = "wsrc_"
	runnerTokenBodyBytes          = 32
)

// ErrInvalidRegistrationToken is returned when a presented registration token
// is malformed, unknown, revoked, or expired.
var ErrInvalidRegistrationToken = errors.New("runner registry: invalid or expired registration token")

// ErrRunnerPoolUnavailable means the token/instance points at a pool that was
// deleted, disabled, or is no longer a runner_pool capability.
var ErrRunnerPoolUnavailable = errors.New("runner registry: runner pool is unavailable")

// ErrRunnerUnauthenticated is returned when a presented runner credential
// does not match an active runner instance.
var ErrRunnerUnauthenticated = errors.New("runner registry: unauthenticated runner")

// MintRegistrationToken returns a single-use pool token whose plaintext is not
// stored. A nonpositive TTL means the token does not expire.
func (s *RunnerRegistryService) MintRegistrationToken(ctx context.Context, poolID int, createdBy *int, description string, ttl time.Duration) (string, *models.RunnerRegistrationToken, error) {
	enabled, err := s.repo.IsEnabledRunnerPool(ctx, poolID)
	if err != nil {
		return "", nil, err
	}
	if !enabled {
		return "", nil, ErrRunnerPoolUnavailable
	}

	full, hash, prefix, err := generateRunnerToken(runnerRegistrationTokenPrefix)
	if err != nil {
		return "", nil, err
	}
	var expiresAt *time.Time
	if ttl > 0 {
		t := s.now().Add(ttl)
		expiresAt = &t
	}
	id, err := s.repo.InsertRegistrationToken(ctx, poolID, hash, prefix, description, createdBy, expiresAt)
	if err != nil {
		return "", nil, err
	}
	return full, &models.RunnerRegistrationToken{
		ID:               id,
		PoolCapabilityID: poolID,
		TokenPrefix:      prefix,
		Description:      description,
		CreatedByUserID:  createdBy,
		CreatedAt:        s.now(),
		ExpiresAt:        expiresAt,
	}, nil
}

// Register exchanges a single-use pool token for an instance credential.
func (s *RunnerRegistryService) Register(ctx context.Context, registrationToken, name string) (string, *models.RunnerInstance, error) {
	if !strings.HasPrefix(registrationToken, runnerRegistrationTokenPrefix) {
		return "", nil, ErrInvalidRegistrationToken
	}
	tok, err := s.repo.GetActiveRegistrationTokenByHash(ctx, hashRunnerToken(registrationToken), s.now())
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrInvalidRegistrationToken
	}
	if err != nil {
		return "", nil, fmt.Errorf("register runner: lookup token: %w", err)
	}
	enabled, err := s.repo.IsEnabledRunnerPool(ctx, tok.PoolCapabilityID)
	if err != nil {
		return "", nil, fmt.Errorf("register runner: validate pool: %w", err)
	}
	if !enabled {
		return "", nil, ErrRunnerPoolUnavailable
	}

	consumed, err := s.repo.ConsumeRegistrationToken(ctx, tok.ID, s.now())
	if err != nil {
		return "", nil, fmt.Errorf("register runner: consume token: %w", err)
	}
	if !consumed {
		return "", nil, ErrInvalidRegistrationToken
	}

	cred, credHash, _, err := generateRunnerToken(runnerCredentialPrefix)
	if err != nil {
		return "", nil, err
	}
	now := s.now()
	id, err := s.repo.InsertInstance(ctx, tok.PoolCapabilityID, name, credHash, now)
	if err != nil {
		return "", nil, fmt.Errorf("register runner: insert instance: %w", err)
	}
	return cred, &models.RunnerInstance{
		ID:               id,
		PoolCapabilityID: tok.PoolCapabilityID,
		Name:             name,
		Status:           models.RunnerInstanceStatusActive,
		RegisteredAt:     now,
	}, nil
}

// Authenticate resolves a credential to its active runner instance.
func (s *RunnerRegistryService) Authenticate(ctx context.Context, credential string) (*models.RunnerInstance, error) {
	if !strings.HasPrefix(credential, runnerCredentialPrefix) {
		return nil, ErrRunnerUnauthenticated
	}
	inst, err := s.repo.GetActiveInstanceByCredentialHash(ctx, hashRunnerToken(credential))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRunnerUnauthenticated
	}
	if err != nil {
		return nil, fmt.Errorf("authenticate runner: %w", err)
	}
	return inst, nil
}

func (s *RunnerRegistryService) Heartbeat(ctx context.Context, instanceID int) error {
	return s.repo.TouchHeartbeat(ctx, instanceID, s.now())
}

// ListRegistrationTokens returns every registration token for a pool (active,
// revoked, and expired), newest-first. For the admin lifecycle surface.
func (s *RunnerRegistryService) ListRegistrationTokens(ctx context.Context, poolID int) ([]*models.RunnerRegistrationToken, error) {
	return s.repo.ListRegistrationTokensForPool(ctx, poolID)
}

// ListInstances returns every runner instance registered against a pool
// (active and revoked), newest-first. For the admin lifecycle surface.
func (s *RunnerRegistryService) ListInstances(ctx context.Context, poolID int) ([]*models.RunnerInstance, error) {
	return s.repo.ListInstancesForPool(ctx, poolID)
}

// RevokeRegistrationToken disables a registration token (stops new
// registrations; does not evict already-registered runners).
func (s *RunnerRegistryService) RevokeRegistrationToken(ctx context.Context, id int) error {
	return s.repo.RevokeRegistrationToken(ctx, id, s.now())
}

func (s *RunnerRegistryService) RevokeInstance(ctx context.Context, id int) error {
	return s.repo.RevokeInstance(ctx, id, s.now())
}

func generateRunnerToken(prefix string) (full, hash, displayPrefix string, err error) {
	b := make([]byte, runnerTokenBodyBytes)
	if _, err = rand.Read(b); err != nil {
		return "", "", "", fmt.Errorf("generate runner token: %w", err)
	}
	full = prefix + hex.EncodeToString(b)
	hash = hashRunnerToken(full)
	displayPrefix = full[:len(prefix)+8]
	return full, hash, displayPrefix, nil
}

func hashRunnerToken(full string) string {
	sum := sha256.Sum256([]byte(full))
	return hex.EncodeToString(sum[:])
}

// NextRunner rotates through the pool's currently live runners.
func (s *RunnerRegistryService) NextRunner(ctx context.Context, poolID int) (*models.RunnerInstance, error) {
	freshSince := s.now().Add(-models.RunnerLivenessWindow)
	live, err := s.repo.ListLiveInstancesForPool(ctx, poolID, freshSince)
	if err != nil {
		return nil, fmt.Errorf("next runner: list live: %w", err)
	}
	if len(live) == 0 {
		return nil, ErrNoLiveRunner
	}
	s.nextRunnerMu.Lock()
	offset := s.nextRunner[poolID] % len(live)
	s.nextRunner[poolID] = offset + 1
	s.nextRunnerMu.Unlock()
	return live[offset], nil
}

// ErrNoLiveRunner is returned by NextRunner when no live runner is
// registered for the pool (none with a heartbeat within the liveness window).
var ErrNoLiveRunner = errors.New("runner registry: no live runner for pool")
