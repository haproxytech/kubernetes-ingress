package api

import (
	"context"
	"path/filepath"
	"testing"

	clientnative "github.com/haproxytech/client-native/v6"
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/client-native/v6/options"
	"github.com/haproxytech/client-native/v6/runtime"
	runtimeoptions "github.com/haproxytech/client-native/v6/runtime/options"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	"github.com/stretchr/testify/require"
)

func addServerFixture() models.Server {
	return models.Server{
		Name:         "s01",
		Address:      "10.0.0.1",
		Port:         utils.PtrInt64(8080),
		ServerParams: models.ServerParams{Maintenance: "disabled"},
	}
}

func TestBuildAddServerSpecUsesDefaultsSectionCheck(t *testing.T) {
	// Plain Ingress without the `check` annotation leaves the backend default-server nil.
	backend := &models.Backend{BackendBase: models.BackendBase{Name: "be"}}
	sectionDefaults := &models.DefaultServer{ServerParams: models.ServerParams{Check: "enabled", Inter: utils.PtrInt64(2000)}}

	spec, err := buildAddServerSpec(addServerFixture(), backend, sectionDefaults)

	require.NoError(t, err)
	require.True(t, spec.EnableHealth)
	require.Contains(t, spec.Args, "10.0.0.1:8080")
	require.Contains(t, spec.Args, " check")
	require.Contains(t, spec.Args, "inter 2s")
}

func TestBuildAddServerSpecBackendOverridesSection(t *testing.T) {
	backend := &models.Backend{
		BackendBase: models.BackendBase{
			Name:          "be",
			DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{Inter: utils.PtrInt64(150)}},
		},
	}
	sectionDefaults := &models.DefaultServer{ServerParams: models.ServerParams{Inter: utils.PtrInt64(2000)}}

	spec, err := buildAddServerSpec(addServerFixture(), backend, sectionDefaults)

	require.NoError(t, err)
	require.Contains(t, spec.Args, "inter 150")
	require.NotContains(t, spec.Args, "inter 2s")
}

func TestBuildAddServerSpecChecksSSLServerOverSSL(t *testing.T) {
	// server-ssl renders `default-server check ssl ...` without check-ssl. A
	// static server inherits SSL for its checks, a dynamic one does not.
	backend := &models.Backend{
		BackendBase: models.BackendBase{
			Name:          "be",
			DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{Check: "enabled", Ssl: "enabled", Verify: "none"}},
		},
	}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.Contains(t, spec.Args, " ssl")
	require.Contains(t, spec.Args, " check-ssl")
}

func TestBuildAddServerSpecKeepsCheckOnSeparatePortInClear(t *testing.T) {
	// A check on its own port does not inherit SSL from the server, static or
	// dynamic.
	backend := &models.Backend{
		BackendBase: models.BackendBase{
			Name: "be",
			DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{
				Check: "enabled", Ssl: "enabled", Verify: "none", HealthCheckPort: utils.PtrInt64(8081),
			}},
		},
	}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.NotContains(t, spec.Args, "check-ssl")
}

func TestBuildAddServerSpecAddsCookieForStaticPersistence(t *testing.T) {
	backend := &models.Backend{BackendBase: models.BackendBase{
		Name:   "be",
		Cookie: &models.Cookie{Name: utils.PtrString("mycookie"), Dynamic: false},
	}}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.Contains(t, spec.Args, " cookie s01")
}

func TestBuildAddServerSpecNoCookieForDynamicPersistence(t *testing.T) {
	backend := &models.Backend{BackendBase: models.BackendBase{
		Name:   "be",
		Cookie: &models.Cookie{Name: utils.PtrString("mycookie"), Dynamic: true},
	}}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.NotContains(t, spec.Args, "cookie")
}

func TestBuildAddServerSpecDisabledServer(t *testing.T) {
	server := addServerFixture()
	server.Maintenance = "enabled"
	backend := &models.Backend{BackendBase: models.BackendBase{Name: "be"}}

	spec, err := buildAddServerSpec(server, backend, nil)

	require.NoError(t, err)
	require.Contains(t, spec.Args, " disabled")
	require.False(t, spec.EnableHealth)
}

