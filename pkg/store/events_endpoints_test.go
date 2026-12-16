// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package store

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

// syncRuntimeServers mirrors SyncBackendSrvs: servers matching no endpoint are
// disabled and the endpoints map is consumed to fill the free slots.
func syncRuntimeServers(backend *RuntimeBackend) error {
	var disabled []*HAProxySrv
	for _, srv := range backend.HAProxySrvs {
		endpoint := RuntimeEndpoint{Address: srv.Address, Port: srv.Port}
		if _, ok := backend.Endpoints[endpoint]; ok {
			delete(backend.Endpoints, endpoint)
		} else {
			srv.Address, srv.Port, srv.Modified = "", 1, true
			disabled = append(disabled, srv)
		}
	}
	for _, endpoint := range backend.Endpoints.Sorted() {
		if len(disabled) == 0 {
			break
		}
		disabled[0].Address, disabled[0].Port, disabled[0].Modified = endpoint.Address, endpoint.Port, true
		disabled = disabled[1:]
		delete(backend.Endpoints, endpoint)
	}
	return nil
}

// TestEventEndpointsPortRemovedFromSliceIsRetired: a port the slices of a
// Service no longer expose must lose its endpoints and servers, in shared and
// standalone backends, or a Service still declaring that port keeps routing to
// the removed destinations.
func TestEventEndpointsPortRemovedFromSliceIsRetired(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	slice := func(status Status, ports map[string]*PortEndpoints) *Endpoints {
		return &Endpoints{SliceName: "web-a", Namespace: "ns", Service: "web", Status: status, Ports: ports}
	}

	require.True(t, k.EventEndpoints(ns, slice(ADDED, map[string]*PortEndpoints{
		"http":  {Port: 8080, Addresses: map[string]struct{}{"10.0.0.1": {}}},
		"admin": {Port: 9090, Addresses: map[string]struct{}{"10.0.0.1": {}}},
	}), syncRuntimeServers))
	runtime := ns.HAProxyRuntime["web"]
	runtime["http"].Name = "ns_svc_web_http"
	runtime["http"].HAProxySrvs = []*HAProxySrv{{Name: "SRV_1", Address: "10.0.0.1", Port: 8080}}
	runtime["admin"].Name = "ns_svc_web_admin"
	runtime["admin"].HAProxySrvs = []*HAProxySrv{{Name: "SRV_1", Address: "10.0.0.1", Port: 9090}}
	ns.HAProxyRuntimeStandalone["web"]["admin"] = map[string]*RuntimeBackend{
		"ns_ing_svc_web_admin": {
			Name:        "ns_ing_svc_web_admin",
			HAProxySrvs: []*HAProxySrv{{Name: "SRV_1", Address: "10.0.0.1", Port: 9090}},
		},
	}
	k.Clean()

	require.True(t, k.EventEndpoints(ns, slice(MODIFIED, map[string]*PortEndpoints{
		"http": {Port: 8080, Addresses: map[string]struct{}{"10.0.0.1": {}}},
	}), syncRuntimeServers))

	admin := ns.HAProxyRuntime["web"]["admin"]
	require.Empty(t, admin.Endpoints)
	require.Equal(t, "ns_svc_web_admin", admin.Name)
	require.Len(t, admin.HAProxySrvs, 1)
	require.Empty(t, admin.HAProxySrvs[0].Address, "the removed port's server must be retired")
	require.Equal(t, int64(1), admin.HAProxySrvs[0].Port)
	require.True(t, admin.HAProxySrvs[0].Modified)

	adminStandalone := ns.HAProxyRuntimeStandalone["web"]["admin"]["ns_ing_svc_web_admin"]
	require.Empty(t, adminStandalone.Endpoints)
	require.Len(t, adminStandalone.HAProxySrvs, 1)
	require.Empty(t, adminStandalone.HAProxySrvs[0].Address)
	require.Equal(t, int64(1), adminStandalone.HAProxySrvs[0].Port)

	http := ns.HAProxyRuntime["web"]["http"]
	require.Len(t, http.HAProxySrvs, 1)
	require.Equal(t, "10.0.0.1", http.HAProxySrvs[0].Address, "the remaining port must keep its server")
	require.Equal(t, int64(8080), http.HAProxySrvs[0].Port)

	// The port comes back: the retired server is handed back for reuse.
	k.Clean()
	require.True(t, k.EventEndpoints(ns, slice(MODIFIED, map[string]*PortEndpoints{
		"http":  {Port: 8080, Addresses: map[string]struct{}{"10.0.0.1": {}}},
		"admin": {Port: 9090, Addresses: map[string]struct{}{"10.0.0.1": {}}},
	}), syncRuntimeServers))

	admin = ns.HAProxyRuntime["web"]["admin"]
	require.Len(t, admin.HAProxySrvs, 1)
	require.Equal(t, "10.0.0.1", admin.HAProxySrvs[0].Address)
	require.Equal(t, int64(9090), admin.HAProxySrvs[0].Port)
	require.True(t, admin.HAProxySrvs[0].Modified)

	adminStandalone = ns.HAProxyRuntimeStandalone["web"]["admin"]["ns_ing_svc_web_admin"]
	require.Len(t, adminStandalone.HAProxySrvs, 1)
	require.Equal(t, "10.0.0.1", adminStandalone.HAProxySrvs[0].Address)
	require.Equal(t, int64(9090), adminStandalone.HAProxySrvs[0].Port)
}

