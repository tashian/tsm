package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"time"

	"tsm/internal/awsra"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"
)

// awsCLI runs the user's aws command and returns its stdout. tsm uses the
// aws CLI, so it never handles the admin credentials.
type awsCLI func(args ...string) ([]byte, error)

type awsDeployOptions struct {
	Name         string
	AdminProfile string
	Account      string // the user's approval, given as a flag
	WriteConfig  bool
	Interactive  bool
	AWS          awsCLI
	Confirm      func(title, description string, preset bool) (bool, error)
	PickProfile  func(profiles []string) (string, error)
	Run          func(title string, action func() error) error // shows progress
	Wait         func(title string, d time.Duration) error
	LoginDir     func() string
	Stdout       io.Writer // the result
	Progress     io.Writer // the plan and progress: stderr in JSON mode
}

// errDeployDeclined means that the user answered No. AWS is unchanged.
var errDeployDeclined = errors.New("not deployed; AWS is unchanged")

var accountPattern = regexp.MustCompile(`^[0-9]{12}$`)

func newAWSDeployCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Deploy a new or renewed enrollment to AWS, and start to use it",
		Long: `Runs the aws CLI to deploy the template from 'tsm aws enroll', then links the
stack to this Mac. In a terminal, it shows the plan and asks first. If the AWS
config file has the profile, it then tests the profile, which needs Touch ID.

Without a terminal, --admin-profile and --account are necessary. --account is
the AWS account that the user approved. The command stops if the admin profile
is for a different account.

You can run this command again after a failure.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _ := cmd.Flags().GetString("name")
			opts := defaultAWSDeployOptions(name)
			opts.AdminProfile, _ = cmd.Flags().GetString("admin-profile")
			opts.Account, _ = cmd.Flags().GetString("account")
			opts.WriteConfig, _ = cmd.Flags().GetBool("write-config")
			return runAWSDeploy(awsStore(), opts)
		},
	}
	cmd.Flags().String("admin-profile", "", "AWS CLI profile that can manage CloudFormation, IAM, and Roles Anywhere")
	cmd.Flags().String("account", "", "approve the deployment to this AWS account id, with no prompt")
	cmd.Flags().Bool("write-config", false, "add the tsm profile to the AWS config file, with no prompt")
	return cmd
}

func defaultAWSDeployOptions(name string) awsDeployOptions {
	opts := awsDeployOptions{
		Name:        name,
		Interactive: isTTY(int(os.Stdin.Fd())) && isTTY(int(os.Stdout.Fd())) && !jsonOutput(),
		AWS:         execAWS,
		Confirm:     confirmForm,
		PickProfile: pickProfileForm,
		LoginDir:    awsLoginDir,
		Stdout:      os.Stdout,
		Progress:    os.Stdout,
	}
	if jsonOutput() {
		opts.Progress = os.Stderr
	}
	if opts.Interactive && os.Getenv("TERM") != "dumb" {
		opts.Run, opts.Wait = terminalStatus.Run, terminalStatus.Wait
	} else {
		opts.Run, opts.Wait = plainStatus(opts.Progress, time.Sleep)
	}
	return opts
}

// plainStatus shows progress as lines of text, for agents and log files.
func plainStatus(w io.Writer, sleep func(time.Duration)) (func(string, func() error) error, func(string, time.Duration) error) {
	return func(title string, action func() error) error {
			fmt.Fprintln(w, title)
			return action()
		}, func(title string, d time.Duration) error {
			fmt.Fprintf(w, "%s (%s)\n", title, seconds(d))
			sleep(d)
			return nil
		}
}

func execAWS(args ...string) ([]byte, error) {
	cmd := exec.Command("aws", args...)
	cmd.Env = append(os.Environ(), "AWS_PAGER=", "AWS_CLI_AUTO_PROMPT=off")
	cmd.Stdin = os.Stdin // the profile can ask for an MFA code
	// Ctrl-C stops aws. tsm must live on to delete the temporary template.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, terminalStatus.stderr()
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("the aws CLI is not installed or not in PATH")
		}
		return nil, fmt.Errorf("'aws %s' failed: %w", strings.Join(args[:min(2, len(args))], " "), err)
	}
	return out.Bytes(), nil
}

func confirmForm(title, description string, preset bool) (bool, error) {
	answer := preset
	err := huh.NewForm(huh.NewGroup(
		huh.NewConfirm().Title(title).Description(description).Value(&answer))).Run()
	return answer, err
}

func pickProfileForm(profiles []string) (string, error) {
	var profile string
	err := huh.NewForm(huh.NewGroup(huh.NewSelect[string]().
		Title("Setup requires an AWS admin profile.").
		Description("Which profile can manage CloudFormation, IAM, and Roles Anywhere?").
		Options(huh.NewOptions(profiles...)...).Value(&profile))).Run()
	return profile, err
}

type awsIdentity struct{ Account, Arn string }

// adminIdentity finds who the admin profile is, and refuses one that cannot
// be right for this enrollment. current is nil for a first enrollment.
func adminIdentity(aws awsCLI, profile, name string, current *awsra.Enrollment) (*awsIdentity, error) {
	if profile == awsProfile(name) {
		return nil, fmt.Errorf("'%s' is the profile that this enrollment is for. Use a different AWS login", profile)
	}
	data, err := aws("sts", "get-caller-identity", "--profile", profile, "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("cannot use AWS profile '%s'. Sign in to it, then try again: %w", profile, err)
	}
	var id awsIdentity
	if json.Unmarshal(data, &id) != nil || !accountPattern.MatchString(id.Account) {
		return nil, errors.New("cannot read the AWS account from 'aws sts get-caller-identity'")
	}
	if current != nil {
		account := strings.Split(current.RoleARN, ":")[4]
		if id.Account != account {
			return nil, fmt.Errorf("enrollment '%s' is in account %s, but profile '%s' is for %s", name, account, profile, id.Account)
		}
		role := current.RoleARN[strings.LastIndex(current.RoleARN, "/")+1:]
		if strings.Contains(id.Arn, ":assumed-role/"+role+"/") {
			return nil, fmt.Errorf("profile '%s' uses this enrollment's own role. Use a different AWS login", profile)
		}
	}
	return &id, nil
}

// currentAWS returns the enrollment in use, or nil if there is none.
func currentAWS(store awsra.Store, name string) (*awsra.Enrollment, error) {
	e, err := store.Load(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return e, err
}

func runAWSDeploy(store awsra.Store, opts awsDeployOptions) error {
	e, err := loadPendingAWS(store, opts.Name)
	if err != nil {
		return err
	}
	current, err := currentAWS(store, opts.Name)
	if err != nil {
		return err
	}
	if opts.Account != "" && !accountPattern.MatchString(opts.Account) {
		return errors.New("--account must be a 12-digit AWS account id")
	}
	if opts.AdminProfile == "" {
		if !opts.Interactive {
			return errors.New("--admin-profile is necessary without a terminal")
		}
		if opts.AdminProfile, err = chooseAdminProfile(store, opts); err != nil {
			return err
		}
	}
	id, err := adminIdentity(opts.AWS, opts.AdminProfile, e.Name, current)
	if err != nil {
		return err
	}
	if opts.Account != "" && opts.Account != id.Account {
		return fmt.Errorf("the approved account is %s, but profile '%s' is for %s. AWS is unchanged", opts.Account, opts.AdminProfile, id.Account)
	}

	templatePath, removeTemplate, err := writeTempTemplate(e)
	if err != nil {
		return err
	}
	defer removeTemplate()
	deploy := awsDeployArgs(e, opts.AdminProfile, templatePath)
	fmt.Fprint(opts.Progress, awsPlan(e, current != nil, id))
	fmt.Fprintf(opts.Progress, "  Template: %s (temporary)\n", templatePath)
	fmt.Fprintf(opts.Progress, "  Command:  aws %s\n\n", shellJoin(deploy))

	if opts.Account == "" {
		if !opts.Interactive {
			return fmt.Errorf("without a terminal, the user must approve the account first. Then run:\n  %s",
				approvedDeployCommand(e.Name, opts.AdminProfile, id.Account))
		}
		ok, err := opts.Confirm(fmt.Sprintf("Deploy to AWS account %s now?", id.Account), "", false)
		if err != nil {
			return err
		}
		if !ok {
			return errDeployDeclined
		}
	}

	err = opts.Run("Deploying to AWS. This usually takes 1 or 2 minutes.", func() error {
		_, err := opts.AWS(deploy...)
		return err
	})
	if err != nil {
		hint := fmt.Sprintf("To try again, run '%s'.", awsCommand("deploy", e.Name))
		if current == nil {
			hint += fmt.Sprintf("\nIf the stack is in ROLLBACK_COMPLETE state, delete it first:\n  aws cloudformation delete-stack --profile %s --region %s --stack-name %s",
				shellQuote(opts.AdminProfile), e.Region, e.CommonName)
		}
		return fmt.Errorf("%w\n%s", err, hint)
	}
	var outputs []byte
	err = opts.Run("Reading the new role and profile", func() (err error) {
		outputs, err = opts.AWS("cloudformation", "describe-stacks", "--profile", opts.AdminProfile, "--region", e.Region,
			"--stack-name", e.CommonName, "--query", "Stacks[0].Outputs", "--output", "json")
		return err
	})
	if err != nil {
		return fmt.Errorf("%w\nThe stack is deployed. To finish, run '%s' again", err, awsCommand("deploy", e.Name))
	}
	if err := e.Link(outputs); err != nil {
		return err
	}
	if err := store.Promote(e); err != nil {
		return err
	}
	configured, err := configureAWSProfile(e, opts)
	if err != nil {
		// The enrollment works. Only the config file needs attention.
		fmt.Fprintf(opts.Progress, "Cannot update the AWS config file: %v\n", err)
	}
	result := awsReady{Configured: configured}
	if configured {
		if err := verifyAWS(e, opts); err != nil {
			return err
		}
		result.Verified = true
		if result.Default, err = offerAWSDefault(e, opts); err != nil {
			fmt.Fprintf(opts.Progress, "Default AWS profile not changed: %v\n\n", err)
		}
		if result.LoginFiles, err = offerAWSLogout(opts); err != nil {
			fmt.Fprintf(opts.Progress, "Not signed out of 'aws login': %v\n", err)
		}
	}
	return printAWSReady(opts.Stdout, e, result)
}

// chooseAdminProfile asks only if there is a choice. The plan shows the
// account and identity before the user approves anything.
func chooseAdminProfile(store awsra.Store, opts awsDeployOptions) (string, error) {
	profiles, err := listAWSProfiles(opts.AWS)
	if err != nil {
		return "", err
	}
	// tsm's own profiles cannot deploy: that is what they need this login for.
	own := []string{awsProfile(opts.Name)}
	enrollments, err := store.List()
	if err != nil {
		return "", err
	}
	for _, e := range enrollments {
		own = append(own, awsProfile(e.Name))
	}
	if slices.Contains(profiles, "default") && defaultEnrollment(opts.AWS) != "" {
		own = append(own, "default")
	}
	profiles = slices.DeleteFunc(profiles, func(p string) bool { return slices.Contains(own, p) })
	if len(profiles) == 0 {
		return "", errors.New("the aws CLI has no profile to deploy with. Sign in to AWS first, for example with 'aws login'")
	}
	if len(profiles) == 1 {
		fmt.Fprintf(opts.Progress, "Using AWS profile '%s' to deploy. To use a different one, give --admin-profile.\n\n", profiles[0])
		return profiles[0], nil
	}
	return opts.PickProfile(profiles)
}

func listAWSProfiles(aws awsCLI) ([]string, error) {
	out, err := aws("configure", "list-profiles")
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

func awsDeployArgs(e *awsra.Enrollment, profile, templatePath string) []string {
	return []string{"cloudformation", "deploy", "--profile", profile, "--region", e.Region,
		"--stack-name", e.CommonName, "--capabilities", "CAPABILITY_IAM",
		"--no-fail-on-empty-changeset", "--template-file", templatePath}
}

func approvedDeployCommand(name, profile, account string) string {
	return awsCommand("deploy", name) + " --admin-profile " + shellQuote(profile) + " --account " + account + " --write-config"
}

func awsPlan(e *awsra.Enrollment, renewal bool, id *awsIdentity) string {
	var b strings.Builder
	if renewal {
		fmt.Fprintf(&b, "Update stack %s: replace the certificate in its trust anchor,\nand apply the settings below.\n\n", e.CommonName)
	} else {
		fmt.Fprintf(&b, "Create stack %s: a trust anchor, an IAM role that only\nthis Mac can use, and a Roles Anywhere profile.\n\n", e.CommonName)
	}
	if id != nil {
		fmt.Fprintf(&b, "  Account:  %s\n  Acting as %s\n", id.Account, id.Arn)
	}
	fmt.Fprintf(&b, "  Region:   %s\n  Policy:   %s\n  Sessions: %s\n",
		e.Region, e.PolicyARN, sessionLength(e))
	return b.String()
}

func sessionLength(e *awsra.Enrollment) string {
	return strings.TrimSuffix(strings.TrimSuffix((time.Duration(e.DurationSeconds)*time.Second).String(), "0s"), "0m")
}

// configureAWSProfile adds the profile to the AWS config file if the user
// agrees. It reports whether the profile is ready. It never changes a profile
// that exists.
func configureAWSProfile(e *awsra.Enrollment, opts awsDeployOptions) (bool, error) {
	profile, want := awsProfile(e.Name), credentialProcess(e.Name)
	profiles, err := listAWSProfiles(opts.AWS)
	if err != nil {
		return false, err
	}
	if slices.Contains(profiles, profile) {
		// 'configure get' fails if the setting is absent.
		got, err := opts.AWS("configure", "get", "credential_process", "--profile", profile)
		return err == nil && strings.TrimSpace(string(got)) == want, nil
	}
	if !opts.WriteConfig {
		if !opts.Interactive {
			return false, nil
		}
		ok, err := opts.Confirm(fmt.Sprintf("Add profile '%s' to your AWS config file?", profile), "credential_process = "+want, true)
		if err != nil || !ok {
			return false, err
		}
	}
	for _, kv := range [][2]string{{"region", e.Region}, {"credential_process", want}} {
		if _, err := opts.AWS("configure", "set", kv[0], kv[1], "--profile", profile); err != nil {
			return false, err
		}
	}
	return true, nil
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}
