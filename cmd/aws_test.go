package cmd

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"tsm/internal/awsra"
	"tsm/internal/jsonrpc"
)

var awsNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// awsDaemon imitates tsmd: it makes real keys and caches one session.
func awsDaemon(t *testing.T) *mockCaller {
	t.Helper()
	sessions := map[any]any{}
	return &mockCaller{onCall: func(method string, params map[string]any) (any, error) {
		switch method {
		case "aws.key.create":
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				return nil, err
			}
			der, err := x509.MarshalPKIXPublicKey(key.Public())
			return map[string]any{"key_blob": "QUJD", "public_key": base64.StdEncoding.EncodeToString(der)}, err
		case "aws.session.get":
			return map[string]any{"credentials": sessions[params["enrollment"]]}, nil
		case "aws.sign":
			return map[string]any{"signature": "ab01"}, nil
		case "aws.session.put":
			sessions[params["enrollment"]] = params["credentials"]
			return map[string]any{"ok": true}, nil
		case "aws.session.status":
			return map[string]any{"expires_at": nil}, nil
		case "vault.status":
			return map[string]any{"locked": true, "secret_count": 0}, nil
		}
		return nil, errors.New("unexpected method " + method)
	}}
}

func countCalls(m *mockCaller, method string) (n int) {
	for _, c := range m.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func enrollAWS(t *testing.T, m *mockCaller, s awsra.Store, opts awsEnrollOptions) string {
	t.Helper()
	var out bytes.Buffer
	opts.Name, opts.Deploy.Stdout = "default", &out
	if err := runAWSEnroll(m, s, opts); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// deployAndLink imitates the stack: its outputs come from the template.
func deployAndLink(t *testing.T, s awsra.Store) string {
	t.Helper()
	var data bytes.Buffer
	err := runAWSTemplate(s, "default", &data)
	if err != nil {
		t.Fatal(err)
	}
	var tpl struct {
		Outputs map[string]struct{ Value any }
	}
	if err := json.Unmarshal(data.Bytes(), &tpl); err != nil {
		t.Fatal(err)
	}
	outputs, _ := json.Marshal([]map[string]any{
		{"OutputKey": "TrustAnchorArn", "OutputValue": "arn:aws:rolesanywhere:us-west-2:123456789012:trust-anchor/0a"},
		{"OutputKey": "ProfileArn", "OutputValue": "arn:aws:rolesanywhere:us-west-2:123456789012:profile/0b"},
		{"OutputKey": "RoleArn", "OutputValue": "arn:aws:iam::123456789012:role/dev"},
		{"OutputKey": "CertificateSHA256", "OutputValue": tpl.Outputs["CertificateSHA256"].Value},
	})
	var out bytes.Buffer
	if err := runAWSLink(s, "default", bytes.NewReader(outputs), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

type awsTransport struct {
	calls  int
	expiry time.Time
}

func (a *awsTransport) RoundTrip(*http.Request) (*http.Response, error) {
	a.calls++
	body := `{"credentialSet":[{"credentials":{"accessKeyId":"AKID","secretAccessKey":"SK","sessionToken":"ST","expiration":"` +
		a.expiry.Format(time.RFC3339) + `"}}]}`
	return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func awsCredentials(m *mockCaller, s awsra.Store, now time.Time) (string, *awsTransport, error) {
	var out bytes.Buffer
	tr := &awsTransport{expiry: now.Add(12 * time.Hour)}
	err := runAWSCredentials(m, s, awsCredentialsOptions{Name: "default",
		Now: func() time.Time { return now }, HTTP: &http.Client{Transport: tr}, Stdout: &out})
	return out.String(), tr, err
}

var firstEnroll = awsEnrollOptions{Region: "us-west-2", Policy: "ReadOnlyAccess", Now: awsNow}

func TestAWS_EnrollPolicy(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}
	for _, c := range []struct{ name, policy, want string }{
		{"new", "", "PowerUserAccess"},
		{"changed", "ReadOnlyAccess", "ReadOnlyAccess"},
		{"renewed", "", "ReadOnlyAccess"},
	} {
		opts := awsEnrollOptions{Region: "us-west-2", Policy: c.policy, Now: awsNow}
		enrollAWS(t, m, s, opts)
		deployAndLink(t, s)
		e, err := s.Load("default")
		if err != nil || e.PolicyARN != "arn:aws:iam::aws:policy/"+c.want {
			t.Errorf("%s: err = %v, enrollment = %+v", c.name, err, e)
		}
	}
}

func TestAWS_EnrollLinkAndUse(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}

	text := enrollAWS(t, m, s, firstEnroll)
	for _, want := range []string{"tsm aws deploy --admin-profile ADMIN --account ACCOUNT", "cloudformation deploy", "CAPABILITY_IAM", "| tsm aws link", "arn:aws:iam::aws:policy/ReadOnlyAccess"} {
		if !strings.Contains(text, want) {
			t.Errorf("enroll output is missing %q:\n%s", want, text)
		}
	}
	if _, _, err := awsCredentials(m, s, awsNow); err == nil || !strings.Contains(err.Error(), "not complete") {
		t.Errorf("before link: err = %v", err)
	}
	if text := deployAndLink(t, s); !strings.Contains(text, "credential_process = ") || !strings.Contains(text, "[profile tsm]") {
		t.Errorf("link output:\n%s", text)
	}

	first, _, err := awsCredentials(m, s, awsNow)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first, `"Version":1`) || !strings.Contains(first, `"SessionToken":"ST"`) {
		t.Errorf("got %s", first)
	}
	second, tr, err := awsCredentials(m, s, awsNow)
	if err != nil || second != first || tr.calls != 0 || countCalls(m, "aws.sign") != 1 {
		t.Errorf("second use must come from the cache: %s, %d calls, err %v", second, tr.calls, err)
	}
	if countCalls(m, "vault.unlock") != 0 {
		t.Error("AWS must not unlock the vault")
	}
}

func TestAWS_ExpiredCertificateThenRenew(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}
	enrollAWS(t, m, s, firstEnroll)
	deployAndLink(t, s)
	old, err := s.Load("default")
	if err != nil {
		t.Fatal(err)
	}

	later := awsNow.AddDate(2, 0, 1)
	_, tr, err := awsCredentials(m, s, later)
	if err == nil || !strings.Contains(err.Error(), "expired on 2028-12-2") || !strings.Contains(err.Error(), "'tsm aws enroll'") {
		t.Fatalf("err = %v", err)
	}
	if countCalls(m, "aws.sign") != 0 || tr.calls != 0 {
		t.Error("an expired certificate must not cause a Touch ID prompt or a request")
	}

	// Renew with no flags.
	text := enrollAWS(t, m, s, awsEnrollOptions{Now: later})
	if !strings.Contains(text, old.CommonName) {
		t.Errorf("renewal must update the same stack %s:\n%s", old.CommonName, text)
	}
	if e, _ := s.Load("default"); e.Certificate != old.Certificate {
		t.Error("the old certificate must stay in use until link")
	}
	deployAndLink(t, s)
	if _, _, err := awsCredentials(m, s, later); err != nil {
		t.Fatalf("after renewal: %v", err)
	}
	renewed, _ := s.Load("default")
	if renewed.Region != old.Region || renewed.PolicyARN != old.PolicyARN || renewed.DurationSeconds != old.DurationSeconds {
		t.Errorf("renewal changed the settings: %+v", renewed)
	}
}

func TestAWS_UnusableKeySaysHowToRenew(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}
	enrollAWS(t, m, s, firstEnroll)
	deployAndLink(t, s)
	inner := m.onCall
	m.onCall = func(method string, params map[string]any) (any, error) {
		if method == "aws.sign" {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.CodeAWSKeyUnusable, Message: "fingerprints changed"}
		}
		return inner(method, params)
	}
	_, _, err := awsCredentials(m, s, awsNow)
	if err == nil || !strings.Contains(err.Error(), "fingerprints changed") || !strings.Contains(err.Error(), "'tsm aws enroll'") {
		t.Errorf("err = %v", err)
	}
}

