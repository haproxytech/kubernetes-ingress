package api

import (
	"testing"

	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/stretchr/testify/require"
)

// v3.2 keeps retired servers as slots for later endpoints instead of deleting them.
func TestSyncBackendSrvsRetirementAndReturn(t *testing.T) {
	a := store.RuntimeEndpoint{Address: "192.0.2.1", Port: 8080}
	b := store.RuntimeEndpoint{Address: "192.0.2.2", Port: 8080}
	retiring := &store.HAProxySrv{Name: "SRV_1", Address: a.Address, Port: a.Port}
	surviving := &store.HAProxySrv{Name: "SRV_2", Address: b.Address, Port: b.Port}
	survivorBefore := *surviving
	backend := &store.RuntimeBackend{
		Name:      "be",
		Endpoints: store.RuntimeEndpoints{b: {}},
		HAProxySrvs: []*store.HAProxySrv{
			retiring,
			surviving,
		},
	}
	rt := &serverCommandRuntime{}
	client := &clientNative{nativeAPI: serverCommandClient{rt: rt}}

	require.NoError(t, client.SyncBackendSrvs(backend))
	require.Equal(t, []string{"set server be/SRV_1 state maint;"}, rt.commands)
	require.Empty(t, retiring.Address)
	require.Equal(t, int64(1), retiring.Port)
	require.True(t, retiring.Modified)
	require.Equal(t, survivorBefore, *surviving)
	require.False(t, backend.DynUpdateFailed)

	rt.commands = nil
	retiring.Modified = false
	backend.Endpoints = store.RuntimeEndpoints{a: {}, b: {}}
	require.NoError(t, client.SyncBackendSrvs(backend))
	require.Equal(t, []string{"set server be/SRV_1 addr 192.0.2.1 port 8080;set server be/SRV_1 state ready;"}, rt.commands)
	require.Equal(t, a.Address, retiring.Address)
	require.Equal(t, a.Port, retiring.Port)
	require.Equal(t, survivorBefore, *surviving)
	require.False(t, backend.DynUpdateFailed)
}
