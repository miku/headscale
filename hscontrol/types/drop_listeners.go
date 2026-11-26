package types

import (
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

// DropListeners removes everything but the PeerAPI entries from
// hi.Services, which is all a client reports with collect_services off. It
// reports whether it removed anything.
func DropListeners(hi *tailcfg.Hostinfo) bool {
	if hi == nil {
		return false
	}

	peer := PeerServices(views.SliceOf(hi.Services))
	if peer.Len() == len(hi.Services) {
		return false
	}

	hi.Services = peer.AsSlice()

	return true
}
