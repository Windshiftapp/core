// Package scmhooks coordinates source-control webhook lifecycle changes and
// inbound issue-event reconciliation.
package scmhooks

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// IssueKey identifies the remote issue a burst of deliveries belongs to.
type IssueKey struct {
	RepositoryID int
	IssueNumber  int
}

// Delivery identifies one accepted webhook delivery to complete later.
type Delivery struct {
	WebhookID  int
	DeliveryID string
}

// IssueReconciler coalesces bursts of issue webhooks per repository and issue
// so a rapid sequence of edits converges to the latest remote state with one
// reconciliation. A failed reconciliation still completes every delivery in
// the burst so operators see the outcome instead of a pending row.
type IssueReconciler struct {
	syncIssue func(ctx context.Context, repositoryID, issueNumber int) error
	complete  func(ctx context.Context, webhookID int, deliveryID, status, errorMessage string, elapsed time.Duration) error

	debounce        time.Duration
	maxWait         time.Duration
	timeout         time.Duration
	completeTimeout time.Duration
	maxWorkers      int

	now       func() time.Time
	afterFunc func(time.Duration, func()) *time.Timer

	mu      sync.Mutex
	pending map[IssueKey]*pendingIssue
	sem     chan struct{}
	stopped bool
	wg      sync.WaitGroup
}

type pendingIssue struct {
	deliveries    []Delivery
	firstQueuedAt time.Time
	timer         *time.Timer
	generation    int
}

type IssueReconcilerOptions struct {
	SyncIssue       func(ctx context.Context, repositoryID, issueNumber int) error
	Complete        func(ctx context.Context, webhookID int, deliveryID, status, errorMessage string, elapsed time.Duration) error
	Debounce        time.Duration
	MaxWait         time.Duration
	Timeout         time.Duration
	CompleteTimeout time.Duration
	MaxWorkers      int
	Now             func() time.Time
	AfterFunc       func(time.Duration, func()) *time.Timer
}

// NewIssueReconciler builds a reconciler. Debounce defaults to one second and
// MaxWait to five seconds, so a long edit burst still reconciles promptly.
func NewIssueReconciler(opts IssueReconcilerOptions) *IssueReconciler {
	if opts.Debounce <= 0 {
		opts.Debounce = time.Second
	}
	if opts.MaxWait <= 0 {
		opts.MaxWait = 5 * time.Second
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 45 * time.Second
	}
	if opts.CompleteTimeout <= 0 {
		opts.CompleteTimeout = 10 * time.Second
	}
	if opts.MaxWorkers <= 0 {
		opts.MaxWorkers = 4
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.AfterFunc == nil {
		opts.AfterFunc = time.AfterFunc
	}
	return &IssueReconciler{
		syncIssue:       opts.SyncIssue,
		complete:        opts.Complete,
		debounce:        opts.Debounce,
		maxWait:         opts.MaxWait,
		timeout:         opts.Timeout,
		completeTimeout: opts.CompleteTimeout,
		maxWorkers:      opts.MaxWorkers,
		now:             opts.Now,
		afterFunc:       opts.AfterFunc,
		pending:         make(map[IssueKey]*pendingIssue),
		sem:             make(chan struct{}, opts.MaxWorkers),
	}
}

// Enqueue adds a delivery to its issue's burst. It reports false once the
// reconciler is stopped so callers can fall back to completing the delivery.
func (r *IssueReconciler) Enqueue(webhookID, repositoryID, issueNumber int, deliveryID string) bool {
	if r.syncIssue == nil || r.complete == nil {
		return false
	}
	key := IssueKey{RepositoryID: repositoryID, IssueNumber: issueNumber}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return false
	}

	pending, ok := r.pending[key]
	if !ok {
		pending = &pendingIssue{firstQueuedAt: r.now()}
		r.pending[key] = pending
	}
	pending.deliveries = append(pending.deliveries, Delivery{WebhookID: webhookID, DeliveryID: deliveryID})

	// A burst keeps extending its debounce, but never past MaxWait, so a
	// sustained edit stream still reconciles within a bounded window.
	delay := r.debounce
	if remaining := r.maxWait - r.now().Sub(pending.firstQueuedAt); remaining < delay {
		delay = remaining
	}
	if delay < 0 {
		delay = 0
	}

	pending.generation++
	generation := pending.generation
	if pending.timer != nil {
		pending.timer.Stop()
	}
	pending.timer = r.afterFunc(delay, func() { r.flush(key, generation) })
	return true
}

// Stop prevents new bursts, cancels pending timers, settles the deliveries that
// were queued but never reconciled, and waits for in-flight reconciliations.
func (r *IssueReconciler) Stop() {
	r.mu.Lock()
	r.stopped = true
	var abandoned []Delivery
	for key, pending := range r.pending {
		if pending.timer != nil {
			pending.timer.Stop()
		}
		abandoned = append(abandoned, pending.deliveries...)
		delete(r.pending, key)
	}
	r.mu.Unlock()

	if len(abandoned) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), r.completeTimeout)
		for _, delivery := range abandoned {
			if err := r.complete(ctx, delivery.WebhookID, delivery.DeliveryID, "failed",
				"reconciler stopped before the delivery was processed", 0); err != nil {
				slog.Warn("issue webhook delivery update failed",
					slog.Any("error", err), slog.Int("webhook_id", delivery.WebhookID))
			}
		}
		cancel()
	}

	r.wg.Wait()
}

func (r *IssueReconciler) flush(key IssueKey, generation int) {
	r.mu.Lock()
	pending, ok := r.pending[key]
	if !ok || r.stopped || pending.generation != generation {
		r.mu.Unlock()
		return
	}
	delete(r.pending, key)
	pending.timer = nil
	deliveries := pending.deliveries
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()
		r.sem <- struct{}{}
		defer func() { <-r.sem }()

		started := r.now()
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
		err := r.syncIssue(ctx, key.RepositoryID, key.IssueNumber)
		cancel()
		status, errorMessage := "processed", ""
		if err != nil {
			status, errorMessage = "failed", err.Error()
			slog.Warn("issue webhook reconciliation failed",
				slog.Int("repository_id", key.RepositoryID),
				slog.Int("issue_number", key.IssueNumber),
				slog.Any("error", err))
		}
		elapsed := r.now().Sub(started)
		// Recording the outcome needs its own bounded context: a timed-out
		// reconciliation would otherwise fail to mark its deliveries failed.
		completeCtx, completeCancel := context.WithTimeout(context.Background(), r.completeTimeout)
		defer completeCancel()
		for _, delivery := range deliveries {
			if completeErr := r.complete(completeCtx, delivery.WebhookID, delivery.DeliveryID, status, errorMessage, elapsed); completeErr != nil {
				slog.Warn("issue webhook delivery update failed",
					slog.Any("error", completeErr), slog.Int("webhook_id", delivery.WebhookID))
			}
		}
	}()
}
