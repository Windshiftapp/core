package middleware

import (
	"fmt"
	"sync"
	"time"
)

// LoginLockout tracks failed password attempts per client IP and per canonical
// user account. It applies progressive lockouts and is deliberately separate
// from the rate limiter: a lockout is stateful failed-attempt history, not a
// request rate. The IP tracker stops one source address; the account tracker
// backstops attempts that rotate source addresses. State is process-local,
// matching the rest of the login controls on the single-replica deployment.
type LoginLockout struct {
	mu        sync.Mutex
	ips       map[string]*failureTracker
	accounts  map[int]*failureTracker
	lastSweep time.Time
	// attemptLocks serializes password verification per account so a burst of
	// rotating-address requests cannot all pass the lockout check before the
	// first failures are recorded. The stripes keep the set bounded.
	attemptLocks [accountAttemptLockStripes]sync.Mutex
}

const accountAttemptLockStripes = 64

type failureTracker struct {
	count       int
	lockedUntil time.Time
	lastFailed  time.Time
}

const (
	loginLockoutRetention  = 30 * time.Minute
	loginLockoutSweepEvery = 5 * time.Minute
)

// Per-IP thresholds. A single source address is cheap to identify, so lock it
// early.
const (
	ipLockoutFirstAttempts  = 3
	ipLockoutSecondAttempts = 5
	ipLockoutThirdAttempts  = 10
)

// Per-account thresholds apply across every source address. They are higher
// than the per-IP thresholds so one address cannot lock an account with the
// same handful of failures that locks itself, while rotating addresses still
// hit a bound. The cooldown is bounded and the first failure after expiry
// starts a fresh window, so recovery does not require an operator; the
// tradeoff is that a determined attacker can keep a known account offline.
const (
	accountLockoutFirstAttempts  = 5
	accountLockoutSecondAttempts = 10
	accountLockoutThirdAttempts  = 20
)

// NewLoginLockout creates an empty lockout store.
func NewLoginLockout() *LoginLockout {
	return &LoginLockout{
		ips:      make(map[string]*failureTracker),
		accounts: make(map[int]*failureTracker),
	}
}

func recordFailure(tracker *failureTracker, now time.Time, first, second, third int) {
	tracker.count++
	tracker.lastFailed = now

	switch {
	case tracker.count >= third:
		tracker.lockedUntil = now.Add(15 * time.Minute)
	case tracker.count >= second:
		tracker.lockedUntil = now.Add(5 * time.Minute)
	case tracker.count >= first:
		tracker.lockedUntil = now.Add(1 * time.Minute)
	}
}

// LockAccountAttempt serializes password verification for one account and
// returns the unlock function. Callers hold it from the account-lockout check
// through the failure or success record so concurrent guesses cannot outrun
// the counter.
func (l *LoginLockout) LockAccountAttempt(userID int) func() {
	if l == nil || userID <= 0 {
		return func() {}
	}
	lock := &l.attemptLocks[userID%len(l.attemptLocks)]
	lock.Lock()
	return lock.Unlock
}

// RecordFailedLogin records a failed login attempt and applies progressive
// lockout thresholds.
func (l *LoginLockout) RecordFailedLogin(ip string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	l.sweepLocked(now)
	tracker, exists := l.ips[ip]
	if !exists {
		tracker = &failureTracker{}
		l.ips[ip] = tracker
	}
	recordFailure(tracker, now, ipLockoutFirstAttempts, ipLockoutSecondAttempts, ipLockoutThirdAttempts)
}

// RecordFailedAccountLogin records one failed password attempt for the
// canonical account, regardless of which source address sent it.
func (l *LoginLockout) RecordFailedAccountLogin(userID int) {
	if l == nil || userID <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	l.sweepLocked(now)
	tracker, exists := l.accounts[userID]
	if !exists {
		tracker = &failureTracker{}
		l.accounts[userID] = tracker
	} else if !tracker.lockedUntil.IsZero() && !now.Before(tracker.lockedUntil) {
		// The previous cooldown elapsed; start a fresh window so a single
		// mistake does not immediately re-lock the account.
		tracker.count = 0
		tracker.lockedUntil = time.Time{}
	}
	recordFailure(tracker, now, accountLockoutFirstAttempts, accountLockoutSecondAttempts, accountLockoutThirdAttempts)
}

// sweepLocked drops stale trackers so the maps do not grow with distinct IPs
// or accounts. It runs at most every loginLockoutSweepEvery, from the failure
// path, so the O(n) scan is amortized. Caller holds the lock.
func (l *LoginLockout) sweepLocked(now time.Time) {
	if now.Sub(l.lastSweep) < loginLockoutSweepEvery {
		return
	}
	l.lastSweep = now
	for ip, tracker := range l.ips {
		if now.Sub(tracker.lastFailed) > loginLockoutRetention {
			delete(l.ips, ip)
		}
	}
	for userID, tracker := range l.accounts {
		if now.Sub(tracker.lastFailed) > loginLockoutRetention {
			delete(l.accounts, userID)
		}
	}
}

// RecordSuccessfulLogin clears failed login attempts for an IP.
func (l *LoginLockout) RecordSuccessfulLogin(ip string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.ips, ip)
}

// RecordSuccessfulAccountLogin clears failed login attempts for an account.
func (l *LoginLockout) RecordSuccessfulAccountLogin(userID int) {
	if l == nil || userID <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.accounts, userID)
}

func lockoutStatus(tracker *failureTracker, now time.Time) (bool, time.Duration) {
	if tracker == nil || !now.Before(tracker.lockedUntil) {
		return false, 0
	}
	return true, tracker.lockedUntil.Sub(now)
}

// IsLockedOut reports whether an IP is currently locked out and for how long.
func (l *LoginLockout) IsLockedOut(ip string) (bool, time.Duration) {
	if l == nil {
		return false, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return lockoutStatus(l.ips[ip], time.Now())
}

// IsAccountLockedOut reports whether an account is currently locked out and for
// how long. It applies across every source address.
func (l *LoginLockout) IsAccountLockedOut(userID int) (bool, time.Duration) {
	if l == nil || userID <= 0 {
		return false, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return lockoutStatus(l.accounts[userID], time.Now())
}

// GetFailedAttemptCount returns the number of failed attempts for an IP.
func (l *LoginLockout) GetFailedAttemptCount(ip string) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	tracker, exists := l.ips[ip]
	if !exists {
		return 0
	}
	return tracker.count
}

// GetAccountFailedAttemptCount returns the number of failed attempts for an
// account across every source address.
func (l *LoginLockout) GetAccountFailedAttemptCount(userID int) int {
	if l == nil || userID <= 0 {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	tracker, exists := l.accounts[userID]
	if !exists {
		return 0
	}
	return tracker.count
}

// FormatLockoutDuration formats a duration for user-friendly display.
func FormatLockoutDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		minutes := int(d.Minutes())
		seconds := int(d.Seconds()) % 60
		if seconds > 0 {
			return fmt.Sprintf("%dm%ds", minutes, seconds)
		}
		return fmt.Sprintf("%dm", minutes)
	}
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	return fmt.Sprintf("%dh%dm", hours, minutes)
}
