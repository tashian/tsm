package awsra

import (
	"strings"
	"testing"
)

const proc = "/bin/tsm aws credentials"

func TestMakeDefault(t *testing.T) {
	tsm := "[profile tsm]\nregion = us-west-2\ncredential_process = " + proc + "\n"
	for name, c := range map[string]struct {
		in, want string
		moved    bool
	}{
		"no file": {"", "[default]\nregion = us-west-2\ncredential_process = " + proc + "\n", false},
		"aws login": {
			"# mine\n[default]\nlogin_session = arn:x\nregion = eu-west-1\noutput = json\n" + tsm,
			"# mine\n[profile admin]\nlogin_session = arn:x\nregion = eu-west-1\noutput = json\n" + tsm +
				"\n[default]\nregion = eu-west-1\noutput = json\ncredential_process = " + proc + "\n", true},
		"no credentials": {
			"[default]\nregion = eu-west-1\n",
			"[default]\ncredential_process = " + proc + "\nregion = eu-west-1\n", false},
		"other spelling": {
			"[ profile default ]\nrole_arn = x\n",
			"[profile admin]\nrole_arn = x\n\n[default]\nregion = us-west-2\ncredential_process = " + proc + "\n", true},
	} {
		got, moved, err := MakeDefault(c.in, "", proc, "us-west-2", "admin")
		if err != nil || got != c.want || moved != c.moved {
			t.Errorf("%s: moved = %v, err = %v, got:\n%s", name, moved, err, got)
		}
	}
}

func TestDescribeDefault(t *testing.T) {
	got := DescribeDefault("[profile a]\nregion = no\n[default]\n# note\nlogin_session = arn:x\naws_secret_access_key = SECRET\n\n[profile b]\nregion = no\n")
	if want := "login_session = arn:x\naws_secret_access_key = (hidden)"; got != want {
		t.Errorf("got %q", got)
	}
	if got := DescribeDefault("[profile a]\nregion = x\n"); got != "" {
		t.Errorf("no default: got %q", got)
	}
}

func TestMakeDefault_Refuses(t *testing.T) {
	login := "[default]\nlogin_session = x\n"
	for name, c := range map[string]struct{ config, creds, keepAs, want string }{
		"name in use":       {login + "[profile admin]\nregion = x\n", "", "admin", "--keep-as"},
		"name in secrets":   {login, "[admin]\naws_access_key_id = x\n", "admin", "--keep-as"},
		"static keys":       {login, "[default]\naws_access_key_id = x\n", "admin", "credentials file"},
		"source_profile":    {login + "[profile x]\nsource_profile = default\n", "", "admin", "source_profile"},
		"two defaults":      {login + "[profile default]\n", "", "admin", "more than one"},
		"bad name":          {login, "", "a]\n[b", "invalid"},
		"default as a name": {login, "", "default", "invalid"},
	} {
		_, _, err := MakeDefault(c.config, c.creds, proc, "us-west-2", c.keepAs)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
