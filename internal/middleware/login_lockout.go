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
	// now is time.Now in production; tests override it to walk cooldown windows.
	now func() time.Time
}

type failureTracker struct {
	// count is the failures in the current attempt window. It resets when the
	// account cooldown expires so one mistake after expiry is tolerated.
	count int
	// total is the cumulative failure history used to choose the cooldown tier.
	// It resets only on a successful login.
	total int
	// pending is the number of reserved password verifications that have not
	// finished yet. It bounds concurrent guesses for an account.
	pending     int
	lockedUntil time.Time
	lastFailed  time.Time
}

const (
	loginLockoutRetention  = 30 * time.Minute
	loginLockoutSweepEvery = 5 * time.Minute

	// Per-IP thresholds. A single source address is cheap to identify, so lock
	// it early.
	ipLockoutFirstAttempts  = 3
	ipLockoutSecondAttempts = 5
	ipLockoutThirdAttempts  = 10

	// Per-account thresholds apply across every source address. Each window
	// locks at the first threshold; the cumulative total selects the cooldown
	// duration. A determined attacker can keep a known account offline, but the
	// cooldown is bounded and a successful login clears the history.
	accountLockoutFirstAttempts  = 5
	accountLockoutSecondAttempts = 10
	accountLockoutThirdAttempts  = 20
)

// NewLoginLockout creates an empty lockout store.
func NewLoginLockout() *LoginLockout {
	return &LoginLockout{
		ips:      make(map[string]*failureTracker),
		accounts: make(map[int]*failureTracker),
		now:      time.Now,
	}
}

func (l *LoginLockout) clock() time.Time {
	if l != nil && l.now != nil {
		return l.now()
	}
	return time.Now()
}

func recordIPFailure(tracker *failureTracker, now time.Time) {
	tracker.count++
	tracker.lastFailed = now

	switch {
	case tracker.count >= ipLockoutThirdAttempts:
		tracker.lockedUntil = now.Add(15 * time.Minute)
	case tracker.count >= ipLockoutSecondAttempts:
		tracker.lockedUntil = now.Add(5 * time.Minute)
	case tracker.count >= ipLockoutFirstAttempts:
		tracker.lockedUntil = now.Add(1 * time.Minute)
	}
}

func accountCooldown(total int) time.Duration {
	switch {
	case total >= accountLockoutThirdAttempts:
		return 15 * time.Minute
	case total >= accountLockoutSecondAttempts:
		return 5 * time.Minute
	default:
		return time.Minute
	}
}

// RecordFailedLogin records a failed login attempt and applies progressive
// lockout thresholds.
func (l *LoginLockout) RecordFailedLogin(ip string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clock()
	l.sweepLocked(now)
	tracker, exists := l.ips[ip]
	if !exists {
		tracker = &failureTracker{}
		l.ips[ip] = tracker
	}
	recordIPFailure(tracker, now)
}

// accountTrackerLocked returns the account tracker and starts a fresh attempt
// window when a previous cooldown has expired. The caller holds the lock.
func (l *LoginLockout) accountTrackerLocked(userID int, now time.Time) *failureTracker {
	tracker, exists := l.accounts[userID]
	if !exists {
		tracker = &failureTracker{}
		l.accounts[userID] = tracker
		return tracker
	}
	if !tracker.lockedUntil.IsZero() && !now.Before(tracker.lockedUntil) {
		tracker.count = 0
		tracker.lockedUntil = time.Time{}
	}
	return tracker
}

// ReserveAccountAttempt checks the account cooldown and reserves one password
// verification slot in a short critical section. The caller must follow with
// FinishAccountAttempt or AbortAccountAttempt. A false result means the
// account is locked or already has the maximum attempts in flight; callers
// should still perform dummy password work to keep timing independent of
// account state.
func (l *LoginLockout) ReserveAccountAttempt(userID int) (bool, time.Duration) {
	if l == nil || userID <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clock()
	l.sweepLocked(now)
	tracker := l.accountTrackerLocked(userID, now)
	if locked, remaining := lockoutStatus(tracker, now); locked {
		return false, remaining
	}
	if tracker.count+tracker.pending >= accountLockoutFirstAttempts {
		return false, 0
	}
	tracker.pending++
	return true, 0
}

// FinishAccountAttempt records the outcome of a reserved attempt. Failures
// increase the window and cumulative counters; the cumulative total selects
// the cooldown tier. Success clears both counters.
func (l *LoginLockout) FinishAccountAttempt(userID int, success bool) {
	if l == nil || userID <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clock()
	l.sweepLocked(now)
	tracker := l.accountTrackerLocked(userID, now)
	if tracker.pending > 0 {
		tracker.pending--
	}
	if success {
		tracker.count = 0
		tracker.total = 0
		tracker.lockedUntil = time.Time{}
		tracker.lastFailed = now
		return
	}

	tracker.count++
	tracker.total++
	tracker.lastFailed = now
	if tracker.count >= accountLockoutFirstAttempts {
		until := now.Add(accountCooldown(tracker.total))
		if until.After(tracker.lockedUntil) {
			tracker.lockedUntil = until
		}
	}
}

// AbortAccountAttempt releases a reservation without recording a credential
// result, for example when the request fails before the password is checked.
func (l *LoginLockout) AbortAccountAttempt(userID int) {
	if l == nil || userID <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	tracker, exists := l.accounts[userID]
	if !exists {
		return
	}
	if tracker.pending > 0 {
		tracker.pending--
	}
}

// RecordFailedAccountLogin records one failed password attempt for the
// canonical account. It reserves and immediately finishes a slot, so it obeys
// the same cooldown and concurrency bounds as the handler.
func (l *LoginLockout) RecordFailedAccountLogin(userID int) {
	if reserved, _ := l.ReserveAccountAttempt(userID); reserved {
		l.FinishAccountAttempt(userID, false)
	}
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
		if tracker.pending == 0 && now.Sub(tracker.lastFailed) > loginLockoutRetention {
			delete(l.ips, ip)
		}
	}
	for userID, tracker := range l.accounts {
		if tracker.pending == 0 && now.Sub(tracker.lastFailed) > loginLockoutRetention {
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

// RecordSuccessfulAccountLogin clears failed login attempts and escalation
// history for an account without consuming a reservation.
func (l *LoginLockout) RecordSuccessfulAccountLogin(userID int) {
	if l == nil || userID <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	tracker, exists := l.accounts[userID]
	if !exists {
		return
	}
	tracker.count = 0
	tracker.total = 0
	tracker.lockedUntil = time.Time{}
	tracker.lastFailed = l.clock()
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
	return lockoutStatus(l.ips[ip], l.clock())
}

// IsAccountLockedOut reports whether an account is currently locked out and for
// how long. It applies across every source address.
func (l *LoginLockout) IsAccountLockedOut(userID int) (bool, time.Duration) {
	if l == nil || userID <= 0 {
		return false, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return lockoutStatus(l.accounts[userID], l.clock())
}

// GetFailedAttemptCount returns the number of failed attempts in the current
// IP window.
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

// GetAccountFailedAttemptCount returns the number of failed attempts in the
// current account window.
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
