package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"tailscale.com/tailcfg"
)

func TestDropListeners(t *testing.T) {
	assert.False(t, DropListeners(nil))

	plain := &tailcfg.Hostinfo{Services: []tailcfg.Service{peerAPI4, peerAPI6, peerAPIDNS}}
	assert.False(t, DropListeners(plain), "a client that doesn't collect")
	assert.Equal(t, []tailcfg.Service{peerAPI4, peerAPI6, peerAPIDNS}, plain.Services)

	hi := &tailcfg.Hostinfo{OS: "linux", Services: []tailcfg.Service{ssh, jellyfin, peerAPI4, peerAPI6}}
	assert.True(t, DropListeners(hi))
	assert.Equal(t, []tailcfg.Service{peerAPI4, peerAPI6}, hi.Services)
	assert.Equal(t, "linux", hi.OS)
}
