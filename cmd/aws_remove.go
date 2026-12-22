package cmd

import (
	"fmt"
	"io"
	"os"

	"tsm/internal/awsra"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"
)

func newAWSRemoveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Delete an AWS enrollment from this Mac",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			force, _ := cmd.Flags().GetBool("force")
			if !force && isTTY(int(os.Stdin.Fd())) {
				var confirmed bool
				if err := huh.NewForm(huh.NewGroup(huh.NewConfirm().
					Title(fmt.Sprintf("Remove AWS enrollment '%s'?", name)).
					Description("Its key cannot be recovered.").
					Value(&confirmed))).Run(); err != nil {
					return err
				}
				if !confirmed {
					fmt.Println("Cancelled.")
					return nil
				}
			}
			return runAWSRemove(awsStore(), name, os.Stdout)
		},
	}
	cmd.Flags().Bool("force", false, "skip confirmation prompt")
	return cmd
}

func runAWSRemove(store awsra.Store, name string, stdout io.Writer) error {
	e, err := store.Load(name)
	if err != nil {
		if e, err = store.LoadPending(name); err != nil {
			return fmt.Errorf("no AWS enrollment '%s' on this Mac", name)
		}
	}
	if err := store.Remove(name); err != nil {
		return err
	}
	deleteStack := fmt.Sprintf("aws cloudformation delete-stack --profile ADMIN --region %s --stack-name %s", e.Region, e.CommonName)
	if jsonOutput() {
		return printJSONTo(stdout, map[string]any{"ok": true, "delete_stack_command": deleteStack})
	}
	fmt.Fprintf(stdout, "AWS enrollment '%s' removed from this Mac. To remove its role and trust anchor from AWS:\n\n   %s\n\n", name, deleteStack)
	fmt.Fprintf(stdout, "Credentials that AWS already issued work until they expire. Also remove [profile %s] from ~/.aws/config,\nand [default] if it uses tsm.\n", awsProfile(name))
	return nil
}
