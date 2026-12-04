package api

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	"github.com/stretchr/testify/require"
)

type serverHAProxy struct {
	client  *clientNative
	socket  string
	traffic string
	config  string
	binary  string
}

func startServerHAProxy(t *testing.T, backendConfig ...string) *serverHAProxy {
	t.Helper()
	binary := os.Getenv("HAPROXY_BIN")
	if binary == "" {
		binary = "haproxy"
	}
	binary, err := exec.LookPath(binary)
	if err != nil {
		t.Skipf("HAProxy binary unavailable: %v", err)
	}
	root, err := os.MkdirTemp("", "ingress-haproxy-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(root)) })
	h := &serverHAProxy{
		socket: filepath.Join(root, "s"), traffic: filepath.Join(root, "f"),
		config: filepath.Join(root, "haproxy.cfg"), binary: binary,
	}
	backends := "backend be\n server live 127.0.0.1:1\n server configured 127.0.0.1:1 disabled\n"
	if len(backendConfig) > 0 {
		backends = backendConfig[0]
	}
	configuration := "# _version=1\nglobal\n stats socket " + h.socket + " level admin\n nbthread 1\n" +
		"defaults haproxytech\n mode http\n timeout connect 1s\n timeout client 30s\n timeout server 30s\n" +
		"frontend f\n bind " + h.traffic + "\n default_backend be\n" + backends
	require.NoError(t, os.WriteFile(h.config, []byte(configuration), 0o600))
	logs, err := os.Create(filepath.Join(root, "haproxy.log"))
	require.NoError(t, err)
	command := exec.Command(binary, "-db", "-f", h.config)
	command.Stdout, command.Stderr = logs, logs
	require.NoError(t, command.Start())
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	t.Cleanup(func() {
		_ = command.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
			_ = command.Process.Kill()
			<-exited
		}
		_ = logs.Close()
		if t.Failed() {
			output, _ := os.ReadFile(filepath.Join(root, "haproxy.log"))
			t.Logf("HAProxy output:\n%s", output)
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, dialErr := net.DialTimeout("unix", h.socket, 50*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("HAProxy socket did not become ready: %v", dialErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	client, err := New(filepath.Join(root, "transactions"), h.config, binary, h.socket)
	require.NoError(t, err)
	native, ok := client.(*clientNative)
	require.True(t, ok, "New must return *clientNative")
	h.client = native
	return h
}

func TestRuntimeProtocolHAProxy(t *testing.T) {
	h := startServerHAProxy(t)
	state, err := h.client.BackendServerRuntimeGet("be", "live")
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Equal(t, "ready", state.AdminState)

	require.NoError(t, h.client.BackendServerRuntimeDisable("be", "live"))
	state, err = h.client.BackendServerRuntimeGet("be", "live")
	require.NoError(t, err)
	require.Equal(t, "maint", state.AdminState)
	_, err = h.client.executeServerCommand("enable server be/live")
	require.NoError(t, err)

	// The initial configured-disabled bit stays set even after enabling a server.
	state, err = h.client.BackendServerRuntimeGet("be", "configured")
	require.NoError(t, err)
	require.Equal(t, "maint", state.AdminState)
	_, err = h.client.executeServerCommand("enable server be/configured")
	require.NoError(t, err)
	state, err = h.client.BackendServerRuntimeGet("be", "configured")
	require.NoError(t, err)
	require.Equal(t, "ready", state.AdminState)

	state, err = h.client.BackendServerRuntimeGet("missing", "old")
	require.NoError(t, err)
	require.Nil(t, state)

	backend := &models.Backend{BackendBase: models.BackendBase{
		Name: "be", DefaultServer: &models.DefaultServer{ServerParams: models.ServerParams{Check: "enabled"}},
	}}
	require.NoError(t, h.client.BackendServerRuntimeCreate(backend, models.Server{
		Name: "dynamic", Address: "127.0.0.1", Port: utils.PtrInt64(1),
	}, nil))
	state, err = h.client.BackendServerRuntimeGet("be", "dynamic")
	require.NoError(t, err)
	require.Equal(t, "ready", state.AdminState)
	require.NoError(t, h.client.BackendServerRuntimeDisable("be", "dynamic"))
	require.NoError(t, h.client.BackendServerRuntimeDelete("be", "dynamic"))
	state, err = h.client.BackendServerRuntimeGet("be", "dynamic")
	require.NoError(t, err)
	require.Nil(t, state)
}
