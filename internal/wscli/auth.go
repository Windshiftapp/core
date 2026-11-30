package wscli

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

var authCmd = &cobra.Command{
	Use:   "auth",
	Short: "Authentication commands",
	Long:  `Commands for inspecting and rotating the credentials the CLI uses.`,
}

var authRefreshCmd = &cobra.Command{
	Use:   "refresh",
	Short: "Re-mint the credential this directory uses",
	Long: `Re-mint the token the current directory resolves to: the token in the
project ws.toml when that file owns one, otherwise the global token. The new
token is written back to the config file that owns it and the replaced token is
revoked. This is the credential-only form of ` + "`ws init --refresh`" + `; it does not
regenerate WINDSHIFT.md or touch other project files.

Examples:
  ws auth refresh                         # Rotate the token in use
  ws init --refresh                       # Rotate, then regenerate project docs`,
	Args: cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		emitConfigWarnings()
		if strings.TrimSpace(cfg.Server.URL) == "" {
			return fmt.Errorf("server URL not configured. Run `ws init --global` first, or pass --url")
		}
		reader := bufio.NewReader(stdin)
		_, _, err := refreshEffectiveToken(reader)
		return err
	},
}

func init() {
	rootCmd.AddCommand(authCmd)
	authCmd.AddCommand(authRefreshCmd)
}
