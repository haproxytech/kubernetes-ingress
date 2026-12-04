package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	clientnative "github.com/haproxytech/client-native/v6"
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/client-native/v6/options"
	"github.com/haproxytech/client-native/v6/runtime"
	runtimeoptions "github.com/haproxytech/client-native/v6/runtime/options"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	haproxytest "github.com/haproxytech/kubernetes-ingress/test/haproxy"
	"github.com/stretchr/testify/require"
)

// Captured version-1 schema; fixtures keep all columns, including unused ones.
const runtimeStateHeader = haproxytest.StateHeader

func runtimeStateRow(name, admin string) string {
	return "2 be 1 " + name + " 10.0.0.1 2 " + admin + " 1 1 0 1 0 0 0 0 0 0 - 80 - 0 0 - - 0"
}

// runtimePeer keeps the native transport real and scripts only the remote CLI.
// complete=false deliberately drops the completion barrier, including when a
// truncated response happens to end after a complete server row.
func runtimePeer(t *testing.T, reply func(string) (body string, complete bool)) *clientNative {
	t.Helper()
	socket := haproxytest.Socket(t, reply)
	c, conf := newTransactionTestClient(t)
	rt, err := runtime.New(context.Background(), runtimeoptions.Socket(socket), runtimeoptions.DoNotCheckRuntimeOnInit)
	require.NoError(t, err)
	c.nativeAPI, err = clientnative.New(context.Background(), options.Configuration(conf), options.Runtime(rt))
	require.NoError(t, err)
	return c
}

func TestRuntimeQueryRejectsIncompleteReplies(t *testing.T) {
	for _, body := range []string{
		"1",
		"1\n# be_id be_name srv_",
		"1\n" + runtimeStateHeader + "\n2 be 1 live 10.0.0.2",
		"1\n" + runtimeStateHeader + "\n" + runtimeStateRow("live", "0"),
	} {
		t.Run(fmt.Sprintf("%d_bytes", len(body)), func(t *testing.T) {
			c := runtimePeer(t, func(command string) (string, bool) {
				if command != "show servers state be" {
					t.Errorf("unexpected runtime command %q", command)
				}
				return body, false
			})
			_, err := c.BackendServerRuntimeGet("be", "old")
			require.Error(t, err, "a partial table must not prove that old is absent")
		})
	}
}

func TestRuntimeQueryRejectsMalformedCompletedTable(t *testing.T) {
	for _, body := range []string{
		"1",
		"1\n# be_id be_name srv_",
		"1\n" + runtimeStateHeader + "\n2 be 1 live 10.0.0.2",
		"1\n" + runtimeStateHeader + "\n" + runtimeStateRow("old", "0") + "\n2 be 2 broken",
	} {
		t.Run(fmt.Sprintf("%d_bytes", len(body)), func(t *testing.T) {
			c := runtimePeer(t, func(string) (string, bool) { return body, true })
			_, err := c.BackendServerRuntimeGet("be", "old")
			require.Error(t, err, "a version, header fragment or matching row cannot bypass full table validation")
		})
	}
}

func TestRuntimeMutationRequiresCompletion(t *testing.T) {
	operations := map[string]func(*clientNative) error{
		"maint":  func(c *clientNative) error { return c.BackendServerRuntimeDisable("be", "old") },
		"delete": func(c *clientNative) error { return c.BackendServerRuntimeDelete("be", "old") },
		"create": func(c *clientNative) error {
			return c.BackendServerRuntimeCreate(&models.Backend{BackendBase: models.BackendBase{Name: "be"}},
				models.Server{Name: "old", Address: "10.0.0.1", Port: utils.PtrInt64(80)}, nil)
		},
		"ready": func(c *clientNative) error {
			return c.SetServerAddrAndState([]RuntimeServerData{{BackendName: "be", ServerName: "old", IP: "10.0.0.1", Port: 80, State: "ready"}})
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			c := runtimePeer(t, func(string) (string, bool) { return "", false })
			require.Error(t, operation(c), "losing a silent command's response must not count as success")
		})
	}
}

// CMAINT (4) records initial configuration, not effective maintenance: a server
// configured disabled reports 5, then 4 after it has been enabled at runtime.
func TestRuntimeServerAdministrativeState(t *testing.T) {
	for _, tt := range []struct{ mask, want string }{
		{"0", "ready"},
		{"1", "maint"},
		{"2", "maint"},
		{"4", "ready"},
		{"5", "maint"},
		{"8", "drain"},
		{"10", "maint"},
		{"16", "drain"},
		{"20", "drain"},
		{"32", "maint"},
		{"64", "ready"},
		{"96", "maint"},
	} {
		t.Run(tt.mask, func(t *testing.T) {
			c := runtimePeer(t, func(string) (string, bool) {
				return "1\n" + runtimeStateHeader + "\n" + runtimeStateRow("old", tt.mask), true
			})
			state, err := c.BackendServerRuntimeGet("be", "old")
			require.NoError(t, err)
			require.NotNil(t, state)
			require.Equal(t, tt.want, state.AdminState)
			require.Equal(t, "10.0.0.1", state.Address)
			require.EqualValues(t, 80, *state.Port)
		})
	}
}

func TestRuntimeServerQueryCompleteOutcomes(t *testing.T) {
	for _, tt := range []struct {
		name, body      string
		absent, wantErr bool
	}{
		{name: "absent", body: "1\n" + runtimeStateHeader + "\n" + runtimeStateRow("live", "0"), absent: true},
		{name: "empty backend", body: "1\n" + runtimeStateHeader, absent: true},
		{name: "missing backend", body: "[3]: Can't find backend.", absent: true},
		{name: "permission denied", body: "[3]: Permission denied", wantErr: true},
		{name: "bad admin mask", body: "1\n" + runtimeStateHeader + "\n" + runtimeStateRow("old", "x"), wantErr: true},
		{name: "wrong backend", body: "1\n" + runtimeStateHeader + "\n" + strings.Replace(runtimeStateRow("old", "0"), " be ", " other ", 1), wantErr: true},
		{name: "malformed row after match", body: "1\n" + runtimeStateHeader + "\n" + runtimeStateRow("old", "0") + "\n2 be 2 broken", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := runtimePeer(t, func(string) (string, bool) { return tt.body, true })
			state, err := c.BackendServerRuntimeGet("be", "old")
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tt.absent {
				require.Nil(t, state)
			}
		})
	}
}

func TestRuntimeMutationAcceptsCompleteSilentReply(t *testing.T) {
	c := runtimePeer(t, func(command string) (string, bool) {
		if command != "set server be/old state maint" {
			t.Errorf("unexpected command %q", command)
		}
		return "", true
	})
	require.NoError(t, c.BackendServerRuntimeDisable("be", "old"))
}

func TestRuntimeReadyBatchReportsLaterCommandError(t *testing.T) {
	c := runtimePeer(t, func(string) (string, bool) { return "address updated\n\n[3]: No such server.", true })
	err := c.SetServerAddrAndState([]RuntimeServerData{{BackendName: "be", ServerName: "old", IP: "10.0.0.1", Port: 80, State: "ready"}})
	require.Error(t, err, "a later command error must not be hidden by an earlier success reply")
}
