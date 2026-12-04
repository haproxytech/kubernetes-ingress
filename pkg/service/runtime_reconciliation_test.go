package service

import (
	"path/filepath"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/api"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/instance"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	haproxytest "github.com/haproxytech/kubernetes-ingress/test/haproxy"
	"github.com/stretchr/testify/require"
)

func newActiveServer(name, address string, port int64) models.Server {
	return models.Server{Name: name, Address: address, Port: utils.PtrInt64(port), ServerParams: models.ServerParams{Maintenance: "disabled"}}
}

func TestReconciliationUsesRealRemovalState(t *testing.T) {
	for _, tt := range []struct {
		name          string
		present, busy bool
	}{
		{name: "process already clean"},
		{name: "process still holds stale server", present: true},
		{name: "connections still draining", present: true, busy: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, process := ownershipClient(t)
			k := store.NewK8sStore(utils.OSArgs{})
			ns := k.GetNamespace("ns")
			seedOwnershipBackend(t, client, "ordinary", "old")
			require.NoError(t, client.BackendServerCreateOrUpdate("ordinary", newActiveServer("live", "10.0.0.2", 80)))
			process.Add("ordinary", "live", "10.0.0.2", 80)
			if tt.present {
				process.Add("ordinary", "old", "10.0.0.1", 80)
				process.Busy("ordinary", "old", tt.busy)
			}
			owner := &store.RuntimeBackend{Name: "ordinary", HAProxySrvs: map[string]*store.HAProxySrv{
				"live": {Name: "live", Address: "10.0.0.2", Port: 80},
			}}
			ns.HAProxyRuntime["svc"] = map[string]*store.RuntimeBackend{"http": owner}

			ownershipService("ordinary", "").HandleHAProxySrvs(k, client)

			require.Contains(t, owner.HAProxySrvs, "old", "runtime completion cannot consume the file-cleanup obligation before commit")
			require.Equal(t, !tt.busy, owner.HAProxySrvs["old"].Deleted)
			stale, present := process.Server("ordinary", "old")
			require.Equal(t, tt.busy, present)
			if present {
				require.NotZero(t, stale.Admin&1)
			}
			live, present := process.Server("ordinary", "live")
			require.True(t, present)
			require.Zero(t, live.Admin)
			configured, err := client.BackendServerGet("old", "ordinary")
			require.NoError(t, err)
			require.Equal(t, "enabled", configured.Maintenance)
			require.False(t, instance.NeedReload())
		})
	}
}

func TestMissingEndpointsDisableAllConfiguredServers(t *testing.T) {
	client, process := ownershipClient(t)
	k := store.NewK8sStore(utils.OSArgs{})
	k.GetNamespace("ns")
	seedOwnershipBackend(t, client, "ordinary", "one")
	require.NoError(t, client.BackendServerCreateOrUpdate("ordinary", newActiveServer("two", "10.0.0.2", 80)))
	process.Add("ordinary", "one", "10.0.0.1", 80)
	process.Add("ordinary", "two", "10.0.0.2", 80)
	process.Busy("ordinary", "two", true)

	ownershipService("ordinary", "").HandleHAProxySrvs(k, client)

	_, present := process.Server("ordinary", "one")
	require.False(t, present)
	two, present := process.Server("ordinary", "two")
	require.True(t, present)
	require.NotZero(t, two.Admin&1)
	owner := k.Namespaces["ns"].HAProxyRuntime["svc"]["http"]
	require.True(t, owner.HAProxySrvs["one"].Deleted)
	require.False(t, owner.HAProxySrvs["two"].Deleted)
	require.False(t, instance.NeedReload())
}

func TestUnknownRuntimeStateRetainsTombstoneAndRequestsReload(t *testing.T) {
	instance.Reset()
	t.Cleanup(instance.Reset)
	cfg, binary, _ := haproxytest.Configuration(t)
	client, err := api.New(filepath.Join(t.TempDir(), "transactions"), cfg, binary, filepath.Join(t.TempDir(), "missing.sock"))
	require.NoError(t, err)
	t.Cleanup(client.APIDisposeTransaction)
	k := store.NewK8sStore(utils.OSArgs{})
	k.GetNamespace("ns")
	seedOwnershipBackend(t, client, "ordinary", "old")

	ownershipService("ordinary", "").HandleHAProxySrvs(k, client)

	require.True(t, instance.NeedReload())
	owner := k.Namespaces["ns"].HAProxyRuntime["svc"]["http"]
	require.Contains(t, owner.HAProxySrvs, "old")
	require.False(t, owner.HAProxySrvs["old"].Deleted)
	require.True(t, owner.DynUpdateFailed, "requesting a reload does not consume failed runtime work before commit")
	configured, err := client.BackendServerGet("old", "ordinary")
	require.NoError(t, err)
	require.Equal(t, "enabled", configured.Maintenance)
}

func TestExternalNameReturnReenablesRetainedServer(t *testing.T) {
	client, process := ownershipClient(t)
	k := store.NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	seedOwnershipBackend(t, client, "ordinary", externalNameServer)
	require.NoError(t, client.BackendServerCreateOrUpdate("ordinary", newActiveServer(externalNameServer, "api.example.com", 80)))
	process.Add("ordinary", externalNameServer, "10.0.0.1", 80)
	require.NoError(t, client.BackendServerRuntimeDisable("ordinary", externalNameServer))
	owner := &store.RuntimeBackend{Name: "ordinary", HAProxySrvs: map[string]*store.HAProxySrv{
		externalNameServer: {Name: externalNameServer, Port: 1},
	}}
	ns.HAProxyRuntime["svc"] = map[string]*store.RuntimeBackend{"http": owner}
	svc := ownershipService("ordinary", "")
	svc.resource.DNS = "api.example.com"

	svc.HandleHAProxySrvs(k, client)

	require.NotContains(t, owner.HAProxySrvs, externalNameServer)
	require.NoError(t, client.DeleteMaintServers(owner))
	server, present := process.Server("ordinary", externalNameServer)
	require.True(t, present)
	require.Zero(t, server.Admin, "a wanted same-target DNS server must be re-enabled, not deleted")
	require.False(t, instance.NeedReload())
}
