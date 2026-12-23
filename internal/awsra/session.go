package awsra

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const signedHeaders = "content-type;host;x-amz-date;x-amz-x509"

// Request is one CreateSession call, ready for the daemon to sign.
// https://docs.aws.amazon.com/rolesanywhere/latest/userguide/authentication-sign-process.html
type Request struct {
	Region           string
	AmzDate          string
	Body             string
	CanonicalRequest string

	host, x509, serial string
}

// Credentials is the output format of an AWS credential_process.
type Credentials struct {
	Version         int
	AccessKeyId     string
	SecretAccessKey string
	SessionToken    string
	Expiration      time.Time
}

// NewRequest asks for a session of the given length, which must not be more
// than the enrollment permits.
func NewRequest(e *Enrollment, duration time.Duration, now time.Time) (*Request, error) {
	cert, err := e.cert()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{
		"durationSeconds": int(duration / time.Second),
		"profileArn":      e.ProfileARN,
		"roleArn":         e.RoleARN,
		"trustAnchorArn":  e.TrustAnchorARN,
	})
	if err != nil {
		return nil, err
	}
	r := &Request{
		Region:  e.Region,
		AmzDate: now.UTC().Format("20060102T150405Z"),
		Body:    string(body),
		host:    "rolesanywhere." + e.Region + ".amazonaws.com",
		x509:    base64.StdEncoding.EncodeToString(cert.Raw),
		serial:  cert.SerialNumber.String(),
	}
	hash := sha256.Sum256(body)
	r.CanonicalRequest = strings.Join([]string{
		"POST", "/sessions", "",
		"content-type:application/json",
		"host:" + r.host,
		"x-amz-date:" + r.AmzDate,
		"x-amz-x509:" + r.x509,
		"", signedHeaders, hex.EncodeToString(hash[:]),
	}, "\n")
	return r, nil
}

// Send makes the call with the daemon's hex signature.
func (r *Request) Send(client *http.Client, signature string) (*Credentials, error) {
	req, err := http.NewRequest(http.MethodPost, "https://"+r.host+"/sessions", strings.NewReader(r.Body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Amz-Date", r.AmzDate)
	req.Header.Set("X-Amz-X509", r.x509)
	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-X509-ECDSA-SHA256 Credential=%s/%s/%s/rolesanywhere/aws4_request, SignedHeaders=%s, Signature=%s",
		r.serial, r.AmzDate[:8], r.Region, signedHeaders, signature))

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach AWS: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read AWS response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("AWS refused the session (HTTP %d): %s", resp.StatusCode, errorMessage(data))
	}

	var out struct {
		CredentialSet []struct {
			Credentials struct {
				AccessKeyID     string    `json:"accessKeyId"`
				SecretAccessKey string    `json:"secretAccessKey"`
				SessionToken    string    `json:"sessionToken"`
				Expiration      time.Time `json:"expiration"`
			} `json:"credentials"`
		} `json:"credentialSet"`
	}
	// Do not include the parser's error: it can quote the response.
	if json.Unmarshal(data, &out) != nil || len(out.CredentialSet) == 0 {
		return nil, fmt.Errorf("AWS sent a session response that tsm cannot read")
	}
	c := out.CredentialSet[0].Credentials
	if c.AccessKeyID == "" || c.SecretAccessKey == "" || c.SessionToken == "" || c.Expiration.IsZero() {
		return nil, fmt.Errorf("AWS sent a session response with no credentials")
	}
	return &Credentials{1, c.AccessKeyID, c.SecretAccessKey, c.SessionToken, c.Expiration}, nil
}

func errorMessage(body []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &e) != nil || e.Message == "" {
		return "no reason given"
	}
	if len(e.Message) > 300 {
		return e.Message[:300]
	}
	return e.Message
}
