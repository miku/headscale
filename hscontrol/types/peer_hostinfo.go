package types

import (
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

// IsPeerAPIService reports whether s is one of the PeerAPI entries a client
// lists in [tailcfg.Hostinfo.Services] whether or not it collects services.
// These are the only entries a client reads from a peer: Taildrop and the
// PeerAPI find the peer's ports there, and old peers advertise DNS proxying.
func IsPeerAPIService(s tailcfg.Service) bool {
	return s.Proto == tailcfg.PeerAPI4 || s.Proto == tailcfg.PeerAPI6 || s.Proto == tailcfg.PeerAPIDNS
}

// PeerServices returns the PeerAPI entries of s, and s itself when it has no
// others.
func PeerServices(s views.Slice[tailcfg.Service]) views.Slice[tailcfg.Service] {
	n := 0

	for _, svc := range s.All() {
		if IsPeerAPIService(svc) {
			n++
		}
	}

	if n == s.Len() {
		return s
	}

	peer := make([]tailcfg.Service, 0, n)

	for _, svc := range s.All() {
		if IsPeerAPIService(svc) {
			peer = append(peer, svc)
		}
	}

	return views.SliceOf(peer)
}

// PeerHostinfo returns hi as nodes send it to their peers: with the PeerAPI
// entries of [tailcfg.Hostinfo.Services] only. With collect_services on, a
// node also reports its listening ports there. Headscale keeps them, but a
// peer has no use for them, and resending the node to every peer whenever a
// port opens or closes would cost every client in the tailnet. hi itself is
// returned unless there is something to drop.
func PeerHostinfo(hi tailcfg.HostinfoView) tailcfg.HostinfoView {
	if !hi.Valid() {
		return hi
	}

	services := PeerServices(hi.Services())
	if services.Len() == hi.Services().Len() {
		return hi
	}

	c := hi.AsStruct()
	c.Services = services.AsSlice()

	return c.View()
}
