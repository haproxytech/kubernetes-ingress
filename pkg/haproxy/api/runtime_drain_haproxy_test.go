package api

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/instance"
	rutracker "github.com/haproxytech/kubernetes-ingress/pkg/runtime-update-tracker"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	"github.com/stretchr/testify/require"
)

func TestHAProxyDrainSurvivesCommittedCleanupAndQuietRetries(t *testing.T) {
	instance.Reset()
	rutracker.GetRuntimeUpdateTracker().Reset()
	t.Cleanup(func() { instance.Reset(); rutracker.GetRuntimeUpdateTracker().Reset() })
	var oldRequests atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	oldUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if oldRequests.Add(1) == 1 {
			close(entered)
		}
		<-release
		_, _ = io.WriteString(w, "old")
	}))
	t.Cleanup(oldUpstream.Close)
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	wantedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "wanted") }))
	t.Cleanup(wantedUpstream.Close)
	oldHost, oldPortString, err := net.SplitHostPort(oldUpstream.Listener.Addr().String())
	require.NoError(t, err)
	oldPort, err := strconv.ParseInt(oldPortString, 10, 64)
	require.NoError(t, err)
	wantedHost, wantedPortString, err := net.SplitHostPort(wantedUpstream.Listener.Addr().String())
	require.NoError(t, err)
	wantedPort, err := strconv.ParseInt(wantedPortString, 10, 64)
	require.NoError(t, err)

	// Keep a wanted READY sibling at zero weight so the held request must reach
	// old, and new requests must fail rather than reach old once it is in MAINT.
	h := startServerHAProxy(t, "backend be\n server wanted "+wantedUpstream.Listener.Addr().String()+" weight 0\n")
	c := h.client
	c.BackendCreatePermanently(models.BackendBase{Name: "be", Mode: "http", From: "haproxytech"})
	require.NoError(t, c.BackendServerCreateOrUpdate("be", models.Server{
		Name: "wanted", Address: wantedHost, Port: &wantedPort,
		ServerParams: models.ServerParams{Maintenance: "disabled", Weight: utils.PtrInt64(0)},
	}))
	old := models.Server{Name: "old", Address: oldHost, Port: &oldPort, ServerParams: models.ServerParams{Maintenance: "disabled"}}
	require.NoError(t, c.BackendServerRuntimeCreate(&models.Backend{BackendBase: models.BackendBase{Name: "be"}}, old, nil))
	require.NoError(t, c.BackendServerCreateOrUpdate("be", old))
	require.NoError(t, c.APIStartTransaction())
	require.NoError(t, c.APIFinalCommitTransaction())
	c.APIDisposeTransaction()
	require.False(t, instance.NeedReload())

	held, err := net.Dial("unix", h.traffic)
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })
	require.NoError(t, held.SetDeadline(time.Now().Add(10*time.Second)))
	_, err = io.WriteString(held, "GET /hold HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n")
	require.NoError(t, err)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the old server did not receive the held request")
	}

	k := store.NewK8sStore(utils.OSArgs{})
	owner := &store.RuntimeBackend{Name: "be", HAProxySrvs: map[string]*store.HAProxySrv{
		"old":    {Name: "old", Address: oldHost, Port: oldPort},
		"wanted": {Name: "wanted", Address: wantedHost, Port: wantedPort},
	}}
	k.GetNamespace("ns").HAProxyRuntime["svc"] = map[string]*store.RuntimeBackend{"http": owner}
	owner.SetEndpoints(store.RuntimeEndpoints{{Address: wantedHost, Port: wantedPort}: {}})
	require.NoError(t, c.SyncBackendSrvs(owner))
	require.False(t, owner.HAProxySrvs["old"].Deleted, "the real active request must make deletion busy")
	cycle := func() {
		t.Helper()
		require.NoError(t, c.APIStartTransaction())
		require.NoError(t, c.DeleteMaintServers(owner))
		require.NoError(t, c.APIFinalCommitTransaction())
		c.APIDisposeTransaction()
		k.Clean()
		require.False(t, instance.NeedReload())
	}
	cycle()
	configuration, err := os.ReadFile(h.config)
	require.NoError(t, err)
	require.NotContains(t, string(configuration), "server old ")
	require.Contains(t, string(configuration), "server wanted ")
	require.True(t, k.HasPendingServerWork())
	state, err := c.BackendServerRuntimeGet("be", "old")
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Equal(t, "maint", state.AdminState)

	fresh, err := net.Dial("unix", h.traffic)
	require.NoError(t, err)
	require.NoError(t, fresh.SetDeadline(time.Now().Add(3*time.Second)))
	_, err = io.WriteString(fresh, "GET /fresh HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n")
	require.NoError(t, err)
	response, err := http.ReadResponse(bufio.NewReader(fresh), &http.Request{Method: http.MethodGet})
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode, "removed old must not receive new requests")
	_ = response.Body.Close()
	_ = fresh.Close()
	require.EqualValues(t, 1, oldRequests.Load())
	cycle() // No endpoints event: still busy, still retryable, still no reload.
	require.True(t, k.HasPendingServerWork())
	wanted, err := c.BackendServerRuntimeGet("be", "wanted")
	require.NoError(t, err)
	require.Equal(t, "ready", wanted.AdminState)

	releaseOnce.Do(func() { close(release) })
	response, err = http.ReadResponse(bufio.NewReader(held), &http.Request{Method: http.MethodGet})
	require.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "old", string(body), "the established request drains normally")
	_ = response.Body.Close()
	_ = held.Close()
	oldUpstream.CloseClientConnections()
	deadline := time.Now().Add(3 * time.Second)
	for k.HasPendingServerWork() && time.Now().Before(deadline) {
		cycle()
		if k.HasPendingServerWork() {
			time.Sleep(10 * time.Millisecond)
		}
	}
	require.False(t, k.HasPendingServerWork(), "a later quiet cycle deletes the drained process server and consumes its tombstone")
	state, err = c.BackendServerRuntimeGet("be", "old")
	require.NoError(t, err)
	require.Nil(t, state)
	require.Contains(t, owner.HAProxySrvs, "wanted")
}
