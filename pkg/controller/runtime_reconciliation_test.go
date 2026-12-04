package controller

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/api"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/instance"
	k8ssync "github.com/haproxytech/kubernetes-ingress/pkg/k8s/sync"
	"github.com/haproxytech/kubernetes-ingress/pkg/metrics"
	"github.com/haproxytech/kubernetes-ingress/pkg/service"
	"github.com/haproxytech/kubernetes-ingress/pkg/status"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	haproxytest "github.com/haproxytech/kubernetes-ingress/test/haproxy"
	"github.com/stretchr/testify/require"
)

type reconciliationProcess struct {
	reloads int
	failure error
	reload  func()
}

func (p *reconciliationProcess) Service(action string) (string, error) {
	if action == "reload" {
		p.reloads++
		if p.failure != nil {
			return "[ALERT] forced reload failure", p.failure
		}
		if p.reload != nil {
			p.reload()
		}
	}
	return "", nil
}
func (*reconciliationProcess) UseAuxFile(bool)          {}
func (*reconciliationProcess) SetAPI(api.HAProxyClient) {}

type reconciliationFixture struct {
	c       *HAProxyController
	runtime *haproxytest.Runtime
	process *reconciliationProcess
	reject  string
	renders int
	skip    map[string]bool
}

func newReconciliationFixture(t *testing.T, secondAppEndpoint bool) *reconciliationFixture {
	t.Helper()
	c := buildGlobalTestController(t)
	runtime, socket := haproxytest.NewRuntime(t)
	_, binary, reject := haproxytest.Configuration(t)
	client, err := api.New(c.haproxy.CfgDir, c.haproxy.MainCFGFile, binary, socket)
	require.NoError(t, err)
	c.haproxy.HAProxyClient = client
	c.haproxy.Env.Binary, c.haproxy.Env.RuntimeSocket = binary, socket
	c.haproxy.Certificates.SetAPI(client)
	require.NoError(t, client.UploadFrontends())
	c.prometheusMetricsManager = metrics.New()
	c.ready = true
	c.osArgs.DefaultBackendService = utils.NamespaceValue{Namespace: "unused", Name: "unused"}
	c.osArgs.EmptyIngressClass = true
	c.updateStatusManager = status.New(nil, "", true, true)
	f := &reconciliationFixture{c: c, runtime: runtime, reject: reject, skip: map[string]bool{}}
	f.process = &reconciliationProcess{reload: func() {
		runtime.ClearServers()
		for _, backend := range c.haproxy.BackendsGet() {
			runtime.Backend(backend.Name)
			for _, server := range backend.Servers {
				if server.Maintenance != "enabled" && server.Port != nil {
					runtime.Add(backend.Name, server.Name, server.Address, *server.Port)
				}
			}
		}
	}}
	c.haproxy.Process = f.process
	ns := c.store.GetNamespace("ns")
	for _, name := range []string{"app", "sibling"} {
		c.store.EventService(ns, &store.Service{
			Name: name, Namespace: "ns", Status: store.ADDED,
			Ports: []store.ServicePort{{Name: "http", Port: 80, Protocol: "http"}},
		})
	}
	addresses := map[string]struct{}{"10.0.0.1": {}}
	if secondAppEndpoint {
		addresses["10.0.0.3"] = struct{}{}
	}
	c.store.EventEndpoints(ns, &store.Endpoints{
		Namespace: "ns", Service: "app", SliceName: "app", Status: store.ADDED,
		Ports: map[string]*store.PortEndpoints{"http": {Port: 80, Addresses: addresses}},
	}, nil)
	c.store.EventEndpoints(ns, &store.Endpoints{
		Namespace: "ns", Service: "sibling", SliceName: "sibling", Status: store.ADDED,
		Ports: map[string]*store.PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.2": {}}}},
	}, nil)
	c.processIngress = func() {
		f.renders++
		for _, name := range []string{"app", "sibling"} {
			if f.skip[name] {
				continue
			}
			svc, err := service.New(c.store, &store.IngressPath{SvcNamespace: "ns", SvcName: name, SvcPortString: "http"},
				c.haproxy.Certificates, false, nil, c.store.ConfigMaps.Main.Annotations)
			require.NoError(t, err)
			require.NoError(t, svc.HandleBackend(c.store, c.haproxy, c.annotations))
			svc.HandleHAProxySrvs(c.store, c.haproxy)
		}
	}
	t.Cleanup(func() { c.haproxy.APIDisposeTransaction(); instance.Reset() })
	return f
}

