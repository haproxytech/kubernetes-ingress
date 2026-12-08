// Copyright 2019 HAProxy Technologies LLC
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

// TestEndpointsUpdateChangingOnlyThePortIsApplied: editing a Service's targetPort keeps the
// same pods, so the EndpointSlice update changes the port and nothing else. It must still
// count as a change, or the HAProxy servers keep sending traffic to the old port.
func TestEndpointsUpdateChangingOnlyThePortIsApplied(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	slice := func(port int64, status Status) *Endpoints {
		return &Endpoints{
			SliceName: "web-x7k2p", Namespace: "ns", Service: "web", Status: status,
			Ports: map[string]*PortEndpoints{"http": {Port: port, Addresses: map[string]struct{}{"10.0.0.1": {}}}},
		}
	}
	noSync := func(*RuntimeBackend) error { return nil }

	require.True(t, k.EventEndpoints(ns, slice(8080, ADDED), noSync))
	require.True(t, k.EventEndpoints(ns, slice(9090, MODIFIED), noSync), "a new port alone is a change")
	require.Equal(t, RuntimeEndpoints{{Address: "10.0.0.1", Port: 9090}: {}}, ns.HAProxyRuntime["web"]["http"].Endpoints)
	require.False(t, k.EventEndpoints(ns, slice(9090, MODIFIED), noSync), "the same slice again is not")
}

func portEndpoints(port int64, addresses ...string) *PortEndpoints {
	p := &PortEndpoints{Port: port, Addresses: map[string]struct{}{}}
	for _, address := range addresses {
		p.Addresses[address] = struct{}{}
	}
	return p
}

// retireStaleSrvs stands for SyncBackendSrvs: servers matching no endpoint lose their address.
func retireStaleSrvs(backend *RuntimeBackend) error {
	for _, srv := range backend.HAProxySrvs {
		if _, ok := backend.Endpoints[RuntimeEndpoint{Address: srv.Address, Port: srv.Port}]; !ok {
			srv.Address, srv.Port, srv.Modified = "", 1, true
		}
	}
	return nil
}

// withServer records the HAProxy backend and server the service handler creates for a port.
func withServer(backend *RuntimeBackend, name string, port int64) *RuntimeBackend {
	backend.Name = name
	backend.HAProxySrvs = map[string]*HAProxySrv{"SRV_1": {Name: "SRV_1", Address: "10.0.0.1", Port: port}}
	return backend
}

// TestEndpointsPortRemovedFromSliceIsRetired: a port the slices of a Service no longer expose
// must lose its endpoints and servers, in shared and standalone backends, or a Service still
// declaring that port keeps routing to the removed destinations.
func TestEndpointsPortRemovedFromSliceIsRetired(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	slice := func(status Status, ports map[string]*PortEndpoints) *Endpoints {
		return &Endpoints{SliceName: "web-a", Namespace: "ns", Service: "web", Status: status, Ports: ports}
	}

	require.True(t, k.EventEndpoints(ns, slice(ADDED, map[string]*PortEndpoints{
		"http":  portEndpoints(8080, "10.0.0.1"),
		"admin": portEndpoints(9090, "10.0.0.1"),
	}), retireStaleSrvs))
	runtime := ns.HAProxyRuntime["web"]
	withServer(runtime["http"], "ns_svc_web_http", 8080)
	withServer(runtime["admin"], "ns_svc_web_admin", 9090)
	standalone := withServer(&RuntimeBackend{}, "ns_svc_web_admin_standalone", 9090)
	ns.HAProxyRuntimeStandalone["web"]["admin"] = map[string]*RuntimeBackend{"standalone": standalone}
	k.Clean()

	require.True(t, k.EventEndpoints(ns, slice(MODIFIED, map[string]*PortEndpoints{
		"http": portEndpoints(8080, "10.0.0.1"),
	}), retireStaleSrvs))
	k.Clean()

	admin := ns.HAProxyRuntime["web"]["admin"]
	require.Empty(t, admin.Endpoints)
	require.Equal(t, "ns_svc_web_admin", admin.Name)
	require.Empty(t, admin.HAProxySrvs["SRV_1"].Address, "the removed port's server must be retired")
	adminStandalone := ns.HAProxyRuntimeStandalone["web"]["admin"]["standalone"]
	require.Empty(t, adminStandalone.Endpoints)
	require.Empty(t, adminStandalone.HAProxySrvs["SRV_1"].Address)

	http := ns.HAProxyRuntime["web"]["http"]
	require.Equal(t, RuntimeEndpoints{{Address: "10.0.0.1", Port: 8080}: {}}, http.Endpoints)
	require.Equal(t, "10.0.0.1", http.HAProxySrvs["SRV_1"].Address, "the remaining port must keep its server")

	// The port comes back: the retired server is handed back for reuse.
	var synced *RuntimeBackend
	require.True(t, k.EventEndpoints(ns, slice(MODIFIED, map[string]*PortEndpoints{
		"http":  portEndpoints(8080, "10.0.0.1"),
		"admin": portEndpoints(9090, "10.0.0.1"),
	}), func(backend *RuntimeBackend) error {
		if backend.Name == "ns_svc_web_admin" {
			synced = backend
		}
		return nil
	}))
	require.NotNil(t, synced)
	require.Equal(t, RuntimeEndpoints{{Address: "10.0.0.1", Port: 9090}: {}}, synced.Endpoints)
	require.Contains(t, synced.HAProxySrvs, "SRV_1")
}

// TestEndpointsPortKeptByAnotherSlice: removing a port from one slice must not retire the
// destinations another slice of the same Service still exposes on that port.
func TestEndpointsPortKeptByAnotherSlice(t *testing.T) {
	k := NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	slice := func(name string, status Status, ports map[string]*PortEndpoints) *Endpoints {
		return &Endpoints{SliceName: name, Namespace: "ns", Service: "web", Status: status, Ports: ports}
	}

	require.True(t, k.EventEndpoints(ns, slice("web-a", ADDED, map[string]*PortEndpoints{
		"http":  portEndpoints(8080, "10.0.0.1"),
		"admin": portEndpoints(9090, "10.0.0.1"),
	}), retireStaleSrvs))
	require.True(t, k.EventEndpoints(ns, slice("web-b", ADDED, map[string]*PortEndpoints{
		"admin": portEndpoints(9090, "10.0.0.2"),
	}), retireStaleSrvs))
	k.Clean()

	require.True(t, k.EventEndpoints(ns, slice("web-a", MODIFIED, map[string]*PortEndpoints{
		"http": portEndpoints(8080, "10.0.0.1"),
	}), retireStaleSrvs))
	k.Clean()

	require.Equal(t, RuntimeEndpoints{{Address: "10.0.0.2", Port: 9090}: {}}, ns.HAProxyRuntime["web"]["admin"].Endpoints)
	require.Equal(t, RuntimeEndpoints{{Address: "10.0.0.1", Port: 8080}: {}}, ns.HAProxyRuntime["web"]["http"].Endpoints)
}
