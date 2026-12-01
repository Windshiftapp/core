package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"windshift/internal/repository"
)

const (
	ActingIdentityKindAgent       = "agent"
	ActingIdentityKindCentralized = "centralized_service"
)

// ActingIdentity carries the approved identity and its attribution fields.
type ActingIdentity struct {
	UserID int
	Kind   string
	Name   string
	Email  string
}

var (
	ErrActingIdentityNotFound         = errors.New("agent acting identity: candidate user not found")
	ErrActingIdentityNotAgent         = errors.New("agent acting identity: candidate is not an agent user")
	ErrActingIdentityInactive         = errors.New("agent acting identity: candidate user is inactive")
	ErrActingIdentityNotOwned         = errors.New("agent acting identity: agent is not owned by the binding creator")
	ErrActingIdentityCentralizedGated = errors.New("agent acting identity: centralized service users are not allowed (security flag is off)")
	ErrActingIdentityNotInAllowlist   = errors.New("agent acting identity: centralized service user is not allowlisted for this workspace")
)

// AgentActingIdentityService applies ownership and centralized grant rules.
type AgentActingIdentityService struct {
	users    *UserReadService
	security *repository.AgentSecurityRepository
}

func NewAgentActingIdentityService(users *UserReadService, security *repository.AgentSecurityRepository) (*AgentActingIdentityService, error) {
	if users == nil {
		return nil, errors.New("agent acting identity service: user-read service is required")
	}
	if security == nil {
		return nil, errors.New("agent acting identity service: security repository is required")
	}
	return &AgentActingIdentityService{users: users, security: security}, nil
}

// IsAgentUser classifies an active agent for diagnostics, not authorization.
func (s *AgentActingIdentityService) IsAgentUser(userID int) bool {
	if userID <= 0 {
		return false
	}
	u, err := s.users.GetByID(userID)
	return err == nil && u.IsActive && u.IsAgent
}

// Resolve validates the identity independently of the candidate picker.
func (s *AgentActingIdentityService) Resolve(ctx context.Context, bindingCreatorID, actingUserID, workspaceID int) (*ActingIdentity, error) {
	if actingUserID <= 0 {
		return nil, ErrActingIdentityNotFound
	}

	u, err := s.users.GetByID(actingUserID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrActingIdentityNotFound
		}
		return nil, fmt.Errorf("load candidate user: %w", err)
	}
	if !u.IsActive {
		return nil, ErrActingIdentityInactive
	}
	if !u.IsAgent {
		return nil, ErrActingIdentityNotAgent
	}

	identity := &ActingIdentity{
		UserID: actingUserID,
		Name:   gitDisplayName(u.FirstName, u.LastName, u.Username),
		Email:  u.Email,
	}

	if u.AgentOwnerUserID != nil {
		if *u.AgentOwnerUserID != bindingCreatorID {
			return nil, ErrActingIdentityNotOwned
		}
		identity.Kind = ActingIdentityKindAgent
		return identity, nil
	}

	enabled, err := s.security.GetAllowCentralizedServiceUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("read security flag: %w", err)
	}
	if !enabled {
		return nil, ErrActingIdentityCentralizedGated
	}
	allowed, err := s.security.IsAllowed(ctx, actingUserID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("check allowlist: %w", err)
	}
	if !allowed {
		return nil, ErrActingIdentityNotInAllowlist
	}
	identity.Kind = ActingIdentityKindCentralized
	return identity, nil
}

// CandidateActingIdentity supplies identity fields to the binding picker.
type CandidateActingIdentity struct {
	UserID    int    `json:"user_id"`
	Kind      string `json:"kind"`
	Username  string `json:"username"`
	Email     string `json:"email"`
	Name      string `json:"name"` // git-style display name
	OwnerID   *int   `json:"owner_id,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
}

// ListCandidatesForBinding lists centralized identities, not owned agents.
func (s *AgentActingIdentityService) ListCandidatesForBinding(ctx context.Context, bindingCreatorID, workspaceID int) ([]CandidateActingIdentity, error) {
	if bindingCreatorID <= 0 || workspaceID <= 0 {
		return nil, errors.New("agent acting identity service: bindingCreatorID and workspaceID are required")
	}

	flagEnabled, err := s.security.GetAllowCentralizedServiceUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("read security flag: %w", err)
	}
	if !flagEnabled {
		return []CandidateActingIdentity{}, nil
	}
	centralized, err := s.users.ListAllowlistedCentralizedServiceUsers(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	out := make([]CandidateActingIdentity, 0, len(centralized))
	for i := range centralized {
		u := centralized[i]
		out = append(out, CandidateActingIdentity{
			UserID:   u.ID,
			Kind:     ActingIdentityKindCentralized,
			Username: u.Username,
			Email:    u.Email,
			Name:     gitDisplayName(u.FirstName, u.LastName, u.Username),
		})
	}
	return out, nil
}

func gitDisplayName(first, last, username string) string {
	first = strings.TrimSpace(first)
	last = strings.TrimSpace(last)
	switch {
	case first != "" && last != "":
		return first + " " + last
	case first != "":
		return first
	case last != "":
		return last
	default:
		return username
	}
}
