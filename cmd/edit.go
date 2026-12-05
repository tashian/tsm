package cmd

import (
	"fmt"
	"io"
	"os"
	"strings"

	"tsm/internal/client"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func newEditCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "edit <name>",
		Short: "Modify a secret's value, description, or confirm flag",
		Long: `Modify a secret interactively via TUI, or non-interactively via flags.

Interactive:  tsm edit foo
Metadata:     tsm edit foo --description "rotated" --no-confirm
From file:    tsm edit foo --from-file /path/to/key
Piped:        pbpaste | tsm edit foo --from-file -

The new value comes from a file or stdin, never from a flag. Stdin is read
only when you give --from-file -. Fields you do not name stay as they are.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withUnlockedClient(func(c client.Caller) error {
				return runEdit(cmd, c, args[0])
			})
		},
	}
	cmd.Flags().String("display-name", "", "new display name (empty string clears)")
	cmd.Flags().String("description", "", "new description")
	cmd.Flags().String("value", "", "not supported — use --from-file")
	cmd.Flags().String("from-file", "", "read the new secret value from a file ('-' reads stdin)")
	cmd.Flags().Bool("confirm", false, "set confirm flag")
	cmd.Flags().Bool("no-confirm", false, "clear confirm flag")
	cmd.Flags().StringSlice("tags", nil, "replace tags")
	cmd.Flags().Bool("no-input", false, "non-interactive mode")
	cmd.Flags().MarkHidden("value")
	return cmd
}

// readEditValue reads the new secret value from path, or from stdin when
// path is "-". It trims trailing newlines, as 'tsm add --from-file' does.
func readEditValue(path string, stdin io.Reader) (string, error) {
	var data []byte
	var err error
	if path == "-" {
		if f, ok := stdin.(*os.File); ok && isTTY(int(f.Fd())) {
			return "", fmt.Errorf("--from-file - reads the secret value from stdin, and stdin is a terminal; pipe the value or give a file path")
		}
		if data, err = io.ReadAll(stdin); err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
	} else if data, err = os.ReadFile(path); err != nil {
		return "", fmt.Errorf("read file: %w", err)
	}
	value := strings.TrimRight(string(data), "\n")
	if value == "" {
		return "", fmt.Errorf("secret value is required")
	}
	return value, nil
}

func runEdit(cmd *cobra.Command, c client.Caller, name string) error {
	// A value in a flag leaks to shell history and the process argv.
	if cmd.Flags().Changed("value") {
		return fmt.Errorf("--value is not supported: use --from-file <path>, or --from-file - to read stdin")
	}

	var secrets []secretMetadata
	if err := c.Call("vault.list", nil, &secrets); err != nil {
		return handleError(err)
	}

	var current *secretMetadata
	for i := range secrets {
		if strings.EqualFold(secrets[i].Name, name) {
			current = &secrets[i]
			break
		}
	}
	if current == nil {
		return fmt.Errorf("secret '%s' not found", name)
	}

	params := map[string]any{"name": name}

	noInput, _ := cmd.Flags().GetBool("no-input")

	if !noInput && term.IsTerminal(int(os.Stdin.Fd())) && !cmd.Flags().Changed("display-name") && !cmd.Flags().Changed("description") && !cmd.Flags().Changed("confirm") && !cmd.Flags().Changed("no-confirm") && !cmd.Flags().Changed("tags") && !cmd.Flags().Changed("from-file") {
		displayName := current.DisplayName
		description := current.Description
		confirm := current.Confirm
		var newValue string

		form := huh.NewForm(
			huh.NewGroup(
				huh.NewInput().
					Title("Display name").
					Description("Shown in 'tsm list'. Leave as-is to keep, blank to clear.").
					Value(&displayName),
				huh.NewText().
					Title("Description").
					Description(fmt.Sprintf("Current: %s", current.Description)).
					Value(&description),
				huh.NewInput().
					Title("New value (leave empty to keep current)").
					EchoMode(huh.EchoModePassword).
					Value(&newValue),
				huh.NewConfirm().
					Title("Require confirmation on every access?").
					Value(&confirm),
			),
		)
		if err := form.Run(); err != nil {
			return err
		}

		if displayName != current.DisplayName {
			params["display_name"] = displayName
		}
		if description != current.Description {
			params["description"] = description
		}
		if newValue != "" {
			params["value"] = newValue
		}
		if confirm != current.Confirm {
			params["confirm"] = confirm
		}
	} else {
		// Read the value first: a bad value must stop the whole edit.
		if cmd.Flags().Changed("from-file") {
			path, _ := cmd.Flags().GetString("from-file")
			v, err := readEditValue(path, cmd.InOrStdin())
			if err != nil {
				return err
			}
			params["value"] = v
		}
		if cmd.Flags().Changed("display-name") {
			v, _ := cmd.Flags().GetString("display-name")
			params["display_name"] = v
		}
		if cmd.Flags().Changed("description") {
			v, _ := cmd.Flags().GetString("description")
			params["description"] = v
		}
		if cmd.Flags().Changed("confirm") {
			params["confirm"] = true
		}
		if cmd.Flags().Changed("no-confirm") {
			params["confirm"] = false
		}
		if cmd.Flags().Changed("tags") {
			v, _ := cmd.Flags().GetStringSlice("tags")
			params["tags"] = v
		}
	}

	// params always holds "name"; anything beyond it is a change.
	if len(params) == 1 {
		fmt.Println("No changes specified.")
		return nil
	}

	if err := c.Call("vault.edit", params, nil); err != nil {
		return handleError(err)
	}

	if jsonOutput() {
		return printJSON(map[string]bool{"ok": true})
	}
	fmt.Printf("Secret '%s' updated.\n", name)
	return nil
}