func TestBuildAddServerSpecChecksSendProxyHeader(t *testing.T) {
	// send-proxy-protocol annotation: static servers send the header on checks too.
	backend := &models.Backend{
		BackendBase: models.BackendBase{
			Name:          "be",
			DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{Check: "enabled", SendProxyV2: "enabled"}},
		},
	}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.Contains(t, spec.Args, " send-proxy-v2")
	require.Contains(t, spec.Args, " check-send-proxy")
}

func TestBuildAddServerSpecKeepsCheckOnSeparatePortWithoutProxyHeader(t *testing.T) {
	backend := &models.Backend{
		BackendBase: models.BackendBase{
			Name: "be",
			DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{
				Check: "enabled", SendProxy: "enabled", HealthCheckPort: utils.PtrInt64(8081),
			}},
		},
	}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.NotContains(t, spec.Args, "check-send-proxy")
}

func TestBuildAddServerSpecDropsNoKeywordsRejectedAtRuntime(t *testing.T) {
	backend := &models.Backend{
		BackendBase: models.BackendBase{
			Name: "be",
			DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{
				AgentCheck: "disabled", Check: "disabled", CheckReusePool: "disabled", CheckSendProxy: "disabled",
				CheckSsl: "disabled", SendProxyV2Ssl: "disabled", SendProxyV2SslCn: "disabled", Ssl: "disabled",
				// Accepted at runtime, so kept.
				SslReuse: "disabled",
			}},
		},
	}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.Equal(t, "10.0.0.1:8080 no-ssl-reuse", spec.Args)
}

func TestBuildAddServerSpecKeepsExplicitNoCheckSSLInClear(t *testing.T) {
	// The check-ssl rule must see no-check-ssl before it is dropped.
	backend := &models.Backend{
		BackendBase: models.BackendBase{
			Name: "be",
			DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{
				Check: "enabled", Ssl: "enabled", CheckSsl: "disabled", Verify: "none",
			}},
		},
	}

	spec, err := buildAddServerSpec(addServerFixture(), backend, nil)

	require.NoError(t, err)
	require.Contains(t, spec.Args, " ssl")
	require.NotContains(t, spec.Args, "check-ssl")
}

// TestRuntimeServerPresent distinguishes a server genuinely absent from the
// running process from a response that could not be read: only a complete,
// valid version-1 state table proves absence.
func TestRuntimeServerPresent(t *testing.T) {
	table := "1\n" + runtimeStateHeader + "\n" + runtimeStateRow("SRV_live", "0")

	tests := []struct {
		name    string
		raw     string
		server  string
		present bool
		wantErr bool
	}{
		{name: "server in the process", raw: table, server: "SRV_live", present: true},
		{name: "server absent from a complete table", raw: table, server: "SRV_stale"},
		{name: "socket permission error is not an absence", raw: "[3]: Permission denied\n", server: "SRV_stale", wantErr: true},
		{name: "unsupported output format is not an absence", raw: "2\n2 be 1 SRV_live 10.0.0.2 80\n", server: "SRV_live", wantErr: true},
		{name: "truncated row is not an absence", raw: "1\n2 be 1\n", server: "SRV_live", wantErr: true},
		{name: "empty response is not an absence", raw: "", server: "SRV_live", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, err := parseRuntimeServerState(tt.raw, "be", tt.server)
			present := state != nil
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.present, present)
		})
	}
}

// TestBackendServerRuntimeGetConfiguredSocketFailure proves a configured socket
// that cannot be reached surfaces as an error: client-native's GetServerState
// discards the transport error and turns every nil result into ErrNotFound, so
// the probe must not build on it.
func TestBackendServerRuntimeGetConfiguredSocketFailure(t *testing.T) {
	c, conf := newTransactionTestClient(t)
	rt, err := runtime.New(context.Background(),
		runtimeoptions.Socket(filepath.Join(t.TempDir(), "missing.sock")),
		runtimeoptions.DoNotCheckRuntimeOnInit)
	require.NoError(t, err)
	c.nativeAPI, err = clientnative.New(context.Background(),
		options.Configuration(conf), options.Runtime(rt))
	require.NoError(t, err)

	state, err := c.BackendServerRuntimeGet("be", "SRV_stale")
	require.Error(t, err, "an unreachable socket must not be reported as a confirmed absence")
	require.Nil(t, state)
}
