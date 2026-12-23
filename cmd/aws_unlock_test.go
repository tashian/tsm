package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"tsm/internal/awsra"
)

func TestAWSUnlock(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}
	enrollAWS(t, m, s, firstEnroll)
	deployAndLink(t, s)
	unlock := func(d time.Duration) (string, error) {
		var out bytes.Buffer
		tr := &awsTransport{expiry: awsNow.Add(time.Hour)}
		err := runAWSUnlock(m, s, awsCredentialsOptions{Name: "default",
			Now: func() time.Time { return awsNow }, HTTP: &http.Client{Transport: tr}, Stdout: &out}, d)
		return out.String(), err
	}
	signedSeconds := func() int {
		var body struct{ DurationSeconds int }
		for _, c := range m.calls {
			if c.Method == "aws.sign" {
				if err := json.Unmarshal([]byte(c.Params["body"].(string)), &body); err != nil {
					t.Fatal(err)
				}
			}
		}
		return body.DurationSeconds
	}

	for d, want := range map[time.Duration]string{13 * time.Hour: "up to 12h", time.Minute: "15m"} {
		if _, err := unlock(d); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", d, err)
		}
	}
	if n := countCalls(m, "aws.sign"); n != 0 {
		t.Fatalf("a bad duration asked for %d signatures", n)
	}

	out, err := unlock(time.Hour)
	if err != nil || !strings.Contains(out, "started") || strings.Contains(out, "SK") {
		t.Errorf("err = %v, output %q", err, out)
	}
	if got := signedSeconds(); got != 3600 {
		t.Errorf("signed %d seconds", got)
	}
	// aws uses that session, and so does unlock with no duration.
	if creds, _, err := awsCredentials(m, s, awsNow); err != nil || !strings.Contains(creds, "AKID") {
		t.Errorf("credentials: %q, %v", creds, err)
	}
	if out, err := unlock(0); err != nil || !strings.Contains(out, "already active") {
		t.Errorf("err = %v, output %q", err, out)
	}
	if n := countCalls(m, "aws.sign"); n != 1 {
		t.Errorf("%d signatures, want 1", n)
	}
	// A selected duration replaces the session.
	if _, err := unlock(30 * time.Minute); err != nil || signedSeconds() != 1800 {
		t.Errorf("err = %v, signed %d seconds", err, signedSeconds())
	}
}

func TestAWSUnlock_DefaultLength(t *testing.T) {
	m, s := awsDaemon(t), awsra.Store{Dir: t.TempDir()}
	enrollAWS(t, m, s, firstEnroll)
	deployAndLink(t, s)
	if _, _, err := awsCredentials(m, s, awsNow); err != nil {
		t.Fatal(err)
	}
	for _, c := range m.calls {
		if c.Method == "aws.sign" && !strings.Contains(c.Params["body"].(string), `"durationSeconds":43200`) {
			t.Errorf("body %v", c.Params["body"])
		}
	}
}