func (f *reconciliationFixture) jobs(events ...k8ssync.SyncDataEvent) {
	f.c.eventChan = make(chan k8ssync.SyncDataEvent, len(events))
	for _, event := range events {
		f.c.eventChan <- event
	}
	close(f.c.eventChan)
	f.c.SyncData()
}

func commandEvent() k8ssync.SyncDataEvent { return k8ssync.SyncDataEvent{SyncType: k8ssync.COMMAND} }

func forceEvent() k8ssync.SyncDataEvent {
	return k8ssync.SyncDataEvent{SyncType: k8ssync.CUSTOM_RESOURCE}
}

func oldServerName() string {
	return (store.RuntimeEndpoint{Address: "10.0.0.1", Port: 80}).ComputeServerName()
}

func (f *reconciliationFixture) warm(t *testing.T) {
	t.Helper()
	f.jobs(forceEvent(), commandEvent())
	f.jobs(forceEvent(), commandEvent())
	require.False(t, f.c.store.HasPendingServerWork())
	server, present := f.runtime.Server("ns_svc_app_http", oldServerName())
	require.True(t, present)
	require.Zero(t, server.Admin)
	f.process.reloads = 0
}

func removalEvent(lastSlice bool) k8ssync.SyncDataEvent {
	data := &store.Endpoints{Namespace: "ns", Service: "app", SliceName: "app", Status: store.DELETED}
	if !lastSlice {
		data.Status = store.MODIFIED
		data.Ports = map[string]*store.PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.3": {}}}}
	}
	return k8ssync.SyncDataEvent{SyncType: k8ssync.ENDPOINTS, Namespace: "ns", Data: data}
}

func deleteAttempts(f *reconciliationFixture) int {
	count := 0
	for _, command := range f.runtime.Commands() {
		if command == "del server ns_svc_app_http/"+oldServerName() {
			count++
		}
	}
	return count
}

func requireSiblingLive(t *testing.T, f *reconciliationFixture) {
	t.Helper()
	name := (store.RuntimeEndpoint{Address: "10.0.0.2", Port: 80}).ComputeServerName()
	server, present := f.runtime.Server("ns_svc_sibling_http", name)
	require.True(t, present)
	require.Zero(t, server.Admin, "pending-only work must never consume the wanted sibling's empty endpoint worklist")
}

func TestQuietCommandsRetryDrainingServersThroughCommitAndClean(t *testing.T) {
	for _, lastSlice := range []bool{false, true} {
		t.Run(map[bool]string{false: "surviving_slice", true: "last_slice"}[lastSlice], func(t *testing.T) {
			f := newReconciliationFixture(t, !lastSlice)
			f.warm(t)
			f.runtime.Busy("ns_svc_app_http", oldServerName(), true)
			f.jobs(removalEvent(lastSlice), commandEvent())
			cfg, err := os.ReadFile(f.c.haproxy.MainCFGFile)
			require.NoError(t, err)
			require.NotContains(t, string(cfg), "10.0.0.1")
			require.True(t, f.c.store.HasPendingServerWork())
			owner := f.c.store.Namespaces["ns"].HAProxyRuntime["app"]["http"]
			require.Contains(t, owner.HAProxySrvs, oldServerName())
			require.False(t, owner.HAProxySrvs[oldServerName()].Modified)
			attempts, renders := deleteAttempts(f), f.renders

			f.jobs(commandEvent())
			require.Greater(t, deleteAttempts(f), attempts, "a quiet periodic COMMAND must retry a busy deletion")
			require.Equal(t, renders, f.renders, "a quiet retry converges through the socket alone")
			requireSiblingLive(t, f)
			f.runtime.Busy("ns_svc_app_http", oldServerName(), false)
			f.jobs(commandEvent())
			_, present := f.runtime.Server("ns_svc_app_http", oldServerName())
			require.False(t, present)
			require.False(t, f.c.store.HasPendingServerWork())
			require.Zero(t, f.process.reloads, "busy draining and eventual socket deletion require no reload")
			renders, requests := f.renders, len(f.runtime.Commands())
			f.jobs(commandEvent())
			require.Equal(t, renders, f.renders)
			require.Len(t, f.runtime.Commands(), requests, "stop waking once committed cleanup completes")
		})
	}
}

