package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tsm/internal/awsra"
)

// awsPropagation is how long to wait before the first session. AWS can refuse
// a role or certificate that is only a few seconds old, and each try costs
// the user a Touch ID activation.
const awsPropagation = 10 * time.Second

// verifyAWS starts a session through the new profile, as the user will.
func verifyAWS(e *awsra.Enrollment, opts awsDeployOptions) error {
	args := []string{"sts", "get-caller-identity", "--profile", awsProfile(e.Name)}
	command := "aws " + strings.Join(args, " ")
	err := opts.Wait("Waiting for AWS to activate the role. Touch ID is next.", awsPropagation)
	var out []byte
	if err == nil {
		err = opts.Run("Testing the new profile. Approve the Touch ID prompt.", func() (err error) {
			out, err = opts.AWS(append(args, "--output", "json")...)
			return err
		})
	}
	if err == nil {
		fmt.Fprintf(opts.Progress, "\n$ %s\n%s", command, out)
		var id awsIdentity
		role := e.RoleARN[strings.LastIndex(e.RoleARN, "/")+1:]
		if json.Unmarshal(out, &id) != nil || id.Account != strings.Split(e.RoleARN, ":")[4] ||
			!strings.Contains(id.Arn, ":assumed-role/"+role+"/") {
			err = errors.New("the profile does not use the new role")
		}
	}
	if err != nil {
		return fmt.Errorf("the enrollment is complete, but its test failed: %w\nDo not enroll again. Wait one minute, then run:\n  %s", err, command)
	}
	fmt.Fprint(opts.Progress, "\nIt works.\n\n")
	return nil
}

// offerAWSDefault offers to make this enrollment the default profile, and
// shows that it works. It asks only in a terminal, and not if the default
// profile already uses an enrollment.
func offerAWSDefault(e *awsra.Enrollment, opts awsDeployOptions) (bool, error) {
	if current := defaultEnrollment(opts.AWS); current != "" || !opts.Interactive {
		return current == e.Name, nil
	}
	keepAs := "old-default"
	if opts.AdminProfile == "default" {
		keepAs = "admin"
	}
	done, err := makeAWSDefault(e, opts, keepAs)
	if err != nil || !done {
		return false, err
	}
	// This uses the session from verifyAWS, so it needs no Touch ID.
	fmt.Fprint(opts.Progress, "\n$ aws sts get-caller-identity\n")
	out, err := opts.AWS("sts", "get-caller-identity", "--profile", "default", "--output", "json")
	fmt.Fprintln(opts.Progress, string(out))
	return true, err
}

var awsLoginFile = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

// awsLoginDir returns the directory where 'aws login' keeps sessions in
// plaintext, or "" if it has none.
func awsLoginDir() string {
	dir := os.Getenv("AWS_LOGIN_CACHE_DIRECTORY")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".aws", "login", "cache")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if awsLoginFile.MatchString(entry.Name()) {
			return dir
		}
	}
	return ""
}

const awsLogoutCommand = "aws logout --all"

// offerAWSLogout offers to delete the sessions of 'aws login'. It asks only in
// a terminal: a logout can stop other work that uses those profiles. It
// reports whether plaintext sessions remain.
func offerAWSLogout(opts awsDeployOptions) (remain bool, err error) {
	dir := opts.LoginDir()
	if dir == "" {
		return false, nil
	}
	if !opts.Interactive {
		return true, nil
	}
	ok, err := opts.Confirm("Sign out of 'aws login' now?",
		"It keeps your AWS sessions in plaintext files in "+dir+".\n"+
			"This runs '"+awsLogoutCommand+"'. All profiles that use 'aws login' stop working\n"+
			"until you sign in again. You need to do that to renew this enrollment.", true)
	if err != nil || !ok {
		return true, err
	}
	out, err := opts.AWS("logout", "--all")
	if err != nil {
		return true, err
	}
	fmt.Fprintln(opts.Progress, string(out))
	return false, nil
}
