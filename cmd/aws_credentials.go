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
	out, _, err := awsSession(c, store, opts, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(opts.Stdout, out)
	return err
}

// awsSession returns this session's credentials as JSON, and the end of a new
// session. It starts one if there is none, or if the user selected a duration.
func awsSession(c client.Caller, store awsra.Store, opts awsCredentialsOptions, duration time.Duration) (string, *time.Time, error) {
	if _, err := loadAWS(store, opts.Name); err != nil {
		return "", nil, err
	}

	// Without the lock, each of several aws commands that start together
	// would show its own Touch ID dialog.
	unlock, err := lockFile(store.LockPath(opts.Name))
	if err != nil {
		return "", nil, err
	}
	defer unlock()

	// Load again: a renewal can finish while this process waits for the lock.
	e, err := loadAWS(store, opts.Name)
	if err != nil {
		return "", nil, err
	}
	id := map[string]any{"enrollment": e.ID()}
	var cached struct {
		Credentials *string `json:"credentials"`
	}
	if duration == 0 {
		if err := c.Call("aws.session.get", id, &cached); err != nil {
			return "", nil, handleError(err)
		}
		if cached.Credentials != nil {
			return *cached.Credentials, nil, nil
		}
	}

	if err := checkAWSCertificate(e, opts.Now()); err != nil {
		return "", nil, err
	}
	longest := time.Duration(e.DurationSeconds) * time.Second
	if duration == 0 {
		duration = longest
	} else if duration > longest {
		return "", nil, fmt.Errorf("enrollment '%s' permits sessions of up to %s. To change that (12h at most), run '%s --duration <length>'",
			e.Name, sessionLength(e), awsCommand("enroll", e.Name))
	}
	creds, err := startAWSSession(c, e, opts, duration)
	if err != nil {
		return "", nil, err
	}
	out, err := json.Marshal(creds)
	if err != nil {
		return "", nil, err
	}
	if err := c.Call("aws.session.put", map[string]any{
		"enrollment":  e.ID(),
		"credentials": string(out),
		"expires_at":  creds.Expiration.Unix(),
	}, nil); err != nil {
		return "", nil, handleError(err)
	}
	return string(out), &creds.Expiration, nil
}

func startAWSSession(c client.Caller, e *awsra.Enrollment, opts awsCredentialsOptions, duration time.Duration) (*awsra.Credentials, error) {
	req, err := awsra.NewRequest(e, duration, opts.Now())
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
