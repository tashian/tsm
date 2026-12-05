package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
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

// runEditValue runs edit with stdin replaced by the given text. It does not
// add --no-input: a value source must be enough to skip the TUI.
func runEditValue(t *testing.T, stdin string, args ...string) (*mockCaller, error) {
	t.Helper()
	cmd := newEditCmd()
	cmd.SetIn(strings.NewReader(stdin))
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	m := editMock()
	return m, runEdit(cmd, m, "gh-pat")
}

func writeValueFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "value")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEdit_FromFileSendsOnlyValue(t *testing.T) {
	m, err := runEditValue(t, "", "--from-file", writeValueFile(t, "new-value\n"))
	if err != nil {
		t.Fatal(err)
	}
	params := editCall(m)
	if params == nil {
		t.Fatal("vault.edit was not called")
	}
	if params["value"] != "new-value" {
		t.Errorf("value = %q, want trailing newline trimmed", params["value"])
	}
	// A value-only edit must not touch the other fields.
	if len(params) != 2 {
		t.Errorf("expected only name and value, got %v", params)
	}
}

func TestEdit_FromFileKeepsInnerNewlinesAndLargeValues(t *testing.T) {
	want := "-----BEGIN KEY-----\n" + strings.Repeat("A", 200_000) + "\n-----END KEY-----"
	m, err := runEditValue(t, "", "--from-file", writeValueFile(t, want+"\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := editCall(m)["value"]; got != want {
		t.Errorf("value changed in transit (len %d, want %d)", len(got.(string)), len(want))
	}
}

func TestEdit_FromFileDashReadsStdin(t *testing.T) {
	want := "line1\n" + strings.Repeat("B", 100_000) + "\nline3"
	m, err := runEditValue(t, want+"\n", "--from-file", "-")
	if err != nil {
		t.Fatal(err)
	}
	params := editCall(m)
	if params == nil || params["value"] != want {
		t.Errorf("expected the whole of stdin as the value, got %d params", len(params))
	}
}

func TestEdit_ValueWithMetadataInOneCall(t *testing.T) {
	m, err := runEditValue(t, "v2\n", "--from-file", "-", "--description", "rotated", "--confirm")
	if err != nil {
		t.Fatal(err)
	}
	params := editCall(m)
	if params == nil || params["value"] != "v2" || params["description"] != "rotated" || params["confirm"] != true {
		t.Errorf("got %v", params)
	}
	edits := 0
	for _, c := range m.calls {
		if c.Method == "vault.edit" {
			edits++
		}
	}
	if edits != 1 {
		t.Errorf("expected 1 vault.edit call, got %d", edits)
	}
}

func TestEdit_EmptyValueRejected(t *testing.T) {
	cases := map[string]struct {
		stdin string
		args  func(t *testing.T) []string
	}{
		"empty file":         {"", func(t *testing.T) []string { return []string{"--from-file", writeValueFile(t, "")} }},
		"newline-only file":  {"", func(t *testing.T) []string { return []string{"--from-file", writeValueFile(t, "\n")} }},
		"empty stdin":        {"", func(t *testing.T) []string { return []string{"--from-file", "-"} }},
		"newline-only stdin": {"\n", func(t *testing.T) []string { return []string{"--from-file", "-"} }},
		// The metadata change must not go through when the value is bad.
		"empty with metadata": {"", func(t *testing.T) []string { return []string{"--from-file", "-", "--description", "d"} }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m, err := runEditValue(t, tc.stdin, tc.args(t)...)
			if err == nil || !strings.Contains(err.Error(), "secret value is required") {
				t.Errorf("err = %v, want 'secret value is required'", err)
			}
			if editCall(m) != nil {
				t.Error("vault.edit must not be called")
			}
		})
	}
}

func TestEdit_FromFileMissing(t *testing.T) {
	m, err := runEditValue(t, "", "--from-file", filepath.Join(t.TempDir(), "absent"))
	if err == nil || !strings.Contains(err.Error(), "read file") {
		t.Errorf("err = %v, want 'read file' error", err)
	}
	if editCall(m) != nil {
		t.Error("vault.edit must not be called")
	}
}

// Agents run metadata-only edits with a non-TTY stdin. That stdin is not a
// value source unless --from-file - asks for it.
func TestEdit_MetadataOnlyIgnoresStdin(t *testing.T) {
	stdin := strings.NewReader("not-a-secret\n")
	cmd := newEditCmd()
	cmd.SetIn(stdin)
	if err := cmd.ParseFlags([]string{"--description", "d"}); err != nil {
		t.Fatal(err)
	}
	m := editMock()
	if err := runEdit(cmd, m, "gh-pat"); err != nil {
		t.Fatal(err)
	}
	params := editCall(m)
	if params == nil || params["description"] != "d" {
		t.Fatalf("got %v", params)
	}
	if _, ok := params["value"]; ok {
		t.Error("value must not be sent")
	}
	if stdin.Len() != len("not-a-secret\n") {
		t.Error("stdin was consumed")
	}
}

// A value on the command line leaks to shell history and argv.
func TestEdit_ValueFlagRejected(t *testing.T) {
	for _, args := range [][]string{
		{"--value", "s3cret"},
		{"--value", "s3cret", "--description", "d"},
	} {
		m, err := runEditValue(t, "", args...)
		if err == nil || !strings.Contains(err.Error(), "--from-file") {
			t.Errorf("%v: err = %v, want a rejection that names --from-file", args, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Error("the error must not repeat the value")
		}
		if len(m.calls) != 0 {
			t.Errorf("%v: expected no daemon calls, got %v", args, m.calls)
		}
	}
}

func TestEdit_ValueJSONOutput(t *testing.T) {
	jsonFlag = true
	defer func() { jsonFlag = false }()
	out := captureStdout(t, func() {
		if _, err := runEditValue(t, "v\n", "--from-file", "-"); err != nil {
			t.Fatal(err)
		}
	})
	if strings.TrimSpace(out) != `{"ok":true}` {
		t.Errorf("stdout = %q", out)
	}
}

// captureStdout returns what fn writes to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	fn()
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
