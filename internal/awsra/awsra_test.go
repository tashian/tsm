package awsra

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func enrolled(t *testing.T) (*Enrollment, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	ca, leaf, err := Issue(der, "tsm-default-abcd", 730, now)
	if err != nil {
		t.Fatal(err)
	}
	return &Enrollment{Name: "default", CommonName: "tsm-default-abcd", Region: "us-west-2",
		PolicyARN: PolicyARN("ReadOnlyAccess"), DurationSeconds: 43200, Days: 730,
		KeyBlob: "QUJD", Certificate: leaf, CACertificate: ca}, ca
}

func outputs(t *testing.T, e *Enrollment, change map[string]string) []byte {
	t.Helper()
	fp, err := e.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"TrustAnchorArn":    "arn:aws:rolesanywhere:us-west-2:123456789012:trust-anchor/0a-1b",
		"ProfileArn":        "arn:aws:rolesanywhere:us-west-2:123456789012:profile/2c-3d",
		"RoleArn":           "arn:aws:iam::123456789012:role/tsm-Role-X",
		"CertificateSHA256": fp,
	}
	for k, v := range change {
		values[k] = v
	}
	var list []map[string]string
	for k, v := range values {
		list = append(list, map[string]string{"OutputKey": k, "OutputValue": v})
	}
	data, _ := json.Marshal(list)
	return data
}

func TestIssue_MeetsRolesAnywhereRules(t *testing.T) {
	e, caPEM := enrolled(t)
	ca, err := parsePEM(caPEM)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := e.cert()
	if err != nil {
		t.Fatal(err)
	}
	if !ca.IsCA || ca.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Error("CA certificate needs CA:true and Certificate Sign")
	}
	if leaf.IsCA || leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 || leaf.Version != 3 {
		t.Error("device certificate needs v3, CA:false, and Digital Signature")
	}
	if !leaf.NotAfter.Equal(now.AddDate(0, 0, 730)) {
		t.Errorf("NotAfter = %v", leaf.NotAfter)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now.AddDate(0, 0, 729),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Error(err)
	}
}

func TestValidate(t *testing.T) {
	good, _ := enrolled(t)
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Enrollment){
		"name":     func(e *Enrollment) { e.Name = "../x" },
		"region":   func(e *Enrollment) { e.Region = "evil.com/" },
		"gov":      func(e *Enrollment) { e.Region = "us-gov-west-1" },
		"policy":   func(e *Enrollment) { e.PolicyARN = "" },
		"duration": func(e *Enrollment) { e.DurationSeconds = 60 },
		"days":     func(e *Enrollment) { e.Days = 0 },
	} {
		e := *good
		change(&e)
		if e.Validate() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestTemplate_TrustsOnlyThisCertificate(t *testing.T) {
	e, _ := enrolled(t)
	data, err := Template(e)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Resources map[string]struct{ Properties map[string]any }
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(v.Resources["Role"].Properties["AssumeRolePolicyDocument"])
	for _, want := range []string{
		`"ArnEquals":{"aws:SourceArn":{"Fn::GetAtt":["TrustAnchor","TrustAnchorArn"]}}`,
		`"StringEquals":{"aws:PrincipalTag/x509Subject/CN":"tsm-default-abcd"}`,
	} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("trust policy is missing %s:\n%s", want, doc)
		}
	}
	if strings.Contains(string(data), "PRIVATE KEY") {
		t.Error("template has a private key")
	}
}

func TestLink(t *testing.T) {
	e, _ := enrolled(t)
	before := e.ID()
	if err := e.Link(outputs(t, e, nil)); err != nil {
		t.Fatal(err)
	}
	if e.RoleARN != "arn:aws:iam::123456789012:role/tsm-Role-X" || e.ID() == before {
		t.Errorf("not linked: %+v", e)
	}
	for name, change := range map[string]map[string]string{
		"stack not redeployed": {"CertificateSHA256": "old"},
		"other account":        {"RoleArn": "arn:aws:iam::999999999999:role/x"},
		"other region":         {"ProfileArn": "arn:aws:rolesanywhere:eu-west-1:123456789012:profile/2c"},
		"missing role":         {"RoleArn": ""},
	} {
		e, _ := enrolled(t)
		if e.Link(outputs(t, e, change)) == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestStore_PendingDoesNotReplaceTheOneInUse(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	if _, err := s.Load("default"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
	old, _ := enrolled(t)
	if err := s.Promote(old); err != nil {
		t.Fatal(err)
	}
	renewed, _ := enrolled(t)
	if err := s.SavePending(renewed); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].Certificate != old.Certificate {
		t.Fatalf("list = %v, err = %v", list, err)
	}
	if err := s.Promote(renewed); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Load("default"); got.Certificate != renewed.Certificate {
		t.Error("promote did not replace the enrollment")
	}
	if _, err := s.LoadPending("default"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pending file remains: %v", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func send(t *testing.T, status int, body string) (*Credentials, *http.Request, error) {
	t.Helper()
	e, _ := enrolled(t)
	if err := e.Link(outputs(t, e, nil)); err != nil {
		t.Fatal(err)
	}
	r, err := NewRequest(e, 12*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	var sent *http.Request
	c, err := r.Send(&http.Client{Transport: roundTrip(func(q *http.Request) (*http.Response, error) {
		sent = q
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}, "ab01")
	return c, sent, err
}

func TestSend(t *testing.T) {
	c, req, err := send(t, 201, `{"credentialSet":[{"credentials":{"accessKeyId":"AKID","secretAccessKey":"SK","sessionToken":"ST","expiration":"2026-12-23T00:00:00Z"}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "https://rolesanywhere.us-west-2.amazonaws.com/sessions" {
		t.Errorf("url = %s", req.URL)
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-X509-ECDSA-SHA256 Credential=") ||
		!strings.HasSuffix(auth, "/20261222/us-west-2/rolesanywhere/aws4_request, SignedHeaders=content-type;host;x-amz-date;x-amz-x509, Signature=ab01") {
		t.Errorf("Authorization = %s", auth)
	}
	out, _ := json.Marshal(c)
	want := `{"Version":1,"AccessKeyId":"AKID","SecretAccessKey":"SK","SessionToken":"ST","Expiration":"2026-12-23T00:00:00Z"}`
	if string(out) != want {
		t.Errorf("got %s", out)
	}
}

func TestSend_ErrorsDoNotQuoteUnknownResponses(t *testing.T) {
	_, _, err := send(t, 403, `{"message":"Untrusted certificate. Insufficient certificate"}`)
	if err == nil || !strings.Contains(err.Error(), "Untrusted certificate") {
		t.Errorf("err = %v", err)
	}
	for _, body := range []string{`SECRET`, `{"credentialSet":["SECRET"]}`, `{}`} {
		_, _, err := send(t, 201, body)
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("body %s: err = %v", body, err)
		}
	}
}
