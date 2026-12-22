package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tsm/internal/awsra"
)

// fakeAWS imitates the aws CLI for one account.
type fakeAWS struct {
	t              *testing.T
	account        string
	arn            string
	profiles       string
	failDeploy     bool
	template       []byte
	calls          []string
	path           string // of the template file
	loginDir       string // "" if aws login has no sessions
	failTest       bool
	defaultProcess string
}

func newFakeAWS(t *testing.T) *fakeAWS {
	return &fakeAWS{t: t, account: "123456789012", arn: "arn:aws:iam::123456789012:user/admin", profiles: "default\nadmin\n"}
}

func (f *fakeAWS) run(args ...string) ([]byte, error) {
	line := strings.Join(args, " ")
	f.calls = append(f.calls, line)
	switch args[0] + " " + args[1] {
	case "logout --all":
		f.loginDir = ""
		return []byte("Removed 1 cached login credential."), nil
	case "sts get-caller-identity":
		if args[3] == "tsm" {
			if f.failTest {
				return nil, errors.New("access denied")
			}
			return json.Marshal(map[string]string{"Account": f.account, "Arn": "arn:aws:sts::" + f.account + ":assumed-role/dev/ab"})
		}
		return json.Marshal(map[string]string{"Account": f.account, "Arn": f.arn})
	case "configure list-profiles":
		return []byte(f.profiles), nil
	case "configure get":
		if args[4] == "default" && f.defaultProcess != "" {
			return []byte(f.defaultProcess + "\n"), nil
		}
		return nil, errors.New("not set")
	case "configure set":
		return nil, nil
	case "cloudformation deploy":
		f.path = args[len(args)-1]
		if _, err := os.Stat(f.path); err != nil {
			f.t.Error(err)
		}
		if f.failDeploy {
			return nil, errors.New("deploy failed")
		}
		data, err := os.ReadFile(f.path)
		f.template = data
		return nil, err
	case "cloudformation describe-stacks":
		var tpl struct {
			Outputs map[string]struct{ Value any }
		}
		if err := json.Unmarshal(f.template, &tpl); err != nil {
			return nil, err
		}
		arn := "arn:aws:rolesanywhere:us-west-2:" + f.account + ":"
		return json.Marshal([]map[string]any{
			{"OutputKey": "TrustAnchorArn", "OutputValue": arn + "trust-anchor/0a"},
			{"OutputKey": "ProfileArn", "OutputValue": arn + "profile/0b"},
			{"OutputKey": "RoleArn", "OutputValue": "arn:aws:iam::" + f.account + ":role/dev"},
			{"OutputKey": "CertificateSHA256", "OutputValue": tpl.Outputs["CertificateSHA256"].Value},
		})
	}
	f.t.Fatalf("unexpected aws command: %s", line)
	return nil, nil
}

func (f *fakeAWS) count(prefix string) (n int) {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeAWS) options(out *bytes.Buffer) awsDeployOptions {
	run, wait := plainStatus(out, func(time.Duration) {})
	return awsDeployOptions{Name: "default", AdminProfile: "admin", AWS: f.run, Stdout: out, Progress: out,
		Run: run, Wait: wait, LoginDir: func() string { return f.loginDir },
		Confirm:     func(string, string, bool) (bool, error) { f.t.Fatal("unexpected prompt"); return false, nil },
		PickProfile: func([]string) (string, error) { f.t.Fatal("unexpected prompt"); return "", nil }}
}

func pendingAWS(t *testing.T) awsra.Store {
	// No test may read or change the real AWS files.
	dir := t.TempDir()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	s := awsra.Store{Dir: t.TempDir()}
	enrollAWS(t, awsDaemon(t), s, firstEnroll)
	return s
}

