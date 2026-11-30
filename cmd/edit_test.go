package cmd

import (
	"testing"
)

func editMock() *mockCaller {
	return &mockCaller{
		onCall: func(method string, params map[string]any) (any, error) {
			if method == "vault.list" {
				return []map[string]any{
					{"name": "gh-pat", "display_name": "GitHub PAT", "description": "", "confirm": false, "tags": []string{}},
				}, nil
			}
			return nil, nil
		},
	}
}

func runEditWith(t *testing.T, args ...string) *mockCaller {
	t.Helper()
	cmd := newEditCmd()
	if err := cmd.ParseFlags(append(args, "--no-input")); err != nil {
		t.Fatal(err)
	}
	m := editMock()
	if err := runEdit(cmd, m, "gh-pat"); err != nil {
		t.Fatal(err)
	}
	return m
}

func editCall(m *mockCaller) map[string]any {
	for _, c := range m.calls {
		if c.Method == "vault.edit" {
			return c.Params
		}
	}
	return nil
}

// A single flag is one change; it must reach the daemon.
func TestEdit_SingleFlagSendsEdit(t *testing.T) {
	cases := map[string]struct {
		args  []string
		key   string
		value any
	}{
		"display-name": {[]string{"--display-name", "New name"}, "display_name", "New name"},
		"description":  {[]string{"--description", "desc"}, "description", "desc"},
		"confirm":      {[]string{"--confirm"}, "confirm", true},
		"no-confirm":   {[]string{"--no-confirm"}, "confirm", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			params := editCall(runEditWith(t, tc.args...))
			if params == nil {
				t.Fatal("vault.edit was not called")
			}
			if params[tc.key] != tc.value {
				t.Errorf("%s = %v, want %v", tc.key, params[tc.key], tc.value)
			}
		})
	}
}

func TestEdit_EmptyDisplayNameClears(t *testing.T) {
	params := editCall(runEditWith(t, "--display-name="))
	if params == nil || params["display_name"] != "" {
		t.Errorf("expected display_name cleared, got %v", params)
	}
}

func TestEdit_NoFlagsSendsNothing(t *testing.T) {
	if params := editCall(runEditWith(t)); params != nil {
		t.Errorf("expected no vault.edit call, got %v", params)
	}
}

func TestEdit_TwoFlagsSendBoth(t *testing.T) {
	params := editCall(runEditWith(t, "--display-name", "X", "--description", "Y"))
	if params == nil || params["display_name"] != "X" || params["description"] != "Y" {
		t.Errorf("got %v", params)
	}
}