func TestFailedFinalCommitRepairsFromTombstoneOnQuietCommand(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(map[bool]string{false: "already_deleted", true: "still_draining"}[busy], func(t *testing.T) {
			f := newReconciliationFixture(t, false)
			f.warm(t)
			f.runtime.Busy("ns_svc_app_http", oldServerName(), busy)
			require.NoError(t, os.WriteFile(f.reject, []byte("reject"), 0o600))
			f.jobs(removalEvent(true), commandEvent())
			cfg, err := os.ReadFile(f.c.haproxy.MainCFGFile)
			require.NoError(t, err)
			require.Contains(t, string(cfg), "10.0.0.1", "failed final commit must leave the old committed file intact")
			restored, err := f.c.haproxy.BackendServerGet(oldServerName(), "ns_svc_app_http")
			require.NoError(t, err)
			require.NotNil(t, restored)
			require.Equal(t, "disabled", restored.Maintenance, "the controller restores its prior active configuration snapshot")
			require.True(t, f.c.store.HasPendingServerWork())
			require.NoError(t, os.Remove(f.reject))

			f.jobs(commandEvent())
			cfg, err = os.ReadFile(f.c.haproxy.MainCFGFile)
			require.NoError(t, err)
			require.NotContains(t, string(cfg), "10.0.0.1", "next quiet COMMAND must repair the rolled-back active entry")
			require.Contains(t, string(cfg), "10.0.0.2")
			requireSiblingLive(t, f)
			if busy {
				f.runtime.Busy("ns_svc_app_http", oldServerName(), false)
				f.jobs(commandEvent())
			}
			require.False(t, f.c.store.HasPendingServerWork())
			f.jobs(forceEvent(), commandEvent())
			again, err := os.ReadFile(f.c.haproxy.MainCFGFile)
			require.NoError(t, err)
			require.Equal(t, string(cfg), string(again), "unchanged later commit cannot resurrect the old IP")
			require.Zero(t, f.process.reloads)
		})
	}
}

func TestPendingOwnerRetriesEvenWhenServiceNoLongerRenders(t *testing.T) {
	f := newReconciliationFixture(t, false)
	f.warm(t)
	backend, err := f.c.haproxy.BackendGet("ns_svc_app_http")
	require.NoError(t, err)
	f.c.haproxy.BackendCreatePermanently(backend.BackendBase)
	f.skip["app"] = true
	f.runtime.Busy("ns_svc_app_http", oldServerName(), true)
	f.jobs(removalEvent(true), commandEvent())
	attempts := deleteAttempts(f)
	f.jobs(commandEvent())
	require.Greater(t, deleteAttempts(f), attempts, "pending owners must not depend on Service rendering")
	f.runtime.Busy("ns_svc_app_http", oldServerName(), false)
	f.jobs(commandEvent())
	require.False(t, f.c.store.HasPendingServerWork())
	require.Zero(t, f.process.reloads)
	requireSiblingLive(t, f)
}

func TestFailedReloadDoesNotConsumeRuntimeFailure(t *testing.T) {
	f := newReconciliationFixture(t, false)
	f.warm(t)
	owner := f.c.store.Namespaces["ns"].HAProxyRuntime["app"]["http"]
	owner.DynUpdateFailed = true
	f.process.failure = errors.New("reload failed")
	f.jobs(forceEvent(), commandEvent())
	require.True(t, owner.DynUpdateFailed, "failed reload cannot run successful store cleanup")
	require.True(t, f.c.store.HasPendingServerWork())
	f.process.failure = nil
	f.jobs(commandEvent())
	require.False(t, owner.DynUpdateFailed)
	require.False(t, f.c.store.HasPendingServerWork())
	require.Equal(t, 2, f.process.reloads)
}

