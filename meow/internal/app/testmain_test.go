package app

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"walkie/internal/cmdline"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/terminals"
)

// Every harness has a built-in launch command, so a test that provisions a workspace would
// otherwise drive the real Herdr, tmux or Terminal app of the machine running it.
func TestMain(m *testing.M) {
	// A shell inside Rex, tmux or Herdr carries the variables walkie reads to find its pane.
	// Left in place, a test would think it runs in that pane and drive or ask about it. A test
	// that wants a pane sets its own with paneEnv.
	for _, k := range []string{"TMUX", "TMUX_PANE", "HERDR_ENV", "HERDR_PANE_ID", "HC_TERMINAL_ID", "REX_BLOCK", "REX_SESSION", "REX_SERVER"} {
		os.Unsetenv(k)
	}
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
		return "", errors.New("no real terminal in tests")
	}
	// A session rename waits for a busy pane. No test may wait the real ten minutes for it.
	harnessrt.NamingPoll, harnessrt.NamingDeadline, harnessrt.NamingAsync = time.Millisecond, 50*time.Millisecond, false
	// The real lifecycle.ResumeExec swaps this process for `walkie watch`. In a test that is the
	// test program, which then runs every test again in whatever folder the test was in. So a
	// test that does not stub it gets an error instead.
	lifecycle.ResumeExec = func([]string) error { return errors.New("no watcher exec in tests") }
	// The root main.go hands the daemon to the CLI. Tests here start the CLI themselves, so they
	// hand it in the same way, or the daemon command would have nothing to start.
	cmdline.DaemonMain = ServeMain
	os.Exit(m.Run())
}
