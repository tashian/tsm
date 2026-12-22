package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"tsm/internal/awsra"
	"tsm/internal/jsonrpc"
	"tsm/internal/paths"

	"github.com/spf13/cobra"
)

const defaultAWSName = "default"

func newAWSCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "aws",
		Short: "Get AWS sessions with Touch ID, with no stored AWS keys",
		Long: `Get temporary AWS credentials through IAM Roles Anywhere. The private key is
in this Mac's Secure Enclave and needs Touch ID for each new session.

An AWS session belongs to one terminal or agent session. It lasts until AWS
expires it, you run 'tsm lock', or tsmd stops. It does not use the vault or
the vault's TTL, and it continues while the screen is locked.

To set up, run 'tsm aws enroll' and follow the steps that it prints.`,
	}
	cmd.PersistentFlags().String("name", defaultAWSName, "enrollment name, if you use more than one account or role")
	cmd.AddCommand(newAWSEnrollCmd(), newAWSLinkCmd(), newAWSCredentialsCmd(), newAWSRemoveCmd())
	return cmd
}

func awsStore() awsra.Store { return awsra.Store{Dir: paths.AWSDir()} }

func awsCommand(sub, name string) string {
	if name == defaultAWSName {
		return "tsm aws " + sub
	}
	return "tsm aws " + sub + " --name " + name
}

func awsProfile(name string) string {
	if name == defaultAWSName {
		return "tsm"
	}
	return "tsm-" + name
}

// loadAWS loads a linked enrollment, or says which setup step is next.
func loadAWS(store awsra.Store, name string) (*awsra.Enrollment, error) {
	e, err := store.Load(name)
	if !errors.Is(err, fs.ErrNotExist) {
		return e, err
	}
	if _, err := store.LoadPending(name); err == nil {
		return nil, fmt.Errorf("AWS enrollment '%s' is not complete. Deploy its stack, then run '%s'.\nTo start again with a new certificate, run '%s'",
			name, awsCommand("link", name), awsCommand("enroll", name))
	}
	return nil, fmt.Errorf("no AWS enrollment '%s' on this Mac. Run '%s'", name, awsCommand("enroll", name))
}

// renewAWS is the instruction for a certificate or key that no longer works.
func renewAWS(name string) string {
	return fmt.Sprintf("To renew, run '%s' and follow the steps that it prints. You need a different AWS login that can update the stack.",
		awsCommand("enroll", name))
}

// checkAWSCertificate fails if the certificate expired. Call it before any
// Touch ID prompt: AWS would refuse the session that the prompt pays for.
func checkAWSCertificate(e *awsra.Enrollment, now time.Time) error {
	expires, err := e.Expires()
	if err != nil {
		return err
	}
	if !now.Before(expires) {
		return fmt.Errorf("the certificate of AWS enrollment '%s' expired on %s.\n%s",
			e.Name, expires.Local().Format(time.DateOnly), renewAWS(e.Name))
	}
	return nil
}

// handleAWSError adds the renewal steps when the Secure Enclave key is dead.
func handleAWSError(err error, name string) error {
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeAWSKeyUnusable {
		return fmt.Errorf("%s\n%s", rpcErr.Message, renewAWS(name))
	}
	return handleError(err)
}

func shellPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return "'" + path + "'"
}
