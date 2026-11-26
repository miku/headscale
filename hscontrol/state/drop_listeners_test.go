package state

import (
	"strconv"
	"testing"

	"github.com/juanfont/headscale/hscontrol/db"
	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
)

// TestNewStateDropsStoredListenersWhenOff pins that a restart with
// collect_services off removes the listening ports nodes reported while it
// was on, in memory and in the database, and that a restart with it on
// keeps them.
func TestNewStateDropsStoredListenersWhenOff(t *testing.T) {
	peerAPI := tailcfg.Service{Proto: tailcfg.PeerAPI4, Port: 41641}
	listener := tailcfg.Service{Proto: tailcfg.TCP, Port: 8096, Description: "jellyfin"}

	for _, collect := range []bool{false, true} {
		t.Run("collect="+strconv.FormatBool(collect), func(t *testing.T) {
			cfg := persistTestConfig(t.TempDir() + "/headscale.db")
			cfg.CollectServices = collect

			database, err := db.NewHeadscaleDatabase(cfg)
			require.NoError(t, err)

			user := database.CreateUserForTest("listeners-user")
			node := database.CreateRegisteredNodeForTest(user, "nas")
			node.Hostinfo = &tailcfg.Hostinfo{Hostname: "nas", OS: "linux", Services: []tailcfg.Service{listener, peerAPI}}
			require.NoError(t, database.DB.Select("Hostinfo").Updates(node).Error)
			require.NoError(t, database.Close())

			s, err := NewState(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { _ = s.Close() })

			want := []tailcfg.Service{peerAPI}
			if collect {
				want = []tailcfg.Service{listener, peerAPI}
			}

			nv, ok := s.GetNodeByID(node.ID)
			require.True(t, ok)
			assert.Equal(t, want, nv.Hostinfo().Services().AsSlice(), "in memory")
			assert.Equal(t, "linux", nv.Hostinfo().OS())

			var stored types.Node
			require.NoError(t, s.DB().DB.First(&stored, node.ID).Error)
			assert.Equal(t, want, stored.Hostinfo.Services, "in the database")
			assert.Equal(t, "nas", stored.Hostinfo.Hostname, "the rest of Hostinfo stays")
			assert.Equal(t, node.GivenName, stored.GivenName, "the rest of the row stays")
		})
	}
}
