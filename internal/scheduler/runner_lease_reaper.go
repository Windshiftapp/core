package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"windshift/internal/models"
	"windshift/internal/repository"
)

// RunnerLeaseReaper fails stuck runs without revoking runner credentials.
type RunnerLeaseReaper struct {
	runs    *repository.AgentRunRepository
	runners *repository.RunnerRepository

	ticker   *time.Ticker
	stopChan chan struct{}
	mu       sync.RWMutex
	running  bool

	interval         time.Duration
	staleAfter       time.Duration
	queuedStallAfter time.Duration
	maxRunDuration   time.Duration
	now              func() time.Time
}

const (
	defaultReaperInterval   = 60 * time.Second
	defaultReaperStaleAfter = models.RunnerLivenessWindow

	defaultQueuedStallAfter = 3 * time.Minute

	defaultMaxRunDuration = 8 * time.Hour
)

func NewRunnerLeaseReaper(runs *repository.AgentRunRepository, runners *repository.RunnerRepository) *RunnerLeaseReaper {
	return &RunnerLeaseReaper{
		runs:             runs,
		runners:          runners,
		interval:         defaultReaperInterval,
		staleAfter:       defaultReaperStaleAfter,
		queuedStallAfter: defaultQueuedStallAfter,
		maxRunDuration:   defaultMaxRunDuration,
		now:              func() time.Time { return time.Now().UTC() },
	}
}

// Start begins the sweep loop. Idempotent.
func (s *RunnerLeaseReaper) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return
	}
	s.ticker = time.NewTicker(s.interval)
	s.stopChan = make(chan struct{})
	s.running = true
	slog.Info("starting runner lease reaper", "interval", s.interval, "stale_after", s.staleAfter)
	go s.loop(s.ticker, s.stopChan)
}

// Stop halts the sweep loop. Idempotent.
func (s *RunnerLeaseReaper) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return
	}
	s.running = false
	if s.ticker != nil {
		s.ticker.Stop()
		s.ticker = nil
	}
	close(s.stopChan)
	slog.Info("runner lease reaper stopped")
}

func (s *RunnerLeaseReaper) loop(ticker *time.Ticker, stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

func (s *RunnerLeaseReaper) tick() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reaped, revoked, err := s.Sweep(ctx)
	if err != nil {
		slog.Error("runner lease reaper sweep", "error", err)
		return
	}
	if reaped > 0 || revoked > 0 {
		slog.Info("runner lease reaper swept", "reaped_runs", reaped, "revoked_instances", revoked)
	}
}

// Sweep fails stale or overdue runs and checks for stalled remote claims.
func (s *RunnerLeaseReaper) Sweep(ctx context.Context) (reapedRuns, revokedInstances int, err error) {
	now := s.now()
	staleBefore := now.Add(-s.staleAfter)
	reapedRuns, err = s.runs.ReapStaleRuns(ctx, staleBefore, now)
	if err != nil {
		return reapedRuns, 0, err
	}
	overdue, err := s.runs.ReapOverdueRuns(ctx, now.Add(-s.maxRunDuration), now)
	if err != nil {
		return reapedRuns, 0, err
	}
	if overdue > 0 {
		slog.Warn("failed agent runs stuck in running past the max duration",
			"count", overdue, "max_run_duration", s.maxRunDuration)
	}
	reapedRuns += overdue
	revokedInstances = 0
	s.flagStalledQueuedRuns(ctx, now, staleBefore)
	return reapedRuns, revokedInstances, nil
}

func (s *RunnerLeaseReaper) flagStalledQueuedRuns(ctx context.Context, now, staleBefore time.Time) {
	stalled, err := s.runs.ListStaleQueuedPoolRuns(ctx, now.Add(-s.queuedStallAfter))
	if err != nil {
		slog.Error("runner lease reaper: list stalled queued runs", "error", err)
		return
	}
	liveByPool := map[int]int{}
	for _, run := range stalled {
		live, ok := liveByPool[run.PoolID]
		if !ok {
			if live, err = s.runners.CountLiveInstancesForPool(ctx, run.PoolID, staleBefore); err != nil {
				slog.Error("runner lease reaper: count live instances", "pool_id", run.PoolID, "error", err)
				continue
			}
			liveByPool[run.PoolID] = live
		}
		age := now.Sub(run.QueuedAt).Round(time.Second)
		slog.Warn("agent run queued but unclaimed",
			"run_id", run.RunID, "pool_id", run.PoolID, "queued_for", age.String(), "live_runners", live)
		if has, err := s.runs.HasEvent(ctx, run.RunID, "warning"); err != nil || has {
			continue
		}
		payload := fmt.Sprintf(
			`{"message":"queued for %s without being claimed — pool %d has %d live runner(s)","live_runners":%d,"target_pool_id":%d}`,
			age, run.PoolID, live, live, run.PoolID)
		if err := s.runs.AppendEvent(ctx, run.RunID, "warning", payload); err != nil {
			slog.Warn("runner lease reaper: append stall event", "run_id", run.RunID, "error", err)
		}
	}
}
