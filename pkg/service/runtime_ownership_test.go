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

func ownershipClient(t *testing.T) (api.HAProxyClient, *haproxytest.Runtime) {
	t.Helper()
	instance.Reset()
	t.Cleanup(instance.Reset)
	process, socket := haproxytest.NewRuntime(t)
	cfg, binary, _ := haproxytest.Configuration(t)
	client, err := api.New(filepath.Join(t.TempDir(), "transactions"), cfg, binary, socket)
	require.NoError(t, err)
	t.Cleanup(client.APIDisposeTransaction)
	return client, process
}

func ownershipService(name, ingressName string) *Service {
	s := newServiceForTest("svc", "ns", "", []store.ServicePort{{Name: "http", Port: 80}}, &store.IngressPath{
		SvcName: "svc", SvcNamespace: "ns", SvcPortString: "http",
		SvcPortResolved: &store.ServicePort{Name: "http", Port: 80},
	})
	s.backend = &models.Backend{BackendBase: models.BackendBase{Name: name}}
	if ingressName != "" {
		s.standalone = true
		s.ingress = &store.Ingress{IngressCore: store.IngressCore{Name: ingressName, Namespace: "ns"}}
	}
	return s
}

func seedOwnershipBackend(t *testing.T, client api.HAProxyClient, name, server string) {
	t.Helper()
	client.BackendCreateOrUpdate(models.BackendBase{Name: name, Mode: "http", From: "haproxytech"})
	if server != "" {
		require.NoError(t, client.BackendServerCreateOrUpdate(name, newActiveServer(server, "10.0.0.1", 80)))
	}
}

func TestStandaloneRemovalsHaveIndependentOwners(t *testing.T) {
	client, process := ownershipClient(t)
	k := store.NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	for _, name := range []string{"standalone_a", "standalone_b"} {
		seedOwnershipBackend(t, client, name, "old")
		process.Add(name, "old", "10.0.0.1", 80)
		process.Busy(name, "old", true)
		ownershipService(name, name).HandleHAProxySrvs(k, client)
	}
	for _, name := range []string{"standalone_a", "standalone_b"} {
		server, present := process.Server(name, "old")
		require.True(t, present)
		require.NotZero(t, server.Admin&1, "each real backend must be disabled independently")
	}
	require.Contains(t, ns.HAProxyRuntimeStandalone["svc"]["http"], "standalone_a")
	require.Contains(t, ns.HAProxyRuntimeStandalone["svc"]["http"], "standalone_b")
	a := ns.HAProxyRuntimeStandalone["svc"]["http"]["standalone_a"]
	b := ns.HAProxyRuntimeStandalone["svc"]["http"]["standalone_b"]
	require.NotSame(t, a, b)
	require.NotSame(t, a.HAProxySrvs["old"], b.HAProxySrvs["old"])
	require.False(t, instance.NeedReload())
}

func TestStandaloneOwnerSeedsFreshDesiredEndpoints(t *testing.T) {
	client, _ := ownershipClient(t)
	k := store.NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	k.EventEndpoints(ns, &store.Endpoints{
		Namespace: "ns", Service: "svc", SliceName: "slice", Status: store.ADDED,
		Ports: map[string]*store.PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
	}, nil)
	endpoint := store.RuntimeEndpoint{Address: "10.0.0.2", Port: 80}
	for _, name := range []string{"ordinary", "standalone_a", "standalone_b"} {
		seedOwnershipBackend(t, client, name, "")
	}
	ownershipService("ordinary", "").HandleHAProxySrvs(k, client)
	require.Empty(t, ns.HAProxyRuntime["svc"]["http"].Endpoints, "ordinary rendering consumes its endpoint worklist")
	for _, name := range []string{"standalone_a", "standalone_b"} {
		ownershipService(name, name).HandleHAProxySrvs(k, client)
		server, err := client.BackendServerGet(endpoint.ComputeServerName(), name)
		require.NoError(t, err)
		require.NotNil(t, server, "standalone rendering must seed from live slices, not a consumed ordinary worklist")
		require.Equal(t, "10.0.0.2", server.Address)
	}
	require.Equal(t, "ordinary", ns.HAProxyRuntime["svc"]["http"].Name, "standalone rendering must not rename the ordinary owner")
}

func TestRemovedServerTombstoneSurvivesUntilSuccessfulCleanup(t *testing.T) {
	client, _ := ownershipClient(t)
	k := store.NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	seedOwnershipBackend(t, client, "ordinary", "old")
	owner := &store.RuntimeBackend{Name: "ordinary", HAProxySrvs: map[string]*store.HAProxySrv{}}
	ns.HAProxyRuntime["svc"] = map[string]*store.RuntimeBackend{"http": owner}
	ownershipService("ordinary", "").HandleHAProxySrvs(k, client)

	require.Contains(t, owner.HAProxySrvs, "old", "even an already-absent runtime server needs durable file-cleanup ownership")
	require.True(t, owner.HAProxySrvs["old"].Deleted)
	require.True(t, owner.HAProxySrvs["old"].Modified)
	// No Clean on a failed commit: rendering again must retain and re-stage it.
	ownershipService("ordinary", "").HandleHAProxySrvs(k, client)
	require.Contains(t, owner.HAProxySrvs, "old")
	k.Clean()
	require.NotContains(t, owner.HAProxySrvs, "old", "only successful cleanup consumes the tombstone")
}

