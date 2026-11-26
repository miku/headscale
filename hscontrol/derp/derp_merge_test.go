package derp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
)

// TestMergeDERPMapsClonesRegions ensures merged DERP maps own their regions
// rather than aliasing the source pointers, so a later in-place node shuffle
// cannot mutate a shared or previously served map.
func TestMergeDERPMapsClonesRegions(t *testing.T) {
	src := &tailcfg.DERPMap{
		Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{
			1: {RegionID: 1, Nodes: []*tailcfg.DERPNode{{Name: "a"}, {Name: "b"}}},
		},
	}

	merged := mergeDERPMaps([]*tailcfg.DERPMap{src})

	assert.NotSame(t, src.Regions[1], merged.Regions[1],
		"merged region must not alias the source region pointer")

	merged.Regions[1].Nodes[0] = &tailcfg.DERPNode{Name: "mutated"}
	assert.Equal(t, "a", src.Regions[1].Nodes[0].Name,
		"source region was mutated through a shared pointer")
}

// TestMergeDERPMapsHomeParams ensures HomeParams survives the merge, from
// the last map that sets it, so a derp.paths file can score the regions of
// a derp.urls map. Clients scale region latencies by RegionScore when they
// pick their home DERP.
func TestMergeDERPMapsHomeParams(t *testing.T) {
	urlMap := &tailcfg.DERPMap{
		Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{1: {RegionID: 1}},
	}
	first := &tailcfg.DERPMap{
		Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{900: {RegionID: 900}},
		HomeParams: &tailcfg.DERPHomeParams{
			RegionScore: map[tailcfg.DERPRegionID]float64{900: 0.9},
		},
	}
	last := &tailcfg.DERPMap{
		Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{901: {RegionID: 901}},
		HomeParams: &tailcfg.DERPHomeParams{
			RegionScore: map[tailcfg.DERPRegionID]float64{900: 0.5, 1: 2},
		},
	}

	assert.Nil(t, mergeDERPMaps([]*tailcfg.DERPMap{urlMap}).HomeParams,
		"no map sets HomeParams, so the merged map has none")

	merged := mergeDERPMaps([]*tailcfg.DERPMap{urlMap, first, last, urlMap})
	assert.Len(t, merged.Regions, 3)
	require.NotNil(t, merged.HomeParams, "HomeParams was dropped")
	assert.Equal(t, last.HomeParams.RegionScore, merged.HomeParams.RegionScore,
		"HomeParams comes from the last map that sets it")

	merged.HomeParams.RegionScore[900] = 0.1
	assert.InDelta(t, 0.5, last.HomeParams.RegionScore[900], 0,
		"source HomeParams was mutated through a shared map")
}
