package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tsm/internal/awsra"

	"github.com/spf13/cobra"
)

func newAWSDefaultCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "default",
		Short: "Make tsm the default AWS profile",
		Long: `Changes the AWS config file so that aws commands without --profile use tsm.
The current default profile keeps its settings under a different name. tsm
saves a copy of the file first.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			keepAs, _ := cmd.Flags().GetString("keep-as")
			force, _ := cmd.Flags().GetBool("force")
			opts := defaultAWSDeployOptions(name)
			opts.Interactive = opts.Interactive && !force
			return runAWSDefault(awsStore(), opts, keepAs)
		},
	}
	cmd.Flags().String("keep-as", "admin", "new name for the current default profile")
	cmd.Flags().Bool("force", false, "skip confirmation prompt")
	return cmd
}

func runAWSDefault(store awsra.Store, opts awsDeployOptions, keepAs string) error {
	e, err := loadAWS(store, opts.Name)
	if err != nil {
		return err
	}
	done := defaultUsesTSM(opts.AWS, e.Name)
	if !done {
		if done, err = makeAWSDefault(e, opts, keepAs); err != nil {
			return err
		}
	}
	if jsonOutput() {
		return printJSONTo(opts.Stdout, map[string]any{"ok": done, "default_uses_tsm": done})
	}
	if done {
		fmt.Fprintf(opts.Stdout, "The default AWS profile uses the enrollment '%s'.\n", e.Name)
	} else {
		fmt.Fprintln(opts.Stdout, "Not changed.")
	}
	return nil
}

var tsmProcess = regexp.MustCompile(`(^|/)tsm"? aws credentials( --name ([a-z0-9-]+))?$`)

// defaultEnrollment returns the enrollment that the default profile uses, or
// "" if it does not use tsm.
func defaultEnrollment(aws awsCLI) string {
	// 'configure get' fails if the setting is absent.
	out, err := aws("configure", "get", "credential_process", "--profile", "default")
	m := tsmProcess.FindStringSubmatch(strings.TrimSpace(string(out)))
	if err != nil || m == nil {
		return ""
	}
	if m[3] != "" {
		return m[3]
	}
	return defaultAWSName
}

func defaultUsesTSM(aws awsCLI, name string) bool { return defaultEnrollment(aws) == name }

func awsFile(variable, name string) string {
	if path := os.Getenv(variable); path != "" {
		return path
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".aws", name)
}

// makeAWSDefault asks, if it can, then changes the config file. It reports
// whether the default profile now uses tsm.
func makeAWSDefault(e *awsra.Enrollment, opts awsDeployOptions, keepAs string) (bool, error) {
	path := awsFile("AWS_CONFIG_FILE", "config")
	// The config can be a link into a dotfiles repository. Keep the link.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	config, err := readOptional(path)
	if err != nil {
		return false, err
	}
	credentials, err := readOptional(awsFile("AWS_SHARED_CREDENTIALS_FILE", "credentials"))
	if err != nil {
		return false, err
	}
	text, moved, err := awsra.MakeDefault(config, credentials, credentialProcess(e.Name), e.Region, keepAs)
	if err != nil {
		return false, err
	}

	if opts.Interactive {
		if current := awsra.DescribeDefault(config); current != "" {
			fmt.Fprintf(opts.Progress, "Your default AWS profile now:\n\n  %s\n\n", strings.ReplaceAll(current, "\n", "\n  "))
		} else {
			fmt.Fprint(opts.Progress, "You have no default AWS profile now.\n\n")
		}
		policy := e.PolicyARN[strings.LastIndex(e.PolicyARN, "/")+1:]
		description := "Plain 'aws' commands will sign in with Touch ID, and can do\nonly what the " + policy + " policy allows."
		if moved {
			description += "\n\nYour current default is kept as '" + keepAs + "'. To use it:\naws --profile " + keepAs + " ..."
		}
		ok, err := opts.Confirm("Make tsm your default AWS profile?", description, true)
		if err != nil || !ok {
			return false, err
		}
	}

	backup, err := replaceFile(path, config, text)
	if err != nil {
		return false, err
	}
	if backup != "" {
		fmt.Fprintf(opts.Progress, "Saved the previous AWS config file as %s\n", backup)
	}
	if moved {
		fmt.Fprintf(opts.Progress, "The previous default profile is now '%s'.\n", keepAs)
	}
	return true, nil
}

func readOptional(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

// replaceFile saves a copy of path, then replaces its content in one step.
func replaceFile(path, before, after string) (backup string, err error) {
	mode := fs.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
		backup = path + ".before-tsm-" + time.Now().Format("20060102-150405")
		if err := os.WriteFile(backup, []byte(before), 0o600); err != nil {
			return "", err
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp := path + ".tsm-tmp"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, []byte(after), mode); err != nil {
		return "", err
	}
	return backup, os.Rename(tmp, path)
}
