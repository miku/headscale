package integration

import (
	"strings"
	"testing"

	clientv0 "github.com/juanfont/headscale/gen/client/headscale/v0"
	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServerInfoCommands covers the standalone server/info commands that do not
// fit the resource CRUD groups: `debug health`, `version` and
// `generate private-key`. They are exercised against a populated server (one
// user with a node) so `debug health` reports a real, connected database.
func TestServerInfoCommands(t *testing.T) {
	IntegrationSkip(t)

	scenario, headscale := setupCLIScenario(t, "cli-serverinfo", []string{"user1"}, 1)
	defer scenario.ShutdownAssertNoPanics(t)

	t.Run("health", func(t *testing.T) {
		health := assertJSONRoundtrip[*clientv0.Health](t, headscale, []string{
			"headscale", "debug", "health", "--output", "json",
		})
		assert.True(t, health.DatabaseConnectivity, "database should be reachable")
		assert.True(t, health.Healthy, "server should be healthy")
	})

	t.Run("version", func(t *testing.T) {
		info := assertJSONRoundtrip[types.VersionInfo](t, headscale, []string{
			"headscale", "version", "--output", "json",
		})
		assert.NotEmpty(t, info.Version, "version string should be populated")
		assert.NotEmpty(t, info.Go.Version, "go version should be populated")
	})

	t.Run("generate-private-key", func(t *testing.T) {
		// generate has no --output: it prints the key alone.
		out, err := headscale.Execute([]string{"headscale", "generate", "private-key"})
		require.NoError(t, err)

		priv := strings.TrimSpace(out)
		assert.NotEmpty(t, priv, "generated private key should not be empty")
		assert.Contains(t, priv, "privkey:", "machine private key should carry the privkey: prefix")
	})
}
