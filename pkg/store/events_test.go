package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEventEndpointsLastSliceDeletionSyncsServers pins that deleting the last
// EndpointSlice converges the tracked servers through the runtime: the empty-endpoints
// branch used to blank the slots in the store only, leaving them active in the process
// until an unrelated reload.
func TestEventEndpointsLastSliceDeletionSyncsServers(t *testing.T) {
	k := &K8s{Namespaces: map[string]*Namespace{}}
	ns := k.GetNamespace("ns")
	ns.Endpoints["svc"] = map[string]*Endpoints{
		"slice": {
			Namespace: "ns", Service: "svc", SliceName: "slice", Status: ADDED,
			Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.1": {}}}},
		},
	}
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{
		"http": {
			Name: "be",
			HAProxySrvs: map[string]*HAProxySrv{
				"SRV_1": {Name: "SRV_1", Address: "10.0.0.1", Port: 80},
			},
		},
	}

	var synced []*RuntimeBackend
	sync := func(backend *RuntimeBackend) error {
		synced = append(synced, backend)
		return nil
	}
	deleted := &Endpoints{
		Namespace: "ns", Service: "svc", SliceName: "slice", Status: DELETED,
		Ports: map[string]*PortEndpoints{"http": {Port: 80}},
	}

	require.True(t, k.EventEndpoints(ns, deleted, sync))

	require.Len(t, synced, 1, "the last slice deletion must tell the runtime")
	require.Empty(t, synced[0].Endpoints)
	srv := ns.HAProxyRuntime["svc"]["http"].HAProxySrvs["SRV_1"]
	require.NotNil(t, srv)
	require.Empty(t, srv.Address, "the slot must be disabled in the store")
	require.Equal(t, int64(1), srv.Port)
	require.True(t, srv.Modified)
}

// TestEventEndpointsLastSliceDeletionWithNilSync pins that a caller without a runtime
// to sync - the controller namespace bootstrap - is not required to provide one.
func TestEventEndpointsLastSliceDeletionWithNilSync(t *testing.T) {
	k := &K8s{Namespaces: map[string]*Namespace{}}
	ns := k.GetNamespace("ns")
	ns.Endpoints["svc"] = map[string]*Endpoints{
		"slice": {Namespace: "ns", Service: "svc", SliceName: "slice", Status: ADDED},
	}
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{
		"http": {Name: "be", HAProxySrvs: map[string]*HAProxySrv{"SRV_1": {Name: "SRV_1", Address: "10.0.0.1", Port: 80}}},
	}
	deleted := &Endpoints{Namespace: "ns", Service: "svc", SliceName: "slice", Status: DELETED}

	require.NotPanics(t, func() {
		k.EventEndpoints(ns, deleted, nil)
	})
}
