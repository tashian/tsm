package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/lipgloss/v2"
	"golang.org/x/term"
)

var errInterrupted = errors.New("interrupted")

var (
	spinnerStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#F780E2"))
	doneStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#02BF87"))
	failedStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#ED567A"))
	timeStyle    = lipgloss.NewStyle().Faint(true)
)

const (
	clearLine  = "\r\x1b[K"
	hideCursor = "\x1b[?25l"
	showCursor = "\x1b[?25h"
)

// statusLine shows one line of progress during a wait. It is not a Bubble Tea
// program: that puts the terminal in raw mode, and then Ctrl-C does not reach
// the aws command that tsm waits for.
type statusLine struct {
	out   io.Writer
	width func() int // columns, or 0 if not known

	mu     sync.Mutex
	active bool
}

// terminalStatus is the status line of this process. lipgloss.Writer adapts
// the colors to the terminal.
var terminalStatus = &statusLine{out: lipgloss.Writer, width: func() int {
	width, _, _ := term.GetSize(int(os.Stdout.Fd()))
	return width
}}

// stderr returns a writer for os.Stderr that does not mix with the line.
func (s *statusLine) stderr() io.Writer { return statusStderr{s, os.Stderr} }

type statusStderr struct {
	line *statusLine
	w    io.Writer
}

func (e statusStderr) Write(p []byte) (int, error) {
	e.line.mu.Lock()
	defer e.line.mu.Unlock()
	if e.line.active {
		fmt.Fprint(e.line.out, clearLine)
	}
	return e.w.Write(p)
}

// Run shows title and the elapsed time until action returns. Ctrl-C does not
// stop tsm, so that action can clean up.
func (s *statusLine) Run(title string, action func() error) error {
	done := make(chan error, 1)
	go func() { done <- action() }()
	return s.show(title, done, false, func(elapsed time.Duration) time.Duration { return elapsed })
}

// Wait shows title and the time that remains. Ctrl-C ends the wait.
func (s *statusLine) Wait(title string, d time.Duration) error {
	done := make(chan error, 1)
	timer := time.AfterFunc(d, func() { done <- nil })
	defer timer.Stop()
	return s.show(title, done, true, func(elapsed time.Duration) time.Duration {
		return max(0, d-elapsed) + time.Second - 1 // round up
	})
}

func (s *statusLine) show(title string, done <-chan error, stopOnInterrupt bool, clock func(time.Duration) time.Duration) error {
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)

	style := spinner.Dot
	start := time.Now()
	ticker := time.NewTicker(style.FPS)
	defer ticker.Stop()

	s.draw(hideCursor, true, "", "", "")
	for i := 0; ; i++ {
		s.draw(clearLine, true, spinnerStyle.Render(style.Frames[i%len(style.Frames)]), title, seconds(clock(time.Since(start))))
		var err error
		select {
		case <-ticker.C:
			continue
		case <-interrupt:
			if !stopOnInterrupt {
				continue
			}
			err = errInterrupted
		case err = <-done:
		}
		mark := doneStyle.Render("✓ ")
		if err != nil {
			mark = failedStyle.Render("✗ ")
		}
		// The sentences after the first are for the wait only.
		title, _, _ = strings.Cut(title, ". ")
		s.draw(clearLine, false, mark, title, seconds(time.Since(start)))
		fmt.Fprint(s.out, "\n"+showCursor)
		return err
	}
}

func (s *statusLine) draw(prefix string, active bool, mark, title, clock string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = active
	if title == "" {
		fmt.Fprint(s.out, prefix)
		return
	}
	// A line that wraps cannot be cleared. The mark needs two columns.
	if width := s.width(); width > 0 {
		if room := max(0, width-len(clock)-4); len([]rune(title)) > room {
			title = string([]rune(title)[:room])
		}
	}
	fmt.Fprint(s.out, prefix+mark+title+" "+timeStyle.Render(clock))
}

func seconds(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}
