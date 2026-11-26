package hscontrol

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
)

// TestPollNetMapHandler_DropsListenersWhenOff pins that, with
// collect_services off, headscale stores no listening ports even from a
// client that collected them before the option was turned off.
func TestPollNetMapHandler_DropsListenersWhenOff(t *testing.T) {
	t.Parallel()

	peerAPI := tailcfg.Service{Proto: tailcfg.PeerAPI4, Port: 41641}

	for _, tt := range []struct {
		name    string
		options []func(*types.Config)
		want    []tailcfg.Service
	}{
		{"off", nil, []tailcfg.Service{peerAPI}},
		{"on", []func(*types.Config){collectServices}, []tailcfg.Service{jellyfinService, peerAPI}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			app := createTestApp(t, tt.options...)
			user := app.state.CreateUserForTest("listeners-user")
			node := putTestNodeInStore(t, app, user, "listeners-node")

			ns := &noiseServer{headscale: app, machineKey: node.MachineKey}
			rec := httptest.NewRecorder()
			ns.PollNetMapHandler(rec, newMapRequest(t, tailcfg.MapRequest{
				Version:   tailcfg.CurrentCapabilityVersion,
				NodeKey:   node.NodeKey,
				DiscoKey:  node.DiscoKey,
				OmitPeers: true,
				Hostinfo: &tailcfg.Hostinfo{
					Hostname: "listeners-node",
					Services: []tailcfg.Service{jellyfinService, peerAPI},
				},
			}))
			require.Equal(t, http.StatusOK, rec.Code, "body=%q", rec.Body.String())

			stored, ok := app.state.GetNodeByID(node.ID)
			require.True(t, ok)
			assert.Equal(t, tt.want, stored.Hostinfo().Services().AsSlice())
		})
	}
}

var jellyfinService = tailcfg.Service{Proto: tailcfg.TCP, Port: 8096, Description: "jellyfin"}
