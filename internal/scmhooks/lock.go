// Package scmhooks coordinates source-control webhook lifecycle changes across
// HTTP handlers and services. Registration/rotation holds the lock across the
// remote provider call and the local write; destructive paths take the same
// lock before checking for managed hooks or cascading rows.
package scmhooks

import "sync"

var lifecycle sync.RWMutex

// LockLifecycle acquires exclusive access to webhook registration, rotation,
// and deletion. It returns the release function.
func LockLifecycle() func() {
	lifecycle.Lock()
	return lifecycle.Unlock
}
