package mapper

import (
	"fmt"
	"net/netip"
	"strconv"
	"testing"

	"github.com/juanfont/headscale/hscontrol/db"
	"github.com/juanfont/headscale/hscontrol/state"
	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/juanfont/headscale/hscontrol/types/change"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
)

func TestMapResponseBuilder_WithCollectServices(t *testing.T) {
	for _, collect := range []bool{false, true} {
		t.Run(strconv.FormatBool(collect), func(t *testing.T) {
			m := &mapper{cfg: &types.Config{CollectServices: collect}, state: &state.State{}}

			builder := m.NewMapResponseBuilder(types.NodeID(1)).WithCollectServices()

			value, isSet := builder.resp.CollectServices.Get()
			assert.True(t, isSet, "the flag must be set either way, off included")
			assert.Equal(t, collect, value)
			assert.False(t, builder.hasErrors())
		})
	}
}

// TestGenerateMapResponseCollectServicesOnlyOnFullMaps pins where
// [tailcfg.MapResponse.CollectServices] rides: on every full map (the initial
// map of every stream and FullUpdate renders), and on nothing else, where an
// unset flag leaves the client's value as it is. The renders run through
// [generateMapResponse], the path the batcher uses.
func TestGenerateMapResponseCollectServicesOnlyOnFullMaps(t *testing.T) {
	tmp := t.TempDir()
	p4 := netip.MustParsePrefix("100.64.0.0/10")
	p6 := netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	cfg := &types.Config{
		Database: types.DatabaseConfig{
			Type:   types.DatabaseSqlite,
			Sqlite: types.SqliteConfig{Path: tmp + "/h.db"},
		},
		PrefixV4:     &p4,
		PrefixV6:     &p6,
		IPAllocation: types.IPAllocationStrategySequential,
		BaseDomain:   "headscale.test",
		Policy:       types.PolicyConfig{Mode: types.PolicyModeDB},
		DERP: types.DERPConfig{
			DERPMap: &tailcfg.DERPMap{
				Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{999: {RegionID: 999}},
			},
		},
		Tuning: types.Tuning{
			NodeStoreBatchSize:    state.TestBatchSize,
			NodeStoreBatchTimeout: state.TestBatchTimeout,
		},
	}

	database, err := db.NewHeadscaleDatabase(cfg)
	require.NoError(t, err)

	user := database.CreateUserForTest("u1")
	n1 := database.CreateRegisteredNodeForTest(user, "n1")
	n2 := database.CreateRegisteredNodeForTest(user, "n2")
	require.NoError(t, database.Close())

	s, err := state.NewState(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	_, err = s.SetPolicy([]byte(`{"acls":[{"action":"accept","src":["*"],"dst":["*:*"]}]}`))
	require.NoError(t, err)

	m := &mapper{state: s, cfg: cfg}

	kinds := []struct {
		name string
		c    change.Change
		full bool
	}{
		{"full_update", change.FullUpdate(), true},
		{"full_self", change.FullSelf(n1.ID), true},
		{"user_removed", change.UserRemoved(), true},
		{"self_update", change.SelfUpdate(n1.ID), false},
		{"self_node_added", change.NodeAdded(n1.ID), false},
		{"policy_change", change.PolicyChange(), false},
		{"derp_map", change.DERPMap(), false},
		{"dns_config", change.DNSConfig(), false},
		{"peer_added", change.NodeAdded(n2.ID), false},
		{"peer_online", change.NodeOnline(n2.ID), false},
	}

	for _, collect := range []bool{false, true} {
		for _, k := range kinds {
			t.Run(fmt.Sprintf("collect=%t/%s", collect, k.name), func(t *testing.T) {
				cfg.CollectServices = collect

				resps, err := generateMapResponse(newMockNodeConnection(n1.ID), m, k.c)
				require.NoError(t, err)
				require.Len(t, resps, 1)

				value, isSet := resps[0].CollectServices.Get()
				assert.Equal(t, k.full, isSet, "set on full maps only")

				if k.full {
					assert.Equal(t, collect, value)
				}
			})
		}
	}
}
