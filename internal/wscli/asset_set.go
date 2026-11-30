package wscli

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
)

var assetSetCmd = newAssetSetCmd("asset-set", "Browse asset sets")

// newAssetSetCmd builds the read-only asset set group. `ws asset-set` keeps the
// original top-level spelling; `ws asset set` exposes the same commands from
// asset help.
func newAssetSetCmd(use, short string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long: `Read-only commands for asset sets. Mutations (create / edit / archive,
roles, everyone-role, and set CRUD) remain available through the admin UI.`,
	}
	cmd.AddCommand(newAssetSetListCmd())
	cmd.AddCommand(newAssetSetGetCmd())
	return cmd
}

func newAssetSetListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List asset sets visible to the caller",
		RunE: func(_ *cobra.Command, _ []string) error {
			client, err := NewClient()
			if err != nil {
				return err
			}
			sets, err := client.ListAssetSets()
			if err != nil {
				return fmt.Errorf("failed to list asset sets: %w", err)
			}
			NewOutput().Print(sets)
			return nil
		},
	}
}

func newAssetSetGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get an asset set",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			client, err := NewClient()
			if err != nil {
				return err
			}
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid asset set id %q: %w", args[0], err)
			}
			s, err := client.GetAssetSet(id)
			if err != nil {
				return fmt.Errorf("failed to get asset set: %w", err)
			}
			NewOutput().Print(s)
			return nil
		},
	}
}

func init() {
	rootCmd.AddCommand(assetSetCmd)
	assetCmd.AddCommand(newAssetSetCmd("set", "Browse asset sets from the asset domain"))
}
