package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"tsm/internal/awsra"
	"tsm/internal/client"

	"github.com/spf13/cobra"
)

func newAWSUnlockCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "unlock",
		Short: "Start an AWS session now, and select how long it lasts",
		Long: `Asks for Touch ID and starts an AWS session for this terminal or agent
session. aws commands then use it with no more prompts.

With --duration, it always starts a new session, which replaces the current
one. Without it, a new session has the length from 'tsm aws enroll', and a
session that is active stays as it is.

Examples:
  tsm aws unlock --duration 1h`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			duration, _ := cmd.Flags().GetDuration("duration")
			if cmd.Flags().Changed("duration") && duration < awsMinSession {
				return errAWSMinSession
			}
			return withClient(func(c client.Caller) error {
				return runAWSUnlock(c, awsStore(), awsCredentialsOptions{
					Name:   name,
					Now:    time.Now,
					HTTP:   &http.Client{Timeout: 30 * time.Second},
					Stdout: os.Stdout,
				}, duration)
			})
		},
	}
	cmd.Flags().Duration("duration", 0, "session length, from 15m to the enrolled length")
	return cmd
}

// awsMinSession is the shortest session that AWS gives.
const awsMinSession = 15 * time.Minute

var errAWSMinSession = errors.New("--duration must be 15m or more")

// runAWSUnlock never prints the credentials. duration is 0 if the user did not
// select one.
func runAWSUnlock(c client.Caller, store awsra.Store, opts awsCredentialsOptions, duration time.Duration) error {
	if duration != 0 && duration < awsMinSession {
		return errAWSMinSession
	}
	_, ends, err := awsSession(c, store, opts, duration)
	if err != nil {
		return err
	}
	started := ends != nil
	if jsonOutput() {
		out := map[string]any{"ok": true, "name": opts.Name, "started": started}
		if started {
			out["expires_at"] = ends.UTC().Format(time.RFC3339)
		}
		return printJSONTo(opts.Stdout, out)
	}
	if !started {
		fmt.Fprintln(opts.Stdout, "An AWS session is already active. 'tsm status' shows when it ends. To replace it, give --duration.")
		return nil
	}
	fmt.Fprintf(opts.Stdout, "AWS session started. It ends at %s.\n", ends.Local().Format("Jan 2 15:04"))
	return nil
}