func TestExternalNameReturnCancelsPendingRemoval(t *testing.T) {
	client, process := ownershipClient(t)
	k := store.NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	seedOwnershipBackend(t, client, "ordinary", externalNameServer)
	require.NoError(t, client.BackendServerCreateOrUpdate("ordinary", newActiveServer(externalNameServer, "api.example.com", 80)))
	process.Add("ordinary", externalNameServer, "10.0.0.1", 80)
	owner := &store.RuntimeBackend{Name: "ordinary", HAProxySrvs: map[string]*store.HAProxySrv{
		externalNameServer: {Name: externalNameServer, Port: 1},
	}}
	ns.HAProxyRuntime["svc"] = map[string]*store.RuntimeBackend{"http": owner}
	svc := ownershipService("ordinary", "")
	svc.resource.DNS = "api.example.com"
	svc.HandleHAProxySrvs(k, client)

	require.NotContains(t, owner.HAProxySrvs, externalNameServer, "desired ExternalName rendering must cancel its pending removal")
	require.NoError(t, client.DeleteMaintServers(owner))
	server, present := process.Server("ordinary", externalNameServer)
	require.True(t, present, "the late removal sweep must not delete the desired ExternalName server")
	require.Zero(t, server.Admin)
	require.False(t, instance.NeedReload())
}

func TestServiceTypeChangeSeedsRetainedOwnerFromLiveSlices(t *testing.T) {
	client, _ := ownershipClient(t)
	k := store.NewK8sStore(utils.OSArgs{})
	ns := k.GetNamespace("ns")
	seedOwnershipBackend(t, client, "ordinary", externalNameServer)
	ns.Endpoints["svc"] = map[string]*store.Endpoints{"slice": {
		Namespace: "ns", Service: "svc", SliceName: "slice",
		Ports: map[string]*store.PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
	}}
	ns.HAProxyRuntime["svc"] = map[string]*store.RuntimeBackend{"http": {
		Name: "ordinary", HAProxySrvs: map[string]*store.HAProxySrv{"old": {Name: "old", Port: 1}},
	}}
	svc := ownershipService("ordinary", "")
	svc.resource.Status = store.MODIFIED
	svc.HandleHAProxySrvs(k, client)
	endpoint := store.RuntimeEndpoint{Address: "10.0.0.2", Port: 80}
	server, err := client.BackendServerGet(endpoint.ComputeServerName(), "ordinary")
	require.NoError(t, err)
	require.NotNil(t, server, "a retained DNS-removal owner cannot hide pod endpoints after a Service type change")
	require.Equal(t, "10.0.0.2", server.Address)
}

func TestRuntimeOwnerFollowsActualBackendNaming(t *testing.T) {
	for _, tt := range []struct {
		name, port, ingress, want             string
		standalone, defaultBackend, dedicated bool
	}{
		{name: "ordinary", port: "http", want: "ns_svc_svc_http"},
		{name: "standalone", port: "http", ingress: "ing", standalone: true, dedicated: true, want: "ns_ing_svc_svc_http"},
		{name: "standalone default", port: "http", ingress: "ing", standalone: true, defaultBackend: true, dedicated: true, want: "ns_ing_svc_svc_http"},
		{name: "nil ingress stays ordinary", port: "http", standalone: true, want: "ns_svc_svc_http"},
		{name: "unnamed port", want: "ns_svc_svc_80"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, _ := ownershipClient(t)
			k := store.NewK8sStore(utils.OSArgs{})
			ns := k.GetNamespace("ns")
			k.EventEndpoints(ns, &store.Endpoints{
				Namespace: "ns", Service: "svc", SliceName: "slice", Status: store.ADDED,
				Ports: map[string]*store.PortEndpoints{tt.port: {Port: 80, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
			}, nil)
			svc := newServiceForTest("svc", "ns", "", []store.ServicePort{{Name: tt.port, Port: 80}}, &store.IngressPath{
				SvcNamespace: "ns", SvcName: "svc", SvcPortInt: 80, IsDefaultBackend: tt.defaultBackend,
			})
			svc.standalone = tt.standalone
			if tt.ingress != "" {
				svc.ingress = &store.Ingress{IngressCore: store.IngressCore{Name: tt.ingress, Namespace: "ns"}}
			}
			name, err := svc.GetBackendName()
			require.NoError(t, err)
			require.Equal(t, tt.want, name)
			svc.backend = &models.Backend{BackendBase: models.BackendBase{Name: name}}
			seedOwnershipBackend(t, client, name, "")
			svc.HandleHAProxySrvs(k, client)
			var owner *store.RuntimeBackend
			if tt.dedicated {
				owner = ns.HAProxyRuntimeStandalone["svc"][tt.port][name]
				require.Empty(t, ns.HAProxyRuntime["svc"][tt.port].Name, "dedicated rendering cannot rename the ordinary placeholder")
			} else {
				owner = ns.HAProxyRuntime["svc"][tt.port]
				require.Empty(t, ns.HAProxyRuntimeStandalone)
			}
			require.NotNil(t, owner)
			require.Equal(t, name, owner.Name)
			require.Len(t, owner.HAProxySrvs, 1)
		})
	}
}
