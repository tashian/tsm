package cmd

import (
	"bytes"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStatusLine_Run(t *testing.T) {
	for _, want := range []error{nil, errors.New("no")} {
		var out bytes.Buffer
		s := &statusLine{out: &out, width: func() int { return 0 }}
		if err := s.Run("Deploying. Be patient.", func() error { return want }); err != want {
			t.Errorf("err = %v, want %v", err, want)
		}
		mark := "✓"
		if want != nil {
			mark = "✗"
		}
		if got := out.String(); !strings.Contains(got, mark) || !strings.Contains(got, "Deploying") || !strings.HasSuffix(got, "\n"+showCursor) || strings.Contains(got[strings.Index(got, mark):], "patient") {
			t.Errorf("output %q", got)
		}
	}
}

func TestStatusLine_ErrorsClearTheLine(t *testing.T) {
	var out, stderr bytes.Buffer
	s := &statusLine{out: &out, width: func() int { return 0 }}
	w := statusStderr{s, &stderr}
	_, _ = w.Write([]byte("before\n"))
	if out.Len() != 0 {
		t.Errorf("cleared a line that is not active: %q", out.String())
	}
	s.draw("", true, "* ", "Deploying", "1s")
	_, _ = w.Write([]byte("denied\n"))
	if !strings.HasSuffix(out.String(), clearLine) || stderr.String() != "before\ndenied\n" {
		t.Errorf("out %q, stderr %q", out.String(), stderr.String())
	}
}

func TestStatusLine_FitsTheTerminal(t *testing.T) {
	var out bytes.Buffer
	s := &statusLine{out: &out, width: func() int { return 20 }}
	s.draw("", true, "* ", strings.Repeat("x", 50), "10s")
	if n := strings.Count(out.String(), "x"); n != 13 {
		t.Errorf("title has %d columns", n)
	}
}

func TestStatusLine_Interrupt(t *testing.T) {
	var out bytes.Buffer
	s := &statusLine{out: &out, width: func() int { return 0 }}
	interrupt := func() { _ = syscall.Kill(syscall.Getpid(), syscall.SIGINT) }

	time.AfterFunc(100*time.Millisecond, interrupt)
	if err := s.Wait("Waiting", time.Minute); !errors.Is(err, errInterrupted) {
		t.Errorf("Wait: err = %v", err)
	}
	// Run must wait for its action, which has things to clean up.
	finished := false
	err := s.Run("Deploying", func() error {
		interrupt()
		time.Sleep(200 * time.Millisecond)
		finished = true
		return nil
	})
	if err != nil || !finished {
		t.Errorf("Run: err = %v, finished = %v", err, finished)
	}
}
