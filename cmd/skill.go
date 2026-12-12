package cmd

import (
	_ "embed"
	"fmt"

	"github.com/spf13/cobra"
)

//go:embed skill_qa.md
var skillQADoc string

//go:embed skill.md
var skillDoc string

var skillCmd = &cobra.Command{
	Use:       "skill [qa]",
	Short:     "Print the embedded agent reference ('qa' for the product QA reference)",
	Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
	ValidArgs: []string{"qa"},
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			fmt.Fprint(stdout, skillQADoc)
			return nil
		}
		fmt.Fprint(stdout, skillDoc)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(skillCmd)
}