func TestAWS_StatusShowsCertificate(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}
	enrollAWS(t, m, s, firstEnroll)
	deployAndLink(t, s)
	for want, now := range map[string]time.Time{
		"Certificate expires on 2028-12-2":       awsNow,
		"Certificate expires soon, on 2028-12-2": awsNow.AddDate(0, 0, 710),
		"Certificate expired on 2028-12-2":       awsNow.AddDate(0, 0, 731),
	} {
		var out bytes.Buffer
		if err := runStatus(m, s, now, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("want %q in:\n%s", want, out.String())
		}
	}
}

func TestAWS_FirstEnrollNeedsRegion(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}
	err := runAWSEnroll(m, s, awsEnrollOptions{Name: "default", Now: awsNow})
	if err == nil || !strings.Contains(err.Error(), "--region") || len(m.calls) != 0 {
		t.Errorf("err = %v, calls = %v", err, m.calls)
	}
}

func TestAWS_CredentialsRefusesTTY(t *testing.T) {
	m := awsDaemon(t)
	err := runAWSCredentials(m, awsra.Store{Dir: t.TempDir()}, awsCredentialsOptions{Name: "default", StdoutTTY: true})
	if err == nil || !strings.Contains(err.Error(), "terminal") || len(m.calls) != 0 {
		t.Errorf("err = %v", err)
	}
}
