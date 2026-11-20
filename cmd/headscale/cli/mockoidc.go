package cli

import (
	"context"
	"fmt"
	"os"

	"github.com/juanfont/headscale/cmd/headscale/mockoidc"
	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(mockOidcCmd)
}

var mockOidcCmd = &cobra.Command{
	Use:   "mockoidc",
	Short: "Runs a mock OIDC server for testing",
	Long:  "This internal command runs a OpenID Connect for testing purposes",
	RunE: func(cmd *cobra.Command, args []string) error {
		err := mockoidc.Run(context.Background(), os.Environ())
		if err != nil {
			return fmt.Errorf("running mock OIDC server: %w", err)
		}

		return nil
	},
}