func TestAWSDeploy_NonInteractiveNeedsApprovedAccount(t *testing.T) {
	s, f := pendingAWS(t), newFakeAWS(t)
	var out bytes.Buffer
	opts := f.options(&out)

	err := runAWSDeploy(s, opts)
	if err == nil || !strings.Contains(err.Error(), "tsm aws deploy --admin-profile admin --account 123456789012") {
		t.Errorf("no account: err = %v", err)
	}
	opts.Account = "999999999999"
	if err := runAWSDeploy(s, opts); err == nil || !strings.Contains(err.Error(), "AWS is unchanged") {
		t.Errorf("wrong account: err = %v", err)
	}
	if f.count("cloudformation") != 0 {
		t.Fatalf("AWS changed without approval: %v", f.calls)
	}

	opts.Account, opts.WriteConfig = f.account, true
	if err := runAWSDeploy(s, opts); err != nil {
		t.Fatal(err)
	}
	if e, err := s.Load("default"); err != nil || e.RoleARN == "" {
		t.Errorf("not linked: %v", err)
	}
	if f.count("configure set") != 2 {
		t.Errorf("profile not written: %v", f.calls)
	}
}

func TestAWSDeploy_NeverChangesAnExistingProfile(t *testing.T) {
	s, f := pendingAWS(t), newFakeAWS(t)
	f.profiles += "tsm\n"
	var out bytes.Buffer
	opts := f.options(&out)
	opts.Account, opts.WriteConfig = f.account, true
	if err := runAWSDeploy(s, opts); err != nil {
		t.Fatal(err)
	}
	if f.count("configure set") != 0 || !strings.Contains(out.String(), "[profile tsm]") {
		t.Errorf("calls = %v\n%s", f.calls, out.String())
	}
}

func TestAWSDeploy_FailureKeepsPendingForRetry(t *testing.T) {
	s, f := pendingAWS(t), newFakeAWS(t)
	before, _ := s.LoadPending("default")
	var out bytes.Buffer
	opts := f.options(&out)
	opts.Account, f.failDeploy = f.account, true
	if err := runAWSDeploy(s, opts); err == nil || !strings.Contains(err.Error(), "'tsm aws deploy'") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(f.path)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("temporary directory remains after a failure: %v", err)
	}
	f.failDeploy = false
	if err := runAWSDeploy(s, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(f.path)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("temporary directory remains: %v", err)
	}
	if e, _ := s.Load("default"); e.KeyBlob != before.KeyBlob || e.Certificate != before.Certificate {
		t.Error("retry must use the same key and certificate")
	}
}

func TestAWSDeploy_RenewalRefusesWrongLogins(t *testing.T) {
	m, s, f := awsDaemon(t), awsra.Store{Dir: t.TempDir()}, newFakeAWS(t)
	enrollAWS(t, m, s, firstEnroll)
	deployAndLink(t, s)
	enrollAWS(t, m, s, awsEnrollOptions{Now: awsNow})
	var out bytes.Buffer
	opts := f.options(&out)

	opts.AdminProfile = "tsm"
	if err := runAWSDeploy(s, opts); err == nil || len(f.calls) != 0 {
		t.Errorf("own profile: err = %v", err)
	}
	opts.AdminProfile = "alias"
	f.arn = "arn:aws:sts::123456789012:assumed-role/dev/abc"
	if err := runAWSDeploy(s, opts); err == nil || !strings.Contains(err.Error(), "own role") {
		t.Errorf("own role: err = %v", err)
	}
	f.account, f.arn = "999999999999", "arn:aws:iam::999999999999:user/admin"
	opts.Account = f.account
	if err := runAWSDeploy(s, opts); err == nil || !strings.Contains(err.Error(), "is in account 123456789012") {
		t.Errorf("other account: err = %v", err)
	}
	if f.count("cloudformation") != 0 {
		t.Errorf("deployed: %v", f.calls)
	}
}

