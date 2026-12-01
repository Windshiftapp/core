package services

import (
	"context"
	"fmt"
	"time"

	"windshift/internal/models"
	"windshift/internal/repository"
)

const (
	AgentPresenceOnline  = "online"
	AgentPresenceOffline = "offline"
	AgentPresenceLocal   = "local"
	AgentPresenceUnbound = "unbound"
)

// AgentPresenceService projects display presence from bindings and heartbeats.
type AgentPresenceService struct {
	bindings *repository.WorkspaceAgentBindingRepository
	runners  *repository.RunnerRepository
	now      func() time.Time
}

func NewAgentPresenceService(bindings *repository.WorkspaceAgentBindingRepository, runners *repository.RunnerRepository) *AgentPresenceService {
	return &AgentPresenceService{
		bindings: bindings,
		runners:  runners,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// ForWorkspace returns presence by acting user for Ready bindings only.
func (s *AgentPresenceService) ForWorkspace(ctx context.Context, workspaceID int) (map[int]string, error) {
	bindings, err := s.bindings.ListForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("agent presence: %w", err)
	}
	freshSince := s.now().Add(-models.RunnerLivenessWindow)
	liveByPool := map[int]int{}
	out := make(map[int]string, len(bindings))
	for _, b := range bindings {
		if b.Lifecycle != models.AgentLifecycleReady {
			continue
		}
		if b.TargetPoolID == nil {
			out[b.ActingUserID] = AgentPresenceLocal
			continue
		}
		live, ok := liveByPool[*b.TargetPoolID]
		if !ok {
			live, err = s.runners.CountLiveInstancesForPool(ctx, *b.TargetPoolID, freshSince)
			if err != nil {
				return nil, fmt.Errorf("agent presence: count live runners for pool %d: %w", *b.TargetPoolID, err)
			}
			liveByPool[*b.TargetPoolID] = live
		}
		if live > 0 {
			out[b.ActingUserID] = AgentPresenceOnline
		} else {
			out[b.ActingUserID] = AgentPresenceOffline
		}
	}
	return out, nil
}
