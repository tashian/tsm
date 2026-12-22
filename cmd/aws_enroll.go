package cmd

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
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
	Stdout   io.Writer
}

func newAWSEnrollCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "enroll",
		Short: "Create or renew this Mac's AWS key and certificate",
		Long: `Creates a key in the Secure Enclave and a certificate for it, and writes a
CloudFormation template. This command changes nothing in AWS. It prints the
commands that deploy the template and finish the setup.

To renew, run it again with no flags. The region, policy, and other settings
stay the same, and the current certificate works until 'tsm aws link'.

Examples:
  tsm aws enroll --region us-west-2 --policy ReadOnlyAccess
  tsm aws enroll`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := awsEnrollOptions{Now: time.Now(), Stdout: os.Stdout}
			opts.Name, _ = cmd.Flags().GetString("name")
			opts.Region, _ = cmd.Flags().GetString("region")
			opts.Policy, _ = cmd.Flags().GetString("policy")
			opts.Duration, _ = cmd.Flags().GetDuration("duration")
			opts.Days, _ = cmd.Flags().GetInt("days")
			return withClient(func(c client.Caller) error {
				return runAWSEnroll(c, awsStore(), opts)
			})
		},
	}
	cmd.Flags().String("region", "", "AWS region, for example us-west-2")
	cmd.Flags().String("policy", "", "AWS managed policy name or policy ARN: what a session can do")
	cmd.Flags().Duration("duration", 0, "session length, 15m to 12h (default 12h)")
	cmd.Flags().Int("days", 0, "certificate lifetime in days (default 730)")
	return cmd
}

func runAWSEnroll(c client.Caller, store awsra.Store, opts awsEnrollOptions) error {
	e, renewal, err := newAWSEnrollment(store, opts)
	if err != nil {
		return err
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
	e.KeyBlob, e.Certificate = key.KeyBlob, leaf
	template, err := awsra.Template(e, ca)
	if err != nil {
		return err
	}
	if err := store.SavePending(e, template); err != nil {
		return err
	}
	return printAWSEnroll(opts.Stdout, e, store.TemplatePath(e.Name), renewal)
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
		if opts.Region == "" || opts.Policy == "" {
			return nil, false, errors.New("a new enrollment needs --region and --policy, for example:\n" +
				"  tsm aws enroll --region us-west-2 --policy ReadOnlyAccess")
		}
		id := make([]byte, 4)
		if _, err := rand.Read(id); err != nil {
			return nil, false, err
		}
		// The random part keeps two Macs in one account apart.
		e = &awsra.Enrollment{
			Name: opts.Name, CommonName: "tsm-" + opts.Name + "-" + hex.EncodeToString(id),
			DurationSeconds: 43200, Days: 730,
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

func printAWSEnroll(w io.Writer, e *awsra.Enrollment, templatePath string, renewal bool) error {
	deploy := fmt.Sprintf("aws cloudformation deploy --profile ADMIN --region %s --stack-name %s --capabilities CAPABILITY_IAM --template-file %s",
		e.Region, e.CommonName, shellPath(templatePath))
	link := fmt.Sprintf("aws cloudformation describe-stacks --profile ADMIN --region %s --stack-name %s --query 'Stacks[0].Outputs' --output json | %s",
		e.Region, e.CommonName, awsCommand("link", e.Name))

	if jsonOutput() {
		return printJSONTo(w, map[string]any{
			"name": e.Name, "renewal": renewal, "stack_name": e.CommonName, "region": e.Region,
			"policy_arn": e.PolicyARN, "template": templatePath,
			"deploy_command": deploy, "link_command": link,
		})
	}
	if renewal {
		fmt.Fprintf(w, "New certificate for AWS enrollment '%s'. The current one stays in use until step 2.\n", e.Name)
	} else {
		fmt.Fprintf(w, "Certificate created for AWS enrollment '%s'. Nothing in AWS has changed yet.\n", e.Name)
	}
	fmt.Fprintf(w, "Sessions: %s, with policy %s\n\n", time.Duration(e.DurationSeconds)*time.Second, e.PolicyARN)
	fmt.Fprintf(w, "ADMIN is an AWS CLI profile that can manage CloudFormation, IAM, and Roles Anywhere.\nDo not use the '%s' profile.\n\n", awsProfile(e.Name))
	fmt.Fprintf(w, "1. Read the template, then deploy it:\n\n   %s\n\n", deploy)
	fmt.Fprintf(w, "2. Finish on this Mac:\n\n   %s\n", link)
	return nil
}
