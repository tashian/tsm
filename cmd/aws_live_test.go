package cmd

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"tsm/internal/awsra"
	"tsm/internal/client"
	"tsm/internal/paths"
)

// TestAWS_LiveSecureEnclave uses a real tsmd and shows one Touch ID dialog.
// AWS is imitated: the test checks the signature against the certificate.
// Set XDG_DATA_HOME and TSM_AUTH_SOCK to those of a scratch tsmd.
func TestAWS_LiveSecureEnclave(t *testing.T) {
	if os.Getenv("TSM_INTEGRATION_TESTS") == "" {
		t.Skip("Set TSM_INTEGRATION_TESTS=1 to run")
	}
	c, err := client.Dial(paths.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := awsra.Store{Dir: t.TempDir()}
	opts := firstEnroll
	opts.Name, opts.Now, opts.Deploy.Stdout = "default", time.Now(), &bytes.Buffer{}
	if err := runAWSEnroll(c, s, opts); err != nil {
		t.Fatal(err)
	}
	deployAndLink(t, s)

	tr := &verifyingTransport{t: t, inner: awsTransport{expiry: time.Now().Add(time.Hour)}}
	use := func() string {
		var out bytes.Buffer
		if err := runAWSCredentials(c, s, awsCredentialsOptions{Name: "default", Now: time.Now,
			HTTP: &http.Client{Transport: tr}, Stdout: &out}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if first, second := use(), use(); first != second || tr.inner.calls != 1 {
		t.Errorf("the second use must come from tsmd's cache (%d requests)", tr.inner.calls)
	}
}

type verifyingTransport struct {
	t     *testing.T
	inner awsTransport
}

func (v *verifyingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	der, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Amz-X509"))
	if err != nil {
		v.t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		v.t.Fatal(err)
	}
	body := new(bytes.Buffer)
	if _, err := body.ReadFrom(r.Body); err != nil {
		v.t.Fatal(err)
	}
	hash := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	date := r.Header.Get("X-Amz-Date")
	canonical := "POST\n/sessions\n\ncontent-type:application/json\nhost:" + r.URL.Host + "\nx-amz-date:" + date +
		"\nx-amz-x509:" + r.Header.Get("X-Amz-X509") + "\n\n" + "content-type;host;x-amz-date;x-amz-x509\n" + hash(body.String())
	message := sha256.Sum256([]byte("AWS4-X509-ECDSA-SHA256\n" + date + "\n" + date[:8] + "/us-west-2/rolesanywhere/aws4_request\n" + hash(canonical)))
	_, sigHex, _ := strings.Cut(r.Header.Get("Authorization"), "Signature=")
	sig, err := hex.DecodeString(sigHex)
	if err != nil || !ecdsa.VerifyASN1(cert.PublicKey.(*ecdsa.PublicKey), message[:], sig) {
		v.t.Error("signature does not match the certificate")
	}
	return v.inner.RoundTrip(r)
}
