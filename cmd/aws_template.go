package cmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"tsm/internal/awsra"

	"github.com/spf13/cobra"
)

func newAWSTemplateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "template",
		Short: "Print the CloudFormation template that waits for deployment",
		Long: `Prints the template of the enrollment or renewal that is not deployed yet, so
that you can read it or deploy it yourself. It contains no secrets.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			return runAWSTemplate(awsStore(), name, os.Stdout)
		},
	}
}

func runAWSTemplate(store awsra.Store, name string, stdout io.Writer) error {
	e, err := loadPendingAWS(store, name)
	if err != nil {
		return err
	}
	data, err := awsTemplate(e)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s\n", data)
	return err
}

func loadPendingAWS(store awsra.Store, name string) (*awsra.Enrollment, error) {
	e, err := store.LoadPending(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no enrollment waits for deployment. Run '%s' first", awsCommand("enroll", name))
	}
	return e, err
}

func awsTemplate(e *awsra.Enrollment) ([]byte, error) {
	data, err := awsra.Template(e)
	if err != nil {
		return nil, fmt.Errorf("%w. Run '%s' again", err, awsCommand("enroll", e.Name))
	}
	return data, nil
}

// writeTempTemplate writes the template to a private temporary directory.
// The caller must call remove.
func writeTempTemplate(e *awsra.Enrollment) (path string, remove func(), err error) {
	data, err := awsTemplate(e)
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "tsm-aws-")
	if err != nil {
		return "", nil, err
	}
	remove = func() { os.RemoveAll(dir) }
	path = filepath.Join(dir, "template.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		remove()
		return "", nil, err
	}
	return path, remove, nil
}
