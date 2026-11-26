package state

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"tailscale.com/tailcfg"
)

func TestPeerHostinfoEqualSeesPeerAPIServicesOnly(t *testing.T) {
	peerAPI := tailcfg.Service{Proto: tailcfg.PeerAPI4, Port: 41641}
	listener := tailcfg.Service{Proto: tailcfg.TCP, Port: 8096, Description: "jellyfin"}

	hi := func(services ...tailcfg.Service) tailcfg.HostinfoView {
		return (&tailcfg.Hostinfo{Hostname: "node", OS: "linux", Services: services}).View()
	}

	require.True(t, peerHostinfoEqual(hi(peerAPI), hi(peerAPI, listener)), "a listener opened")
	require.True(t, peerHostinfoEqual(hi(listener, peerAPI), hi(peerAPI)), "a listener closed")
	require.True(t, peerHostinfoEqual(hi(listener), hi()), "no PeerAPI entries on either side")
	require.False(t, peerHostinfoEqual(hi(peerAPI, listener), hi(listener)), "the PeerAPI entry left")
	require.False(t, peerHostinfoEqual(
		hi(peerAPI, listener),
		hi(tailcfg.Service{Proto: tailcfg.PeerAPI4, Port: 41642}, listener),
	), "the PeerAPI port moved")
}

// TestMapRequestListeningPortsAreStoredNotBroadcast pins that, with
// collect_services on, a port that opens or closes on a node is stored and
// persisted, for the operator to read, but does not resend the node to every
// peer: peers receive the PeerAPI entries only.
func TestMapRequestListeningPortsAreStoredNotBroadcast(t *testing.T) {
	_, s, nodeID := persistTestSetup(t)
	t.Cleanup(func() { _ = s.Close() })

	var nodeUpdateCount atomic.Int64

	gdb := s.DB().DB
	cbName := "listening_ports_count_node_updates"
	err := gdb.Callback().Update().After("gorm:update").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "nodes" {
			nodeUpdateCount.Add(1)
		}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gdb.Callback().Update().Remove(cbName) })

	nv, ok := s.GetNodeByID(nodeID)
	require.True(t, ok)

	stored := nv.AsStruct()

	req := func(services ...tailcfg.Service) tailcfg.MapRequest {
		return tailcfg.MapRequest{
			NodeKey:  stored.NodeKey,
			DiscoKey: stored.DiscoKey,
			Hostinfo: &tailcfg.Hostinfo{
				Hostname: stored.Hostname,
				OS:       "linux",
				NetInfo:  &tailcfg.NetInfo{PreferredDERP: 1},
				Services: append([]tailcfg.Service{{Proto: tailcfg.PeerAPI4, Port: 41641}}, services...),
			},
		}
	}

	_, err = s.UpdateNodeFromMapRequest(nodeID, req())
	require.NoError(t, err)

	nodeUpdateCount.Store(0)

	c, err := s.UpdateNodeFromMapRequest(nodeID, req(tailcfg.Service{Proto: tailcfg.TCP, Port: 8096, Description: "jellyfin"}))
	require.NoError(t, err)
	require.True(t, c.IsEmpty(), "peers read no listening ports, got %+v", c)
	require.Positive(t, nodeUpdateCount.Load(), "the listening ports must be persisted")

	after, ok := s.GetNodeByID(nodeID)
	require.True(t, ok)
	require.Equal(t, 2, after.Hostinfo().Services().Len(), "the listening ports must be stored")

	c, err = s.UpdateNodeFromMapRequest(nodeID, req())
	require.NoError(t, err)
	require.True(t, c.IsEmpty(), "a closed port is no peer change either, got %+v", c)
}
