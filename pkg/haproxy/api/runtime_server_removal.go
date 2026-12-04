package api

import (
	"errors"
	"fmt"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
	rutracker "github.com/haproxytech/kubernetes-ingress/pkg/runtime-update-tracker"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

// removeRuntimeServer establishes absence or safe maintenance before retiring a
// server. A busy or uncertain deletion after confirmed MAINT remains retryable;
// it does not require another read which could turn safe draining into a reload.
func (c *clientNative) removeRuntimeServer(backendName, serverName string) (deleted bool, err error) {
	tracker := rutracker.GetRuntimeUpdateTracker()
	previous := tracker.CommandStatusForServer(backendName, serverName, rutracker.TypeDeletion)
	switch previous.Status {
	case rutracker.StatusSuccess:
		return true, nil
	case rutracker.StatusPending:
		return false, nil
	case rutracker.StatusFailure:
		return false, previous.Error
	}
	var refusal error
	defer func() {
		data := rutracker.StatusData{Status: rutracker.StatusPending, Error: refusal}
		if err != nil {
			data = rutracker.StatusData{Status: rutracker.StatusFailure, Error: err}
		} else if deleted {
			data = rutracker.StatusData{Status: rutracker.StatusSuccess}
		}
		tracker.TrackCommandForServer(backendName, serverName, rutracker.TypeDeletion, data)
	}()

	state, err := c.BackendServerRuntimeGet(backendName, serverName)
	if err != nil {
		return false, err
	}
	if state == nil {
		return true, nil
	}
	if state.AdminState != "maint" {
		if disableErr := c.BackendServerRuntimeDisable(backendName, serverName); disableErr != nil {
			// A missing reply is ambiguous: the command may have taken effect.
			state, err = c.BackendServerRuntimeGet(backendName, serverName)
			if err != nil {
				return false, fmt.Errorf("cannot confirm maintenance of %s/%s after %v: %w", backendName, serverName, disableErr, err)
			}
			if state == nil {
				return true, nil
			}
			if state.AdminState != "maint" {
				return false, fmt.Errorf("server %s/%s is still %s after failed MAINT: %w", backendName, serverName, state.AdminState, disableErr)
			}
			tracker.TrackCommandForServer(backendName, serverName, rutracker.TypeMaintenance, rutracker.StatusData{Status: rutracker.StatusSuccess})
		}
	}

	refusal = c.BackendServerRuntimeDelete(backendName, serverName)
	if refusal == nil {
		return true, nil
	}
	var commandError *runtimeCommandError
	if errors.As(refusal, &commandError) && strings.Contains(commandError.message, "Only servers in maintenance mode") {
		// This reply contradicts our maintenance evidence, e.g. after a process
		// replacement. Never file a READY server as safely draining.
		return false, refusal
	}
	utils.GetLogger().Debugf("[RUNTIME] [BACKEND] [SERVER] server %s/%s remains in MAINT; deletion pending: %v", backendName, serverName, refusal)
	return false, nil
}

// DeleteMaintServers also stages the final MAINT configuration write. Tombstones
// remain in the store until a successful commit is consumed by store.Clean.
func (c *clientNative) DeleteMaintServers(backend *store.RuntimeBackend) error {
	if backend.Name == "" {
		return nil
	}
	var errs utils.Errors
	for _, server := range backend.HAProxySrvs {
		if server.Address != "" {
			continue
		}
		server.Modified, server.Port = true, 1
		if c.BackendExists(backend.Name) {
			errs.Add(c.BackendServerCreateOrUpdate(backend.Name, models.Server{
				Name: server.Name, Address: "127.0.0.1", Port: utils.PtrInt64(1),
				ServerParams: models.ServerParams{Maintenance: "enabled"},
			}))
		}
		deleted, err := c.removeRuntimeServer(backend.Name, server.Name)
		if err != nil {
			backend.DynUpdateFailed = true
			errs.Add(err)
			continue
		}
		server.Deleted = deleted
	}
	return errs.Result()
}

// DeleteRuntimeServers removes the running process's copy of tombstoned
// servers without staging any configuration write. Quiet COMMAND retries run
// outside a transaction, with the configuration file already matching the
// store; a deletion that succeeds there still needs one later commit to
// consume its tombstone.
func (c *clientNative) DeleteRuntimeServers(backend *store.RuntimeBackend) (deleted bool, err error) {
	if backend.Name == "" {
		return false, nil
	}
	var errs utils.Errors
	for _, server := range backend.HAProxySrvs {
		if server.Address != "" {
			continue
		}
		removed, err := c.removeRuntimeServer(backend.Name, server.Name)
		if err != nil {
			backend.DynUpdateFailed = true
			errs.Add(err)
			continue
		}
		if removed {
			server.Deleted = true
			deleted = true
		}
	}
	return deleted, errs.Result()
}