func TestAWSEnroll_InteractiveDeploysOnlyAfterYes(t *testing.T) {
	for _, yes := range []bool{false, true} {
		s, f := awsra.Store{Dir: t.TempDir()}, newFakeAWS(t)
		t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "config"))
		t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials"))
		var out bytes.Buffer
		opts := firstEnroll
		opts.Name, opts.Deploy = "default", f.options(&out)
		opts.Deploy.Interactive, opts.Deploy.AdminProfile = true, ""
		opts.Deploy.PickProfile = func([]string) (string, error) { return "admin", nil }
		opts.Deploy.Confirm = func(title, _ string, preset bool) (bool, error) {
			if strings.HasPrefix(title, "Deploy") {
				if preset {
					t.Error("the default answer to deploy must be No")
				}
				if !strings.Contains(out.String(), "ReadOnlyAccess") || !strings.Contains(out.String(), f.arn) {
					t.Errorf("asked before showing the plan:\n%s", out.String())
				}
			}
			return yes, nil
		}
		if err := runAWSEnroll(awsDaemon(t), s, opts); err != nil {
			t.Fatal(err)
		}
		_, err := s.Load("default")
		if (f.count("cloudformation deploy") == 1) != yes || (err == nil) != yes {
			t.Errorf("yes=%v: calls = %v, err = %v", yes, f.calls, err)
		}
		if !yes && !strings.Contains(out.String(), "Nothing in AWS has changed") {
			t.Errorf("declined output:\n%s", out.String())
		}
	}
}

func TestAWSDeploy_AsksForProfileOnlyIfThereIsAChoice(t *testing.T) {
	for profiles, want := range map[string]string{
		"default\n":                  "", // no question
		"default\ntsm\ntsm-prod\n":   "", // tsm's own profiles cannot deploy
		"default\nadmin\ntsm-prod\n": "default admin",
	} {
		s, f := pendingAWS(t), newFakeAWS(t)
		// A second, linked enrollment, whose profile is tsm-prod.
		prod, err := s.LoadPending("default")
		if err != nil {
			t.Fatal(err)
		}
		prod.Name = "prod"
		if err := s.Promote(prod); err != nil {
			t.Fatal(err)
		}
		f.profiles = profiles
		var out bytes.Buffer
		opts := f.options(&out)
		opts.Interactive, opts.AdminProfile = true, ""
		asked := ""
		opts.PickProfile = func(p []string) (string, error) { asked = strings.Join(p, " "); return p[0], nil }
		opts.Confirm = func(string, string, bool) (bool, error) { return false, nil }
		if err := runAWSDeploy(s, opts); !errors.Is(err, errDeployDeclined) {
			t.Fatal(err)
		}
		if asked != want {
			t.Errorf("profiles %q: asked about %q, want %q", profiles, asked, want)
		}
		if f.count("sts get-caller-identity --profile default") != 1 {
			t.Errorf("did not use the default profile: %v", f.calls)
		}
		if want == "" && !strings.Contains(out.String(), "Using AWS profile 'default'") {
			t.Errorf("did not say which profile it uses:\n%s", out.String())
		}
	}
}

func TestAWSDeploy_TestsProfileThenOffersLogout(t *testing.T) {
	for name, c := range map[string]struct {
		interactive, failTest, loginFiles, answer bool
		wantLogout                                bool
		wantOutput                                string
	}{
		"yes":            {true, false, true, true, true, "It works."},
		"no":             {true, false, true, false, false, "run 'aws logout --all'"},
		"no login files": {true, false, false, true, false, "It works."},
		"test failed":    {true, true, true, true, false, ""},
		"agent":          {false, false, true, false, false, "run 'aws logout --all'"},
	} {
		s, f := pendingAWS(t), newFakeAWS(t)
		f.failTest = c.failTest
		if c.loginFiles {
			f.loginDir = "/x/.aws/login/cache"
		}
		var out bytes.Buffer
		opts := f.options(&out)
		opts.Account, opts.WriteConfig, opts.Interactive = f.account, true, c.interactive
		if c.interactive {
			opts.Confirm = func(title, description string, _ bool) (bool, error) {
				if strings.HasPrefix(title, "Update `aws` config") {
					return false, nil
				}
				if !strings.Contains(description, "'aws logout --all'") {
					t.Errorf("%s: unexpected question %q %q", name, title, description)
				}
				return c.answer, nil
			}
		}
		err := runAWSDeploy(s, opts)
		if (err != nil) != c.failTest {
			t.Errorf("%s: err = %v", name, err)
		}
		if c.failTest && !strings.Contains(err.Error(), "enrollment is complete") {
			t.Errorf("%s: err = %v", name, err)
		}
		if (f.count("logout") == 1) != c.wantLogout || !strings.Contains(out.String(), c.wantOutput) {
			t.Errorf("%s: calls = %v\n%s", name, f.calls, out.String())
		}
		if _, err := s.Load("default"); err != nil {
			t.Errorf("%s: enrollment not saved: %v", name, err)
		}
	}
}

