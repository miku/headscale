package hscontrol

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// manyListeners is what a busy host reports with collect_services on: more
// listening ports than fit in [types.MaxHostinfoSize], then its PeerAPI port.
func manyListeners() []tailcfg.Service {
	services := make([]tailcfg.Service, 0, 3001)
	for i := range 3000 {
		services = append(services, tailcfg.Service{
			Proto: tailcfg.TCP, Port: uint16(1024 + i), Description: strings.Repeat("p", 20),
		})
	}

	return append(services, tailcfg.Service{Proto: tailcfg.PeerAPI4, Port: 41641})
}

// collectServices is a [createTestApp] option that turns collect_services on.
func collectServices(cfg *types.Config) { cfg.CollectServices = true }

func TestPollNetMapHandler_LimitsServicesInsteadOfRejecting(t *testing.T) {
	t.Parallel()

	app := createTestApp(t, collectServices)
	user := app.state.CreateUserForTest("many-listeners-user")
	node := putTestNodeInStore(t, app, user, "many-listeners-node")

	ns := &noiseServer{headscale: app, machineKey: node.MachineKey}
	rec := httptest.NewRecorder()
	ns.PollNetMapHandler(rec, newMapRequest(t, tailcfg.MapRequest{
		Version:   tailcfg.CurrentCapabilityVersion,
		NodeKey:   node.NodeKey,
		DiscoKey:  node.DiscoKey,
		OmitPeers: true,
		Hostinfo:  &tailcfg.Hostinfo{Hostname: "many-listeners-node", Services: manyListeners()},
	}))
	require.Equal(t, http.StatusOK, rec.Code, "body=%q", rec.Body.String())

	stored, ok := app.state.GetNodeByID(node.ID)
	require.True(t, ok)

	services := stored.Hostinfo().Services()
	assert.Less(t, services.Len(), 3001, "the list is cut")
	assert.Greater(t, services.Len(), 400, "to what fits in MaxServicesSize, ~500 here")
	assert.Equal(t, tailcfg.PeerAPI4, services.At(services.Len()-1).Proto, "the PeerAPI entry stays")
}

func TestRegistrationHandler_LimitsServicesInsteadOfRejecting(t *testing.T) {
	t.Parallel()

	app := createTestApp(t)
	ns := &noiseServer{headscale: app, machineKey: key.NewMachine().Public()}

	rec := serveRegister(t, ns, tailcfg.RegisterRequest{
		Version:  tailcfg.CurrentCapabilityVersion,
		NodeKey:  key.NewNode().Public(),
		Hostinfo: &tailcfg.Hostinfo{Hostname: "many-listeners-node", OS: "linux", Services: manyListeners()},
	})
	require.Equal(t, http.StatusOK, rec.Code, "body=%q", rec.Body.String())

	var resp tailcfg.RegisterResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Empty(t, resp.Error)
	assert.NotEmpty(t, resp.AuthURL, "the registration goes on")
	assert.NotContains(t, resp.Error, types.ErrHostinfoTooLarge.Error())
}
