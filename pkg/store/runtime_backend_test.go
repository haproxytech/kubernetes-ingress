package store

import (
	"testing"

	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	"github.com/stretchr/testify/require"
)

func runtimeOwner(name, server, address string, port int64) *RuntimeBackend {
	return &RuntimeBackend{Name: name, HAProxySrvs: map[string]*HAProxySrv{server: {
		Name: server, Address: address, Port: port,
	}}}
}

func TestEndpointRemovalVisitsEveryRuntimeOwner(t *testing.T) {
	for _, removedPortOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "last_slice", true: "one_port_removed"}[removedPortOnly], func(t *testing.T) {
			k := NewK8sStore(utils.OSArgs{})
			ns := k.GetNamespace("ns")
			ns.Endpoints["svc"] = map[string]*Endpoints{"slice": {
				Namespace: "ns", Service: "svc", SliceName: "slice", Status: ADDED,
				Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.1": {}}}, "other": {Port: 81, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
			}}
			ordinary := runtimeOwner("ordinary", "old", "10.0.0.1", 80)
			a, b := runtimeOwner("a", "a_old", "10.0.0.1", 80), runtimeOwner("b", "b_old", "10.0.0.1", 80)
			other := runtimeOwner("other", "live", "10.0.0.2", 81)
			ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{"http": ordinary, "other": other}
			ns.HAProxyRuntimeStandalone["svc"] = map[string]map[string]*RuntimeBackend{"http": {"a": a, "b": b}}
			data := &Endpoints{Namespace: "ns", Service: "svc", SliceName: "slice", Status: DELETED}
			if removedPortOnly {
				data.Status = MODIFIED
				data.Ports = map[string]*PortEndpoints{"other": {Port: 81, Addresses: map[string]struct{}{"10.0.0.2": {}}}}
			}
			visited := map[string]bool{}
			require.True(t, k.EventEndpoints(ns, data, func(owner *RuntimeBackend) error {
				visited[owner.Name] = true
				// Snapshot at the boundary, not after the callback returns.
				if owner.Name != "other" || !removedPortOnly {
					require.Empty(t, owner.Endpoints)
					for _, server := range owner.HAProxySrvs {
						require.Empty(t, server.Address, "removed slots must already be disabled when sent to runtime")
						require.True(t, server.Modified)
					}
				} else {
					require.Equal(t, "10.0.0.2", owner.HAProxySrvs["live"].Address)
				}
				return nil
			}))
			require.Equal(t, map[string]bool{"ordinary": true, "a": true, "b": true, "other": true}, visited)
			require.Same(t, a, ns.HAProxyRuntimeStandalone["svc"]["http"]["a"])
			require.Same(t, b, ns.HAProxyRuntimeStandalone["svc"]["http"]["b"])
		})
	}
}

func TestEndpointChangesPreserveIndependentSlotsAndFailure(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	ordinary := runtimeOwner("ordinary", "shared_old", "10.0.0.1", 80)
	a := runtimeOwner("a", "a_old", "10.0.0.1", 80)
	a.DynUpdateFailed = true
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{"http": ordinary}
	ns.HAProxyRuntimeStandalone["svc"] = map[string]map[string]*RuntimeBackend{"http": {"a": a}}
	data := &Endpoints{
		Namespace: "ns", Service: "svc", SliceName: "slice", Status: MODIFIED,
		Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
	}
	k.EventEndpoints(ns, data, func(owner *RuntimeBackend) error {
		require.Len(t, owner.Endpoints, 1, "each owner receives an independent full desired worklist")
		for endpoint := range owner.Endpoints {
			delete(owner.Endpoints, endpoint)
		}
		return nil
	})
	require.Same(t, ordinary, ns.HAProxyRuntime["svc"]["http"])
	require.Same(t, a, ns.HAProxyRuntimeStandalone["svc"]["http"]["a"])
	require.True(t, a.DynUpdateFailed)
	require.Contains(t, a.HAProxySrvs, "a_old")
	require.NotContains(t, a.HAProxySrvs, "shared_old")
}

func TestCleanLastSliceKeepsPendingOwners(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	ns.Endpoints["svc"] = map[string]*Endpoints{"slice": {Namespace: "ns", Service: "svc", SliceName: "slice", Status: DELETED}}
	ordinary := runtimeOwner("ordinary", "pending", "", 1)
	ordinary.HAProxySrvs["pending"].Modified = true
	ordinary.HAProxySrvs["done"] = &HAProxySrv{Name: "done", Modified: true, Deleted: true}
	a := runtimeOwner("a", "pending", "", 1)
	a.HAProxySrvs["pending"].Modified = true
	b := runtimeOwner("b", "done", "", 1)
	b.HAProxySrvs["done"].Deleted = true
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{"http": ordinary}
	ns.HAProxyRuntimeStandalone["svc"] = map[string]map[string]*RuntimeBackend{"http": {"a": a, "b": b}}

	k.Clean()

	require.Same(t, ordinary, ns.HAProxyRuntime["svc"]["http"], "slice lifetime must not control pending runtime obligations")
	require.Same(t, a, ns.HAProxyRuntimeStandalone["svc"]["http"]["a"])
	require.Contains(t, ordinary.HAProxySrvs, "pending")
	require.NotContains(t, ordinary.HAProxySrvs, "done", "successful cleanup consumes confirmed-deleted tombstones")
	require.False(t, ordinary.HAProxySrvs["pending"].Modified)
	require.False(t, a.HAProxySrvs["pending"].Modified)
	require.NotContains(t, ns.HAProxyRuntimeStandalone["svc"]["http"], "b", "exhausted no-slice owners can be pruned")
	require.Empty(t, ns.Endpoints)
}

func TestCleanRuntimeFlagsWithoutEndpointSlices(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	a, b := runtimeOwner("a", "pending", "", 1), runtimeOwner("b", "pending", "", 1)
	a.HAProxySrvs["pending"].Modified, b.HAProxySrvs["pending"].Modified = true, true
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{"": a}
	ns.HAProxyRuntimeStandalone["svc"] = map[string]map[string]*RuntimeBackend{"": {"b": b}}
	k.Clean()
	require.False(t, a.HAProxySrvs["pending"].Modified)
	require.False(t, b.HAProxySrvs["pending"].Modified)
}

func TestOrphanSlicesDoNotSynchronizeExternalNameRemovals(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	ns.Services["svc"] = &Service{Name: "svc", Namespace: "ns", DNS: "api.example.com"}
	owner := runtimeOwner("dns_backend", "SRV_1", "", 1)
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{"http": owner}
	called := false
	data := &Endpoints{
		Namespace: "ns", Service: "svc", SliceName: "orphan", Status: ADDED,
		Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
	}
	k.EventEndpoints(ns, data, func(*RuntimeBackend) error { called = true; return nil })
	require.False(t, called, "orphan pod slices must not drive a DNS server's pending removal")
	require.Contains(t, ns.Endpoints["svc"], "orphan", "keep live slice data for a later Service type change")
	require.Empty(t, owner.Endpoints)
}

func TestSuccessfulRuntimeCleanupConsumesFailureFlags(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	owner := &RuntimeBackend{Name: "ordinary", DynUpdateFailed: true}
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{"http": owner}
	require.True(t, k.HasPendingServerWork())
	k.Clean()
	require.False(t, owner.DynUpdateFailed, "only successful cleanup consumes a runtime fallback obligation")
	require.False(t, k.HasPendingServerWork())
}
