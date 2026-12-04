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