func TestAWSDefault(t *testing.T) {
	const login = "[default]\nlogin_session = x\nregion = us-west-2\n"
	for _, yes := range []bool{false, true} {
		s, f := pendingAWS(t), newFakeAWS(t)
		path := os.Getenv("AWS_CONFIG_FILE")
		if err := os.WriteFile(path, []byte(login), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		opts := f.options(&out)
		opts.Account, opts.AdminProfile, opts.WriteConfig, opts.Interactive = f.account, "default", true, true
		opts.Confirm = func(title, description string, _ bool) (bool, error) {
			if title != "Update `aws` config to use tsm by default?" || description != "Your current default will be kept as an `admin` profile." {
				t.Errorf("question %q %q", title, description)
			}
			if !strings.Contains(out.String(), "  login_session = x\n") {
				t.Errorf("asked before showing the current default:\n%s", out.String())
			}
			return yes, nil
		}
		if err := runAWSDeploy(s, opts); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(path)
		backups, _ := filepath.Glob(path + ".before-tsm-*")
		if !yes {
			if string(data) != login || len(backups) != 0 {
				t.Errorf("changed after No:\n%s", data)
			}
			continue
		}
		if !strings.HasPrefix(string(data), "[profile admin]\nlogin_session = x\n") || !strings.Contains(string(data), "[default]\n") {
			t.Errorf("config:\n%s", data)
		}
		if len(backups) != 1 {
			t.Fatalf("backups = %v", backups)
		}
		if b, _ := os.ReadFile(backups[0]); string(b) != login {
			t.Errorf("backup:\n%s", b)
		}
	}
}

func TestAWSDeploy_DefaultThatUsesTSMCannotDeploy(t *testing.T) {
	s, f := pendingAWS(t), newFakeAWS(t)
	f.defaultProcess = "/usr/local/bin/tsm aws credentials --name prod"
	var out bytes.Buffer
	opts := f.options(&out)
	opts.AdminProfile, opts.Interactive = "", true
	opts.Confirm = func(string, string, bool) (bool, error) { return false, nil }
	if err := runAWSDeploy(s, opts); !errors.Is(err, errDeployDeclined) {
		t.Fatal(err)
	}
	if f.count("sts get-caller-identity --profile admin") != 1 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestAWSLoginDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AWS_LOGIN_CACHE_DIRECTORY", dir)
	if got := awsLoginDir(); got != "" {
		t.Errorf("empty directory: got %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, strings.Repeat("a1", 32)+".json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := awsLoginDir(); got != dir {
		t.Errorf("got %q", got)
	}
}

func TestAWSEnroll_AgentPlanNamesAccountAndCommand(t *testing.T) {
	jsonFlag = true
	t.Cleanup(func() { jsonFlag = false })
	s, f := awsra.Store{Dir: t.TempDir()}, newFakeAWS(t)
	var out bytes.Buffer
	opts := firstEnroll
	opts.Name, opts.Deploy = "default", f.options(&out)
	if err := runAWSEnroll(awsDaemon(t), s, opts); err != nil {
		t.Fatal(err)
	}
	var plan map[string]any
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if plan["account"] != f.account || plan["acting_as"] != f.arn ||
		plan["deploy_command"] != "tsm aws deploy --admin-profile admin --account 123456789012 --write-config" {
		t.Errorf("plan = %v", plan)
	}
	if f.count("cloudformation") != 0 {
		t.Error("enroll must not deploy without a terminal")
	}
}
