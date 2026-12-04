package api

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/stretchr/testify/require"

	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/instance"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

// Only servers the controller itself put in maintenance are candidates for removal.
func TestMaintServersSelectsOnlyDisabledOnes(t *testing.T) {
	client := &clientNative{
		backends: map[string]Backend{
			"be1": {Backend: models.Backend{
				BackendBase: models.BackendBase{Name: "be1"},
				Servers: map[string]models.Server{
					"s01": {Name: "s01", ServerParams: models.ServerParams{Maintenance: "enabled"}},
					"s02": {Name: "s02", ServerParams: models.ServerParams{Maintenance: "disabled"}},
					"s03": {Name: "s03"},
				},
			}},
			"be2": {Backend: models.Backend{
				BackendBase: models.BackendBase{Name: "be2"},
				Servers: map[string]models.Server{
					"s04": {Name: "s04", ServerParams: models.ServerParams{Maintenance: "enabled"}},
				},
			}},
			"be3": {Backend: models.Backend{BackendBase: models.BackendBase{Name: "be3"}}},
		},
	}

	got := client.maintServers()

	require.Equal(t, map[string][]string{"be1": {"s01"}, "be2": {"s04"}}, got)
}

// TestProcessServersDoesNotReloadForTransientMaintServer pins that a MAINT entry
// created in the transaction is removed again by BackendServersDeleteAllInMaint in
// the same commit: the file does not change and the running process was already
// converged through the socket, so no reload is needed.
func TestProcessServersDoesNotReloadForTransientMaintServer(t *testing.T) {
	instance.Reset()
	t.Cleanup(instance.Reset)
	c, _ := newTransactionTestClient(t)
	require.NoError(t, c.APIStartTransaction())
	configuration, err := c.nativeAPI.Configuration()
	require.NoError(t, err)
	require.NoError(t, configuration.CreateBackend(&models.Backend{
		BackendBase: models.BackendBase{Name: "be"},
	}, c.activeTransaction, 0))
	c.backends = map[string]Backend{
		"be": {Backend: models.Backend{
			BackendBase: models.BackendBase{Name: "be"},
			Servers: map[string]models.Server{
				"SRV_x": {
					Name:         "SRV_x",
					Address:      "127.0.0.1",
					Port:         utils.PtrInt64(1),
					ServerParams: models.ServerParams{Maintenance: "enabled"},
				},
			},
		}},
	}

	errs := c.processServers("be", configuration)
	require.NoError(t, errs.Result())
	require.False(t, instance.NeedReload(), "a MAINT server removed by the same commit needs no reload")
}
