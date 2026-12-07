package cmd

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"tsm/internal/client"

	"github.com/spf13/cobra"
)

type secretMetadata struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	Description string     `json:"description"`
	Confirm     bool       `json:"confirm"`
	Tags        []string   `json:"tags"`
	Created     time.Time  `json:"created"`
	Updated     *time.Time `json:"updated,omitempty"`
}

// listOptions narrows the list. Terms match any field (any term may match);
// Tags must all be present; Since keeps entries created or updated within
// that long before Now.
type listOptions struct {
	Terms []string
	Tags  []string
	Since time.Duration
	Now   time.Time
}

func newListCmd() *cobra.Command {
	var opts listOptions
	cmd := &cobra.Command{
		Use:   "list [term...]",
		Short: "List secrets (names and descriptions, never values)",
		Long: `List secrets: names, display names, descriptions, tags, and the confirm
flag. Never values.

With terms, list only the secrets where any term appears in the name,
display name, description, or a tag. Matching ignores case.

--tag keeps only the secrets that carry every given tag (whole tag,
case ignored). --since keeps only the secrets created or changed within
that duration. JSON output includes the created and updated times.

Examples:
  tsm list
  tsm list anthropic
  tsm list aws amazon --json
  tsm list --tag project:acme --json
  tsm list --since 10m --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Terms = args
			opts.Now = time.Now()
			return withUnlockedClient(func(c client.Caller) error {
				return runList(c, opts, os.Stdout)
			})
		},
	}
	cmd.Flags().StringArrayVar(&opts.Tags, "tag", nil, "only secrets with this tag; repeat to require several")
	cmd.Flags().DurationVar(&opts.Since, "since", 0, "only secrets created or changed within this duration (e.g. 10m, 2h)")
	return cmd
}

func runList(c client.Caller, opts listOptions, stdout io.Writer) error {
	var secrets []secretMetadata
	if err := c.Call("vault.list", nil, &secrets); err != nil {
		return handleError(err)
	}
	secrets = filterSecrets(secrets, opts)
	terms := opts.Terms

	if jsonOutput() {
		return printJSONTo(stdout, secrets)
	}

	if len(secrets) == 0 {
		if len(terms) > 0 || len(opts.Tags) > 0 || opts.Since > 0 {
			fmt.Fprintf(stdout, "No secrets match %s.\n", describeFilter(opts))
		} else {
			fmt.Fprintln(stdout, "No secrets stored. Run 'tsm add' to add one.")
		}
		return nil
	}

	for _, s := range secrets {
		confirm := ""
		if s.Confirm {
			confirm = " [confirm]"
		}
		tags := ""
		if len(s.Tags) > 0 {
			tags = " (" + strings.Join(s.Tags, ", ") + ")"
		}
		label := s.Name
		if s.DisplayName != "" && s.DisplayName != s.Name {
			label = s.DisplayName
		}
		fmt.Fprintf(stdout, "  %s%s%s\n", label, confirm, tags)
		if s.DisplayName != "" && s.DisplayName != s.Name {
			fmt.Fprintf(stdout, "    id: %s\n", s.Name)
		}
		if s.Description != "" {
			fmt.Fprintf(stdout, "    %s\n", s.Description)
		}
	}
	return nil
}

// filterSecrets applies every filter in opts. With no filters it keeps
// them all. The result is never nil, so JSON output is [] rather than null.
func filterSecrets(secrets []secretMetadata, opts listOptions) []secretMetadata {
	out := []secretMetadata{}
	for _, s := range secrets {
		if len(opts.Terms) > 0 && !matchesAny(s, opts.Terms) {
			continue
		}
		if !hasAllTags(s, opts.Tags) {
			continue
		}
		if opts.Since > 0 && lastChanged(s).Before(opts.Now.Add(-opts.Since)) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func describeFilter(opts listOptions) string {
	parts := []string{}
	if len(opts.Terms) > 0 {
		parts = append(parts, fmt.Sprintf("%q", strings.Join(opts.Terms, " ")))
	}
	for _, t := range opts.Tags {
		parts = append(parts, "tag "+t)
	}
	if opts.Since > 0 {
		parts = append(parts, "changed within "+opts.Since.String())
	}
	return strings.Join(parts, ", ")
}

func hasAllTags(s secretMetadata, want []string) bool {
	for _, w := range want {
		found := false
		for _, t := range s.Tags {
			if strings.EqualFold(t, w) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func lastChanged(s secretMetadata) time.Time {
	if s.Updated != nil && s.Updated.After(s.Created) {
		return *s.Updated
	}
	return s.Created
}

func matchesAny(s secretMetadata, terms []string) bool {
	fields := append([]string{s.Name, s.DisplayName, s.Description}, s.Tags...)
	for _, term := range terms {
		t := strings.ToLower(term)
		for _, f := range fields {
			if strings.Contains(strings.ToLower(f), t) {
				return true
			}
		}
	}
	return false
}
