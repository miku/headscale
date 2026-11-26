package types

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

var (
	peerAPI4   = tailcfg.Service{Proto: tailcfg.PeerAPI4, Port: 41641}
	peerAPI6   = tailcfg.Service{Proto: tailcfg.PeerAPI6, Port: 41641}
	peerAPIDNS = tailcfg.Service{Proto: tailcfg.PeerAPIDNS, Port: 1}
	ssh        = tailcfg.Service{Proto: tailcfg.TCP, Port: 22, Description: "sshd"}
	jellyfin   = tailcfg.Service{Proto: tailcfg.TCP, Port: 8096, Description: "jellyfin"}
)

func TestPeerServices(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   []tailcfg.Service
		want []tailcfg.Service
	}{
		{"none", nil, nil},
		{"peerapi only", []tailcfg.Service{peerAPI4, peerAPI6, peerAPIDNS}, []tailcfg.Service{peerAPI4, peerAPI6, peerAPIDNS}},
		{"listeners only", []tailcfg.Service{ssh, jellyfin}, nil},
		{"mixed, in order", []tailcfg.Service{ssh, peerAPI4, jellyfin, peerAPI6}, []tailcfg.Service{peerAPI4, peerAPI6}},
		{"udp", []tailcfg.Service{{Proto: tailcfg.UDP, Port: 53}, peerAPIDNS}, []tailcfg.Service{peerAPIDNS}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := PeerServices(views.SliceOf(tt.in)).AsSlice()
			assert.ElementsMatch(t, tt.want, got)
			assert.Len(t, got, len(tt.want))
		})
	}
}

func TestPeerHostinfo(t *testing.T) {
	assert.False(t, PeerHostinfo(tailcfg.HostinfoView{}).Valid())

	plain := (&tailcfg.Hostinfo{Hostname: "nas", Services: []tailcfg.Service{peerAPI4, peerAPI6}}).View()
	assert.Equal(t, plain, PeerHostinfo(plain), "nothing to drop: the same view, no copy")

	in := &tailcfg.Hostinfo{
		Hostname:    "nas",
		OS:          "linux",
		RoutableIPs: []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")},
		Services:    []tailcfg.Service{ssh, peerAPI4, jellyfin, peerAPI6},
	}
	got := PeerHostinfo(in.View()).AsStruct()

	assert.Equal(t, []tailcfg.Service{peerAPI4, peerAPI6}, got.Services)
	got.Services = in.Services
	assert.True(t, in.Equal(got), "everything but Services stays")
	assert.Len(t, in.Services, 4, "the stored Hostinfo is left alone")
}

// TestTailNodeSendsPeerAPIServicesOnly pins that a node reaches its peers
// (and itself) with the PeerAPI entries only, whatever it reported.
func TestTailNodeSendsPeerAPIServicesOnly(t *testing.T) {
	node := &Node{
		GivenName: "nas",
		Hostinfo:  &tailcfg.Hostinfo{Services: []tailcfg.Service{ssh, jellyfin, peerAPI4, peerAPI6}},
	}

	tn, err := node.View().TailNode(0, func(NodeID) []netip.Prefix { return nil }, &Config{}, nil)
	require.NoError(t, err)

	assert.Equal(t, []tailcfg.Service{peerAPI4, peerAPI6}, tn.Hostinfo.Services().AsSlice())
	assert.Len(t, node.Hostinfo.Services, 4, "the stored Hostinfo is left alone")
}