// TestEventEndpointsPortKeptByAnotherSlice: removing a port from one slice
// must not retire the destinations another slice of the same Service still
// exposes on that port.
func TestEventEndpointsPortKeptByAnotherSlice(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	slice := func(name string, status Status, ports map[string]*PortEndpoints) *Endpoints {
		return &Endpoints{SliceName: name, Namespace: "ns", Service: "web", Status: status, Ports: ports}
	}

	require.True(t, k.EventEndpoints(ns, slice("web-a", ADDED, map[string]*PortEndpoints{
		"http":  {Port: 8080, Addresses: map[string]struct{}{"10.0.0.1": {}}},
		"admin": {Port: 9090, Addresses: map[string]struct{}{"10.0.0.1": {}}},
	}), syncRuntimeServers))
	require.True(t, k.EventEndpoints(ns, slice("web-b", ADDED, map[string]*PortEndpoints{
		"admin": {Port: 9090, Addresses: map[string]struct{}{"10.0.0.2": {}}},
	}), syncRuntimeServers))
	admin := ns.HAProxyRuntime["web"]["admin"]
	admin.Name = "ns_svc_web_admin"
	admin.HAProxySrvs = []*HAProxySrv{
		{Name: "SRV_1", Address: "10.0.0.1", Port: 9090},
		{Name: "SRV_2", Address: "10.0.0.2", Port: 9090},
	}
	http := ns.HAProxyRuntime["web"]["http"]
	http.Name = "ns_svc_web_http"
	http.HAProxySrvs = []*HAProxySrv{{Name: "SRV_1", Address: "10.0.0.1", Port: 8080}}
	k.Clean()

	require.True(t, k.EventEndpoints(ns, slice("web-a", MODIFIED, map[string]*PortEndpoints{
		"http": {Port: 8080, Addresses: map[string]struct{}{"10.0.0.1": {}}},
	}), syncRuntimeServers))

	admin = ns.HAProxyRuntime["web"]["admin"]
	require.Len(t, admin.HAProxySrvs, 2)
	require.Empty(t, admin.HAProxySrvs[0].Address, "the destination only the edited slice exposed is gone")
	require.Equal(t, "10.0.0.2", admin.HAProxySrvs[1].Address, "the destination another slice still exposes must stay")
	http = ns.HAProxyRuntime["web"]["http"]
	require.Len(t, http.HAProxySrvs, 1)
	require.Equal(t, "10.0.0.1", http.HAProxySrvs[0].Address)
}

// TestEventEndpointsLastSliceDeletionSyncsServers pins that deleting the last
// EndpointSlice converges the tracked servers through the runtime instead of
// blanking the slots in the store only.
func TestEventEndpointsLastSliceDeletionSyncsServers(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	ns.Endpoints["svc"] = map[string]*Endpoints{
		"slice": {
			Namespace: "ns", Service: "svc", SliceName: "slice", Status: ADDED,
			Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.1": {}}}},
		},
	}
	ns.HAProxyRuntime["svc"] = map[string]*RuntimeBackend{
		"http": {
			Name:        "be",
			HAProxySrvs: []*HAProxySrv{{Name: "SRV_1", Address: "10.0.0.1", Port: 80}},
		},
	}
	var synced []*RuntimeBackend
	sync := func(backend *RuntimeBackend) error {
		synced = append(synced, backend)
		return syncRuntimeServers(backend)
	}
	deleted := &Endpoints{
		Namespace: "ns", Service: "svc", SliceName: "slice", Status: DELETED,
		Ports: map[string]*PortEndpoints{"http": {Port: 80}},
	}

	require.True(t, k.EventEndpoints(ns, deleted, sync))

	require.Len(t, synced, 1, "the last slice deletion must tell the runtime")
	require.Equal(t, "be", synced[0].Name)
	srv := ns.HAProxyRuntime["svc"]["http"].HAProxySrvs[0]
	require.Empty(t, srv.Address, "the slot must be disabled in the store")
	require.Equal(t, int64(1), srv.Port)
	require.True(t, srv.Modified)
}

// TestEventEndpointsNilSyncDoesNotPanic pins that a caller without a runtime to
// sync - the controller namespace bootstrap - is not required to provide one.
func TestEventEndpointsNilSyncDoesNotPanic(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	added := &Endpoints{
		Namespace: "ns", Service: "svc", SliceName: "slice", Status: ADDED,
		Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.1": {}}}},
	}
	require.True(t, k.EventEndpoints(ns, added, nil))
	ns.HAProxyRuntime["svc"]["http"].Name = "be"
	ns.HAProxyRuntime["svc"]["http"].HAProxySrvs = []*HAProxySrv{{Name: "SRV_1", Address: "10.0.0.1", Port: 80}}
	modified := &Endpoints{
		Namespace: "ns", Service: "svc", SliceName: "slice", Status: MODIFIED,
		Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
	}

	require.NotPanics(t, func() {
		k.EventEndpoints(ns, modified, nil)
	})
}

// TestEventEndpointsExternalNameIgnoresSlices pins that slices of an
// ExternalName Service are stored but never synced: the DNS target owns no
// pod-endpoint worklist.
func TestEventEndpointsExternalNameIgnoresSlices(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	ns.Services["web"] = &Service{Namespace: "ns", Name: "web", DNS: "example.com"}
	called := false
	sync := func(backend *RuntimeBackend) error {
		called = true
		return syncRuntimeServers(backend)
	}
	slice := &Endpoints{
		Namespace: "ns", Service: "web", SliceName: "web-a", Status: ADDED,
		Ports: map[string]*PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.1": {}}}},
	}

	require.False(t, k.EventEndpoints(ns, slice, sync))
	require.False(t, called)
	require.Empty(t, ns.HAProxyRuntime["web"])
	require.Contains(t, ns.Endpoints["web"], "web-a", "the slice is kept for a later type change")
}