// A reload that keeps failing must not be retried every sync period: the
// first quiet retry is immediate, later ones back off until one succeeds.
func TestPersistentReloadFailureBacksOffQuietRetries(t *testing.T) {
	f := newReconciliationFixture(t, false)
	f.warm(t)
	f.c.osArgs.SyncPeriod = 5 * time.Second
	owner := f.c.store.Namespaces["ns"].HAProxyRuntime["app"]["http"]
	owner.DynUpdateFailed = true
	f.process.failure = errors.New("reload failed")
	f.jobs(forceEvent(), commandEvent())
	require.Equal(t, 1, f.process.reloads)
	f.jobs(commandEvent())
	require.Equal(t, 2, f.process.reloads, "the first quiet retry runs immediately")
	f.jobs(commandEvent())
	require.Equal(t, 2, f.process.reloads, "a persistently failing reload must back off")
	f.c.serverWorkRetryDue = time.Time{}
	f.process.failure = nil
	f.jobs(commandEvent())
	require.Equal(t, 3, f.process.reloads)
	require.False(t, owner.DynUpdateFailed)
	require.False(t, f.c.store.HasPendingServerWork())
}

func TestStandaloneDefaultBackendOwnsAndRetriesItsServers(t *testing.T) {
	f := newReconciliationFixture(t, false)
	ns := f.c.store.Namespaces["ns"]
	ns.Services["app"].Annotations = map[string]string{"standalone-backend": "true"}
	registerDefaultBackendIngress(f.c.store, ns, "dedicated", "app")
	f.c.processIngress = func() { f.renders++; f.c.processIngressesDefaultImplementation() }
	f.jobs(forceEvent(), commandEvent())
	name := "ns_dedicated_svc_app_http"
	owner := ns.HAProxyRuntimeStandalone["app"]["http"][name]
	require.NotNil(t, owner, "spec.defaultBackend must register its real owner without passing through handlePath")
	require.Equal(t, name, owner.Name)
	server, present := f.runtime.Server(name, oldServerName())
	require.True(t, present)
	require.Zero(t, server.Admin)
	f.process.reloads = 0
	f.runtime.Busy(name, oldServerName(), true)
	f.jobs(removalEvent(true), commandEvent())
	server, present = f.runtime.Server(name, oldServerName())
	require.True(t, present)
	require.NotZero(t, server.Admin&1)
	f.jobs(commandEvent())
	f.runtime.Busy(name, oldServerName(), false)
	f.jobs(commandEvent())
	_, present = f.runtime.Server(name, oldServerName())
	require.False(t, present)
	require.False(t, f.c.store.HasPendingServerWork())
	require.Zero(t, f.process.reloads)
}

func TestReturningEndpointReusesOrRecreatesWithoutReload(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(map[bool]string{false: "already_deleted", true: "still_draining"}[busy], func(t *testing.T) {
			f := newReconciliationFixture(t, false)
			f.warm(t)
			f.runtime.Busy("ns_svc_app_http", oldServerName(), busy)
			f.jobs(removalEvent(true), commandEvent())
			attempts := deleteAttempts(f)
			returned := &store.Endpoints{
				Namespace: "ns", Service: "app", SliceName: "app", Status: store.ADDED,
				Ports: map[string]*store.PortEndpoints{"http": {Port: 80, Addresses: map[string]struct{}{"10.0.0.1": {}}}},
			}
			f.jobs(k8ssync.SyncDataEvent{SyncType: k8ssync.ENDPOINTS, Namespace: "ns", Data: returned}, commandEvent())
			server, present := f.runtime.Server("ns_svc_app_http", oldServerName())
			require.True(t, present)
			require.Zero(t, server.Admin, "the wanted server must be READY before the pending-only sweep")
			require.Equal(t, attempts, deleteAttempts(f), "the returning endpoint cancels its removal")
			require.False(t, f.c.store.HasPendingServerWork())
			require.Zero(t, f.process.reloads, "an existing backend can recreate the returned endpoint through the socket")
			requireSiblingLive(t, f)
		})
	}
}
