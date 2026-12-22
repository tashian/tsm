package cmd

import (
	"fmt"
	"io"
	"os"
	"time"

	"tsm/internal/awsra"
	"tsm/internal/client"
	"tsm/internal/paths"

	"github.com/spf13/cobra"
)

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show vault state, TTL remaining, daemon status",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withClient(func(c client.Caller) error {
				return runStatus(c, awsStore(), time.Now(), os.Stdout)
			})
		},
	}
}

func runStatus(c client.Caller, store awsra.Store, now time.Time, stdout io.Writer) error {
	var s struct {
		Locked              bool `json:"locked"`
		TTLRemainingSeconds *int `json:"ttl_remaining_seconds"`
		SecretCount         int  `json:"secret_count"`
	}
	if err := c.Call("vault.status", nil, &s); err != nil {
		return handleError(err)
	}

	vaultPath := paths.VaultFile()
	aws := awsStatuses(c, store)

	if jsonOutput() {
		out := map[string]any{
			"version":    Version,
			"vault_path": vaultPath,
			"locked":     s.Locked,
		}
		// The daemon reports 0 while locked; leave the count out until it is real.
		if !s.Locked {
			out["secret_count"] = s.SecretCount
		}
		if s.TTLRemainingSeconds != nil {
			out["ttl_remaining_seconds"] = *s.TTLRemainingSeconds
		}
		if len(aws) > 0 {
			out["aws"] = aws
		}
		return printJSONTo(stdout, out)
	}

	fmt.Fprintf(stdout, "tsm %s\n", Version)
	fmt.Fprintf(stdout, "Vault file: %s\n", vaultPath)
	if s.Locked {
		fmt.Fprintln(stdout, "Vault: locked")
	} else {
		fmt.Fprintln(stdout, "Vault: unlocked")
		if s.TTLRemainingSeconds != nil {
			hours := *s.TTLRemainingSeconds / 3600
			minutes := (*s.TTLRemainingSeconds % 3600) / 60
			fmt.Fprintf(stdout, "TTL remaining: %dh %dm\n", hours, minutes)
		}
	}
	if !s.Locked {
		fmt.Fprintf(stdout, "Secrets: %d\n", s.SecretCount)
	}
	for _, a := range aws {
		a.print(stdout, now)
	}
	return nil
}

type awsStatus struct {
	Name               string     `json:"name"`
	RoleARN            string     `json:"role_arn,omitempty"`
	CertificateExpires *time.Time `json:"certificate_expires,omitempty"`
	SessionExpires     *time.Time `json:"session_expires,omitempty"`
	Error              string     `json:"error,omitempty"`
}

// awsStatuses describes each AWS enrollment. A problem with AWS files must
// not hide the vault's status, so it becomes part of the output.
func awsStatuses(c client.Caller, store awsra.Store) []awsStatus {
	enrollments, err := store.List()
	if err != nil {
		return []awsStatus{{Error: err.Error()}}
	}
	var out []awsStatus
	for _, e := range enrollments {
		a := awsStatus{Name: e.Name, RoleARN: e.RoleARN}
		if t, err := e.Expires(); err != nil {
			a.Error = err.Error()
		} else {
			a.CertificateExpires = &t
		}
		var session struct {
			ExpiresAt *int64 `json:"expires_at"`
		}
		if err := c.Call("aws.session.status", map[string]any{"enrollment": e.ID()}, &session); err != nil {
			a.Error = err.Error()
		} else if session.ExpiresAt != nil {
			t := time.Unix(*session.ExpiresAt, 0).UTC()
			a.SessionExpires = &t
		}
		out = append(out, a)
	}
	return out
}

func (a awsStatus) print(w io.Writer, now time.Time) {
	if a.Name != "" {
		session := "no session"
		if a.SessionExpires != nil {
			session = "session until " + a.SessionExpires.Local().Format("Jan 2 15:04")
		}
		fmt.Fprintf(w, "AWS '%s': %s\n", a.Name, session)
	}
	if a.Error != "" {
		fmt.Fprintf(w, "  Error: %s\n", a.Error)
	}
	if a.CertificateExpires == nil {
		return
	}
	date := a.CertificateExpires.Local().Format(time.DateOnly)
	switch left := a.CertificateExpires.Sub(now); {
	case left <= 0:
		fmt.Fprintf(w, "  Certificate expired on %s. %s\n", date, renewAWS(a.Name))
	case left <= awsra.RenewWarning:
		fmt.Fprintf(w, "  Certificate expires soon, on %s. %s\n", date, renewAWS(a.Name))
	default:
		fmt.Fprintf(w, "  Certificate expires on %s\n", date)
	}
}
