package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"tsm/internal/awsra"
	"tsm/internal/client"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

type awsCredentialsOptions struct {
	Name      string
	Now       func() time.Time
	HTTP      *http.Client
	Stdout    io.Writer
	StdoutTTY bool
}

func newAWSCredentialsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "credentials",
		Short: "Print session credentials for the AWS CLI's credential_process",
		Long: `The AWS CLI and SDKs run this command through credential_process in
~/.aws/config. Do not run it yourself. It asks for Touch ID only when this
terminal or agent session has no live AWS session.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			return withClient(func(c client.Caller) error {
				return runAWSCredentials(c, awsStore(), awsCredentialsOptions{
					Name:      name,
					Now:       time.Now,
					HTTP:      &http.Client{Timeout: 30 * time.Second},
					Stdout:    os.Stdout,
					StdoutTTY: isTTY(int(os.Stdout.Fd())),
				})
			})
		},
	}
}

func runAWSCredentials(c client.Caller, store awsra.Store, opts awsCredentialsOptions) error {
	if opts.StdoutTTY {
		return fmt.Errorf("refusing to write AWS credentials to terminal\nUse the profile: aws sts get-caller-identity --profile %s", awsProfile(opts.Name))
	}
	if _, err := loadAWS(store, opts.Name); err != nil {
		return err
	}

	// Without the lock, each of several aws commands that start together
	// would show its own Touch ID dialog.
	unlock, err := lockFile(store.LockPath(opts.Name))
	if err != nil {
		return err
	}
	defer unlock()

	// Load again: a renewal can finish while this process waits for the lock.
	e, err := loadAWS(store, opts.Name)
	if err != nil {
		return err
	}
	id := map[string]any{"enrollment": e.ID()}
	var cached struct {
		Credentials *string `json:"credentials"`
	}
	if err := c.Call("aws.session.get", id, &cached); err != nil {
		return handleError(err)
	}
	if cached.Credentials != nil {
		_, err := fmt.Fprintln(opts.Stdout, *cached.Credentials)
		return err
	}

	if err := checkAWSCertificate(e, opts.Now()); err != nil {
		return err
	}
	creds, err := startAWSSession(c, e, opts)
	if err != nil {
		return err
	}
	out, err := json.Marshal(creds)
	if err != nil {
		return err
	}
	if err := c.Call("aws.session.put", map[string]any{
		"enrollment":  e.ID(),
		"credentials": string(out),
		"expires_at":  creds.Expiration.Unix(),
	}, nil); err != nil {
		return handleError(err)
	}
	_, err = fmt.Fprintln(opts.Stdout, string(out))
	return err
}

func startAWSSession(c client.Caller, e *awsra.Enrollment, opts awsCredentialsOptions) (*awsra.Credentials, error) {
	req, err := awsra.NewRequest(e, opts.Now())
	if err != nil {
		return nil, err
	}
	var signed struct {
		Signature string `json:"signature"`
	}
	if err := c.Call("aws.sign", map[string]any{
		"enrollment":        e.ID(),
		"key_blob":          e.KeyBlob,
		"region":            req.Region,
		"amz_date":          req.AmzDate,
		"body":              req.Body,
		"canonical_request": req.CanonicalRequest,
	}, &signed); err != nil {
		return nil, handleAWSError(err, e.Name)
	}
	if signed.Signature == "" {
		return nil, errors.New("tsmd returned no signature")
	}
	return req.Send(opts.HTTP, signed.Signature)
}

func lockFile(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { f.Close() }, nil
}
