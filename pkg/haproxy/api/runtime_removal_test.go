package api

import (
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/instance"
	rutracker "github.com/haproxytech/kubernetes-ingress/pkg/runtime-update-tracker"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	"github.com/stretchr/testify/require"
)

type removalPeer struct {
	admin             atomic.Int32 // -1 means absent
	queries           atomic.Int32
	disables          atomic.Int32
	deletes           atomic.Int32
	busy              bool
	lostDisable       bool
	incompleteDisable bool
	incompleteDelete  bool
	readyBeforeDelete bool
	queriesFailAfter  int32
}

func (p *removalPeer) reply(command string) (string, bool) {
	switch {
	case command == "show servers state be":
		if n := p.queries.Add(1); p.queriesFailAfter > 0 && n > p.queriesFailAfter {
			return "", false
		}
		body := "1\n" + runtimeStateHeader
		if admin := p.admin.Load(); admin >= 0 {
			body += "\n" + runtimeStateRow("old", strings.TrimSpace(intString(admin)))
		}
		return body, true
	case command == "set server be/old state maint":
		p.disables.Add(1)
		if !p.lostDisable {
			p.admin.Store(1)
		}
		return "", !p.incompleteDisable
	case command == "del server be/old":
		p.deletes.Add(1)
		if p.readyBeforeDelete {
			p.admin.Store(0)
		}
		if p.admin.Load() < 0 {
			return "[3]: No such server.", true
		}
		if p.admin.Load()&3 == 0 && p.admin.Load()&32 == 0 {
			return "[3]: Only servers in maintenance mode can be deleted.", true
		}
		if p.incompleteDelete {
			return "", false
		}
		if p.busy {
			return "[3]: Server still has connections attached to it, cannot remove it.", true
		}
		p.admin.Store(-1)
		return "", true
	case strings.Contains(command, "state ready"):
		p.admin.Store(0)
		return "", true
	default:
		return "[3]: Unexpected command " + command, true
	}
}

func intString(value int32) string {
	return strconv.FormatInt(int64(value), 10)
}

func removalFixture(t *testing.T, peer *removalPeer) (*clientNative, *store.RuntimeBackend) {
	t.Helper()
	rutracker.GetRuntimeUpdateTracker().Reset()
	instance.Reset()
	t.Cleanup(func() { rutracker.GetRuntimeUpdateTracker().Reset(); instance.Reset() })
	c := runtimePeer(t, peer.reply)
	c.backends = map[string]Backend{"be": {Backend: models.Backend{
		BackendBase: models.BackendBase{Name: "be"},
		Servers: map[string]models.Server{
			"old":  {Name: "old", Address: "10.0.0.1", Port: utils.PtrInt64(80)},
			"live": {Name: "live", Address: "10.0.0.2", Port: utils.PtrInt64(80)},
		},
	}}}
	owner := &store.RuntimeBackend{Name: "be", HAProxySrvs: map[string]*store.HAProxySrv{
		"old":  {Name: "old", Port: 1},
		"live": {Name: "live", Address: "10.0.0.2", Port: 80},
	}}
	return c, owner
}

func TestRuntimeRemovalEstablishesMaintenance(t *testing.T) {
	for _, tt := range []struct {
		name                                 string
		admin                                int32
		busy, lost, ambiguous, readyAtDelete bool
		wantErr, wantDeleted                 bool
		wantQueries                          int32
	}{
		{name: "already absent", admin: -1, wantDeleted: true, wantQueries: 1},
		{name: "ready becomes maint then deleted", admin: 0, wantDeleted: true, wantQueries: 1},
		{name: "confirmed maint busy has no extra probe", admin: 1, busy: true, wantQueries: 1},
		{name: "lost maint remains ready is unsafe", admin: 0, lost: true, ambiguous: true, wantErr: true, wantQueries: 2},
		{name: "uncertain maint actually applied", admin: 0, ambiguous: true, busy: true, wantQueries: 2},
		{name: "maintenance contradiction is unsafe", admin: 0, readyAtDelete: true, wantErr: true, wantQueries: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			peer := &removalPeer{
				busy: tt.busy, lostDisable: tt.lost, incompleteDisable: tt.ambiguous,
				readyBeforeDelete: tt.readyAtDelete, queriesFailAfter: tt.wantQueries,
			}
			peer.admin.Store(tt.admin)
			c, owner := removalFixture(t, peer)
			err := c.DeleteMaintServers(owner)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.wantQueries, peer.queries.Load())
			require.Equal(t, tt.wantDeleted, owner.HAProxySrvs["old"].Deleted)
			require.True(t, owner.HAProxySrvs["old"].Modified, "the tombstone must repair any rolled-back active configuration")
			server, getErr := c.BackendServerGet("old", "be")
			require.NoError(t, getErr)
			require.Equal(t, "enabled", server.Maintenance)
			require.Equal(t, "10.0.0.2", owner.HAProxySrvs["live"].Address, "deletion-only work must not consume the empty endpoint worklist")
			require.False(t, instance.NeedReload(), "the API returns unsafe errors to the caller; safe busy removal never requests a reload")
			if tt.name == "lost maint remains ready is unsafe" {
				require.Zero(t, peer.deletes.Load())
			}
		})
	}
}

func TestRuntimeRemovalKeepsUncertainDeletePending(t *testing.T) {
	peer := &removalPeer{incompleteDelete: true, queriesFailAfter: 1}
	peer.admin.Store(1)
	c, owner := removalFixture(t, peer)
	require.NoError(t, c.DeleteMaintServers(owner))
	require.False(t, owner.HAProxySrvs["old"].Deleted)
	require.True(t, owner.HAProxySrvs["old"].Modified)
	require.EqualValues(t, 1, peer.queries.Load(), "a deletion read failure cannot undo confirmed MAINT")
}

func TestRuntimeRemovalReusesOnlySameCycleEvidence(t *testing.T) {
	peer := &removalPeer{busy: true}
	peer.admin.Store(1)
	c, owner := removalFixture(t, peer)
	require.NoError(t, c.DeleteMaintServers(owner))
	require.NoError(t, c.DeleteMaintServers(owner))
	require.EqualValues(t, 1, peer.deletes.Load(), "the endpoint event and commit sweep must not retry the same busy server twice")

	c.APIDisposeTransaction()
	require.NoError(t, c.DeleteMaintServers(owner))
	require.EqualValues(t, 2, peer.deletes.Load(), "next cycle must retry even with no endpoint change")

	require.NoError(t, c.SetServerAddrAndState([]RuntimeServerData{{BackendName: "be", ServerName: "old", IP: "10.0.0.1", Port: 80, State: "ready"}}))
	require.NoError(t, c.DeleteMaintServers(owner))
	require.EqualValues(t, 3, peer.deletes.Load(), "a new READY transition invalidates prior same-cycle removal evidence")
	require.EqualValues(t, 1, peer.admin.Load(), "the new removal must really re-establish maintenance")
}
