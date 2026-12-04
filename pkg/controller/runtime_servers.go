package controller

import (
	"time"

	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/instance"
	rutracker "github.com/haproxytech/kubernetes-ingress/pkg/runtime-update-tracker"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
)

// maxQuietRetryBackoff bounds the delay between retries of a sync that keeps
// failing, whatever the configured sync period.
const maxQuietRetryBackoff = 5 * time.Minute

// Reconcile retained removal owners too, even if no ingress currently renders
// them. DeleteMaintServers stages MAINT writes without recreating an obsolete
// backend or marking it used; successful Clean alone consumes the tombstones.
func (c *HAProxyController) reconcilePendingServers() {
	c.store.ForEachRuntimeBackend(func(backend *store.RuntimeBackend) {
		if err := c.haproxy.DeleteMaintServers(backend); err != nil {
			logger.Error(err)
			backend.DynUpdateFailed = true
		}
		if backend.DynUpdateFailed {
			instance.Reload("backend '%s': runtime convergence failed", backend.Name)
		}
	})
}

// retryPendingServerWork converges leftover server work on a quiet COMMAND.
// When the last sync completed, the configuration file already matches the
// store and pending work can only be a runtime deletion: retry it through the
// socket alone, without re-rendering. When the last sync failed the file may
// still hold servers the store dropped, so only a full sync can repair it,
// spaced out by a backoff so a persistently failing reload is not retried
// every sync period.
func (c *HAProxyController) retryPendingServerWork() {
	if c.syncFailed {
		if time.Now().Before(c.serverWorkRetryDue) {
			return
		}
		c.updateHAProxy()
		if c.syncFailed {
			c.serverWorkFailures++
			c.serverWorkRetryDue = time.Now().Add(quietRetryBackoff(c.osArgs.SyncPeriod, c.serverWorkFailures))
		}
		return
	}
	if c.retryServerDeletions() {
		// Consume the fresh deletions through a commit: successful Clean alone
		// retires the tombstones.
		c.updateHAProxy()
	}
}

// retryServerDeletions attempts the pending runtime deletions directly through
// the socket. It reports whether at least one server was deleted and its
// tombstone now needs a commit to be consumed.
func (c *HAProxyController) retryServerDeletions() bool {
	// Stale per-cycle statuses from the previous attempt would make the
	// remover report a still-draining server without probing it again.
	rutracker.GetRuntimeUpdateTracker().Reset()
	deleted := false
	c.store.ForEachRuntimeBackend(func(backend *store.RuntimeBackend) {
		removed, err := c.haproxy.DeleteRuntimeServers(backend)
		deleted = deleted || removed
		if err != nil {
			logger.Error(err)
			instance.Reload("backend '%s': runtime convergence failed", backend.Name)
		}
	})
	return deleted
}

// quietRetryBackoff doubles the sync period after each failed quiet retry of
// pending server work, starting with one period after the first failure.
func quietRetryBackoff(syncPeriod time.Duration, failures int) time.Duration {
	delay := syncPeriod
	for range failures - 1 {
		delay *= 2
		if delay >= maxQuietRetryBackoff {
			return maxQuietRetryBackoff
		}
	}
	return min(delay, maxQuietRetryBackoff)
}
