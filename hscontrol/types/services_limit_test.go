package types

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
)

// listeners returns n TCP entries with process names of the given length,
// followed by the PeerAPI entries, as a client sends them.
func listeners(n, nameLen int) []tailcfg.Service {
	services := make([]tailcfg.Service, 0, n+2)
	for i := range n {
		services = append(services, tailcfg.Service{
			Proto: tailcfg.TCP, Port: uint16(1024 + i), Description: strings.Repeat("p", nameLen),
		})
	}

	return append(services, peerAPI4, peerAPI6)
}

func TestLimitServicesLeavesListsThatFit(t *testing.T) {
	for _, n := range []int{0, 1, 300, 500} { // 500 entries of ~50 bytes, the limit is 32 KiB
		hi := &tailcfg.Hostinfo{Services: listeners(n, 8)}
		want := hi.Clone()

		assert.Zero(t, LimitServices(hi))
		assert.True(t, want.Equal(hi), "%d listeners", n)
	}

	assert.Zero(t, LimitServices(nil))
}

// TestLimitServicesKeepsTheNodeOnTheTailnet pins the reason for the limit: a
// host with many listeners must not end up with a Hostinfo that
// [ValidateHostinfo] refuses.
func TestLimitServicesKeepsTheNodeOnTheTailnet(t *testing.T) {
	hi := &tailcfg.Hostinfo{Hostname: "busy", OS: "linux", Services: listeners(3000, 20)}
	require.ErrorIs(t, ValidateHostinfo(hi), ErrHostinfoTooLarge, "without the limit, the map request fails")

	sent := hi.Clone()
	dropped := LimitServices(hi)

	require.NoError(t, ValidateHostinfo(hi))
	assert.Positive(t, dropped)
	assert.Len(t, hi.Services, len(sent.Services)-dropped)

	b, err := json.Marshal(hi.Services)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(b), MaxServicesSize)

	kept := hi.Services[:len(hi.Services)-2]
	assert.Equal(t, sent.Services[:len(kept)], kept, "the first listeners, in the client's order")
	assert.Equal(t, []tailcfg.Service{peerAPI4, peerAPI6}, hi.Services[len(kept):], "every PeerAPI entry")
}

func TestServicesSizeBound(t *testing.T) {
	for _, s := range []tailcfg.Service{
		{},
		{Proto: tailcfg.TCP, Port: 65535},
		{Proto: tailcfg.TCP, Port: 65535, Description: "jellyfin"},
		{Proto: tailcfg.PeerAPIDNS, Port: 1},
		{Proto: tailcfg.TCP, Port: 65535, Description: "<&>\x01\xff"}, // escaped to six bytes each
	} {
		b, err := json.Marshal([]tailcfg.Service{s, s})
		require.NoError(t, err)
		assert.LessOrEqual(t, len(b), servicesSizeBound([]tailcfg.Service{s, s}), "%+v", s)
		assert.Equal(t, len(b), len("[]")+2*serviceSize(s)-1)
	}
}
