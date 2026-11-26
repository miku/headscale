package types

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectServicesConfig(t *testing.T) {
	base, err := os.ReadFile("testdata/base-domain-not-in-server-url.yaml")
	require.NoError(t, err)

	for _, tt := range []struct {
		name string
		line string
		want bool
	}{
		{"default", "", false},
		{"off", "collect_services: false\n", false},
		{"on", "collect_services: true\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			viper.Reset()

			dir := t.TempDir()

			config := append(append([]byte{}, base...), tt.line...)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), config, 0o600)) //nolint:gosec // the test's temp dir
			require.NoError(t, LoadConfig(dir, false))

			cfg, err := LoadServerConfig()
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.CollectServices)
		})
	}
}
