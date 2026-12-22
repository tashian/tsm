package cmd

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"tsm/internal/awsra"
	"tsm/internal/client"

	"github.com/spf13/cobra"
)

type awsEnrollOptions struct {
	Name     string
	Region   string        // "" keeps the current enrollment's value
	Policy   string        // same
	Duration time.Duration // 0: same, or 12h
	Days     int           // 0: same, or 730
	Now      time.Time
	Deploy   awsDeployOptions
}

// defaultAWSPolicy is for new enrollments only. A renewal keeps its policy.
const defaultAWSPolicy = "PowerUserAccess"

func newAWSEnrollCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "enroll",
		Short: "Create or renew this Mac's AWS key and certificate",
		Long: `Creates a key in the Secure Enclave and a certificate for it, and a
CloudFormation template. In a terminal, it then shows the plan and asks before
it deploys the template with the aws CLI.

Without a terminal, or with --json, it changes nothing in AWS. It prints the
plan and the 'tsm aws deploy' command to run after the user approves. Give
--admin-profile to include the AWS account in the plan.

To renew, run it again with no flags. The region, policy, and other settings
stay the same, and the current certificate works until the new
one is deployed.

Examples:
  tsm aws enroll --region us-west-2
  tsm aws enroll --region us-west-2 --policy ReadOnlyAccess
  tsm aws enroll
  tsm aws enroll --admin-profile admin --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			opts := awsEnrollOptions{Name: name, Now: time.Now(), Deploy: defaultAWSDeployOptions(name)}
			opts.Deploy.AdminProfile, _ = cmd.Flags().GetString("admin-profile")
			opts.Region, _ = cmd.Flags().GetString("region")
			opts.Policy, _ = cmd.Flags().GetString("policy")
			opts.Duration, _ = cmd.Flags().GetDuration("duration")
			opts.Days, _ = cmd.Flags().GetInt("days")
			return withClient(func(c client.Caller) error {
				return runAWSEnroll(c, awsStore(), opts)
			})
		},
	}
	cmd.Flags().String("admin-profile", "", "AWS CLI profile to deploy with")
	cmd.Flags().String("region", "", "AWS region, for example us-west-2")
	cmd.Flags().String("policy", "", "AWS managed policy name or policy ARN: what a session can do (default "+defaultAWSPolicy+" for a new enrollment)")
	cmd.Flags().Duration("duration", 0, "session length, 15m to 12h (default 12h)")
	cmd.Flags().Int("days", 0, "certificate lifetime in days (default 730)")
	return cmd
}

func runAWSEnroll(c client.Caller, store awsra.Store, opts awsEnrollOptions) error {
	e, renewal, err := newAWSEnrollment(store, opts)
	if err != nil {
		return err
	}

	// Look up the account before making a key, so a wrong profile fails early.
	d := opts.Deploy
	var id *awsIdentity
	if d.AdminProfile != "" {
		current, err := currentAWS(store, e.Name)
		if err != nil {
			return err
		}
		if id, err = adminIdentity(d.AWS, d.AdminProfile, e.Name, current); err != nil {
			return err
		}
	}

	var key struct {
		KeyBlob   string `json:"key_blob"`
		PublicKey string `json:"public_key"`
	}
	if err := c.Call("aws.key.create", nil, &key); err != nil {
		return handleError(err)
	}
	pub, err := base64.StdEncoding.DecodeString(key.PublicKey)
	if err != nil {
		return fmt.Errorf("decode public key: %w", err)
	}
	ca, leaf, err := awsra.Issue(pub, e.CommonName, e.Days, opts.Now)
	if err != nil {
		return err
	}
	e.KeyBlob, e.Certificate, e.CACertificate = key.KeyBlob, leaf, ca
	if err := store.SavePending(e); err != nil {
		return err
	}
	if d.Interactive {
		err := runAWSDeploy(store, d)
		if !errors.Is(err, errDeployDeclined) {
			return err
		}
	}
	return printAWSEnroll(d.Stdout, e, renewal, d.AdminProfile, id)
}

// newAWSEnrollment starts from the current enrollment, if there is one, so a
// renewal keeps the same stack, role, and settings.
func newAWSEnrollment(store awsra.Store, opts awsEnrollOptions) (e *awsra.Enrollment, renewal bool, err error) {
	if err := awsra.ValidateName(opts.Name); err != nil {
		return nil, false, err
	}
	e, err = store.Load(opts.Name)
	renewal = err == nil
	if errors.Is(err, fs.ErrNotExist) {
		// An unfinished enrollment may already have a stack. Keep its name.
		e, err = store.LoadPending(opts.Name)
	}
	if errors.Is(err, fs.ErrNotExist) {
		if opts.Region == "" {
			return nil, false, errors.New("a new enrollment needs --region, for example:\n" +
				"  tsm aws enroll --region us-west-2")
		}
		id := make([]byte, 4)
		if _, err := rand.Read(id); err != nil {
			return nil, false, err
		}
		// The random part keeps two Macs in one account apart.
		e = &awsra.Enrollment{
			Name: opts.Name, CommonName: "tsm-" + opts.Name + "-" + hex.EncodeToString(id),
			PolicyARN: awsra.PolicyARN(defaultAWSPolicy), DurationSeconds: 43200, Days: 730,
		}
	} else if err != nil {
		return nil, false, err
	}

	if opts.Region != "" {
		if renewal && opts.Region != e.Region {
			return nil, false, fmt.Errorf("enrollment '%s' is in %s. To use %s, enroll with a different --name", e.Name, e.Region, opts.Region)
		}
		e.Region = opts.Region
	}
	if opts.Policy != "" {
		e.PolicyARN = awsra.PolicyARN(opts.Policy)
	}
	if opts.Duration != 0 {
		e.DurationSeconds = int(opts.Duration / time.Second)
	}
	if opts.Days != 0 {
		e.Days = opts.Days
	}
	return e, renewal, e.Validate()
}

// printAWSEnroll shows the plan and the commands that carry it out. id is nil
// if the caller gave no admin profile.
func printAWSEnroll(w io.Writer, e *awsra.Enrollment, renewal bool, adminProfile string, id *awsIdentity) error {
	profile, account := "ADMIN", "ACCOUNT"
	if id != nil {
		profile, account = adminProfile, id.Account
	}
	deploy := approvedDeployCommand(e.Name, profile, account)
	template := awsCommand("template", e.Name)
	file := e.CommonName + ".json"
	manual := []string{
		template + " > " + file,
		"aws " + shellJoin(awsDeployArgs(e, profile, file)),
		fmt.Sprintf("aws cloudformation describe-stacks --profile %s --region %s --stack-name %s --query 'Stacks[0].Outputs' --output json | %s",
			shellQuote(profile), e.Region, e.CommonName, awsCommand("link", e.Name)),
	}
	if jsonOutput() {
		out := map[string]any{
			"name": e.Name, "renewal": renewal, "stack_name": e.CommonName, "region": e.Region,
			"policy_arn": e.PolicyARN, "duration_seconds": e.DurationSeconds, "template_command": template,
			"deploy_command": deploy, "manual_commands": manual,
		}
		if id != nil {
			out["account"], out["acting_as"] = id.Account, id.Arn
		}
		return printJSONTo(w, out)
	}
	fmt.Fprintf(w, "Nothing in AWS has changed yet.\n\n%s\n", awsPlan(e, renewal, id))
	fmt.Fprintf(w, "To read the template, run '%s'.\n\n", template)
	fmt.Fprintf(w, "After the user approves the account and policy, deploy and finish with:\n\n  %s\n\n", deploy)
	if id == nil {
		fmt.Fprintf(w, "ADMIN is an AWS CLI profile that can manage CloudFormation, IAM, and Roles\nAnywhere, not '%s'. ACCOUNT is its AWS account id.\n\n", awsProfile(e.Name))
	}
	fmt.Fprintf(w, "Or run the aws commands yourself:\n\n  %s\n", strings.Join(manual, "\n  "))
	return nil
}
