package types

import (
	"encoding/json"

	"tailscale.com/tailcfg"
)

// MaxServicesSize bounds the encoded size of [tailcfg.Hostinfo.Services].
// With collect_services on, a client reports every listening TCP port, and a
// host with about a thousand of them would push its Hostinfo past
// [MaxHostinfoSize]. [ValidateHostinfo] would then refuse every map request
// from it, taking the node off the tailnet. Half the limit leaves room for
// the other fields.
const MaxServicesSize = MaxHostinfoSize / 2

// LimitServices cuts hi.Services down to [MaxServicesSize]: it keeps every
// PeerAPI entry, then the other entries in the order the client sent them,
// as long as they fit. It reports how many entries it dropped. Lists that fit
// are left as they are.
func LimitServices(hi *tailcfg.Hostinfo) int {
	if hi == nil || servicesSizeBound(hi.Services) <= MaxServicesSize {
		return 0
	}

	budget := MaxServicesSize - len("[]")

	for _, s := range hi.Services {
		if IsPeerAPIService(s) {
			budget -= serviceSize(s)
		}
	}

	kept := make([]tailcfg.Service, 0, len(hi.Services))
	full := false

	for _, s := range hi.Services {
		if !IsPeerAPIService(s) {
			if full {
				continue
			}

			if n := serviceSize(s); n <= budget {
				budget -= n
			} else {
				full = true

				continue
			}
		}

		kept = append(kept, s)
	}

	dropped := len(hi.Services) - len(kept)
	hi.Services = kept

	return dropped
}

// serviceSize is the length of s in a JSON list, with its comma.
func serviceSize(s tailcfg.Service) int {
	b, _ := json.Marshal(s) //nolint:errchkjson // strings and a number always encode
	return len(b) + 1
}

// servicesSizeBound is an upper bound of the encoded size of services that
// needs no encoding: a JSON string is at most six times as long as its
// bytes (\u00XX), and the rest of an entry is at most 48 bytes.
func servicesSizeBound(services []tailcfg.Service) int {
	n := len("[]")
	for _, s := range services {
		n += 48 + 6*(len(s.Proto)+len(s.Description))
	}

	return n
}
