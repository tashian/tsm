package cmd

import (
	"os"

	"github.com/spf13/cobra"
)

var jsonFlag bool

func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "tsm",
		Short:         "Tiny Secrets Manager — biometric-authenticated secrets for AI agents",
		Long:          "tsm stores secrets in an encrypted vault protected by Touch ID.\nIt runs a local daemon that the CLI auto-spawns on first use.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().BoolVar(&jsonFlag, "json", false, "output as JSON")

	root.AddCommand(
		newVersionCmd(),
		newStatusCmd(),
		newLockCmd(),
		newUnlockCmd(),
		newListCmd(),
		newInitCmd(),
		newAddCmd(),
		newGetCmd(),
		newEditCmd(),
		newRemoveCmd(),
		newResetCmd(),
		newConfigCmd(),
		newLogCmd(),
		newRunCmd(),
		newAWSCmd(),
		newDaemonCmd(),
	)

	return root
}

func Execute() {
	root := NewRootCmd()
	if err := root.Execute(); err != nil {
		writeError(os.Stderr, err, jsonFlag)
		os.Exit(1)
	}
}
