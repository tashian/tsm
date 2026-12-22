package cmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"tsm/internal/awsra"

	"github.com/spf13/cobra"
)

func newAWSLinkCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "link",
		Short: "Finish an enrollment or renewal with the stack's outputs (stdin)",
		Long: `Reads the CloudFormation stack's outputs from stdin and starts to use the
certificate that 'tsm aws enroll' made. 'tsm aws enroll' prints the full
command.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			if isTTY(int(os.Stdin.Fd())) {
				return errors.New("pipe the stack's outputs to this command. 'tsm aws enroll' prints the full command")
			}
			return runAWSLink(awsStore(), name, os.Stdin, os.Stdout)
		},
	}
}

func runAWSLink(store awsra.Store, name string, stdin io.Reader, stdout io.Writer) error {
	e, err := store.LoadPending(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("nothing to link. Run '%s' first", awsCommand("enroll", name))
	}
	if err != nil {
		return err
	}
	outputs, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return err
	}
	if err := e.Link(outputs); err != nil {
		return err
	}
	if err := store.Promote(e); err != nil {
		return err
	}

	return printAWSReady(stdout, e, false)
}

// printAWSReady ends a setup or renewal. configured means that the AWS config
// file already has the profile.
func printAWSReady(stdout io.Writer, e *awsra.Enrollment, configured bool) error {
	expires, err := e.Expires()
	if err != nil {
		return err
	}
	profile := awsProfile(e.Name)
	if jsonOutput() {
		return printJSONTo(stdout, map[string]any{
			"name": e.Name, "role_arn": e.RoleARN, "region": e.Region,
			"certificate_expires": expires.UTC().Format(time.RFC3339),
			"profile":             profile, "profile_configured": configured,
			"credential_process": credentialProcess(e.Name),
		})
	}
	fmt.Fprintf(stdout, "AWS enrollment '%s' is ready. Its certificate expires on %s.\n", e.Name, expires.Local().Format(time.DateOnly))
	if !configured {
		fmt.Fprintf(stdout, "\nMake sure that ~/.aws/config has this profile:\n\n[profile %s]\nregion = %s\ncredential_process = %s\n\n",
			profile, e.Region, credentialProcess(e.Name))
	}
	fmt.Fprintf(stdout, "Try it: aws sts get-caller-identity --profile %s\n", profile)
	return nil
}

// credentialProcess is the value for ~/.aws/config. It uses a full path
// because apps started from the Dock do not have the shell's PATH.
func credentialProcess(name string) string {
	tsm, err := exec.LookPath("tsm")
	if err != nil {
		tsm = "tsm"
	}
	if strings.ContainsAny(tsm, " \t") {
		tsm = `"` + tsm + `"`
	}
	return tsm + strings.TrimPrefix(awsCommand("credentials", name), "tsm")
}
