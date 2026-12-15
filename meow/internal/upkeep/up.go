package upkeep

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

const UpUsage = "usage: walkie up [walkie start flags] [--stream | --no-watch]\n"

// UpExecWatch turns this process into `walkie watch <n>` for Claude Code, omp, pi and Agent:
// the command line stop and the ask guard know as the session's watcher.
func UpExecWatch(c *clienv.Env, n int, stream bool) int {
	exe, err := statedir.ExePath()
	if err != nil {
		fmt.Fprintf(c.Err, "walkie: cannot find my own program: %v\n", err)
		return 1
	}
	argv := []string{exe, "watch", strconv.Itoa(n)}
	if stream {
		argv = append(argv, "--stream")
	}
	if err := lifecycle.ResumeExec(argv); err != nil {
		fmt.Fprintf(c.Err, "walkie: cannot start the watcher: %v\n", err)
		return 1
	}
	return 0
}

// UpPaused says the session waits for a resume: a stop or idle mark, or a waiter that holds it.
func UpPaused(c *clienv.Env, n int) bool {
	if clienv.Paused(c, n) || clienv.PauseHeld(c, n) {
		return true
	}
	_, err := os.Stat(filepath.Join(c.SessionDir(n), "idle"))
	return err == nil
}

// SessionNumbers is the set of session numbers that exist now, so up can tell a session start
// made from one it handed back.
func SessionNumbers(c *clienv.Env) map[int]bool {
	known := map[int]bool{}
	for n := 1; n <= statedir.MaxSession; n++ {
		if c.SessionExists(n) {
			known[n] = true
		}
	}
	return known
}

// UpDetach starts the detached watcher a Codex or OpenCode session needs. A test replaces it,
// so no watcher process is spawned.
var UpDetach = func(ctx context.Context, c *clienv.Env, n int) int {
	return watching.Watch(c, ctx, []string{strconv.Itoa(n), "--detach"})
}

// Up is the one way onto WhatsApp: it runs the start rules, then resumes a session the idle
// stop paused (a stop mark stays) or makes sure one watcher runs, in the form the session's harness needs. Calling it again
// changes nothing. It reuses start, resume and watch, so their rules live in one place.
func Up(c *clienv.Env, ctx context.Context, args []string) int {
	stream, noWatch := false, false
	var startArgs []string
	for _, a := range args {
		switch {
		case a == "--stream" && !stream:
			stream = true
		case a == "--no-watch" && !noWatch:
			noWatch = true
		case a == "--stream" || a == "--no-watch":
			fmt.Fprint(c.Err, UpUsage)
			return 2
		default:
			startArgs = append(startArgs, a)
		}
	}
	if stream && noWatch {
		fmt.Fprint(c.Err, UpUsage)
		return 2
	}
	known := SessionNumbers(c)
	// The start prints the number first. It is held back here, so the first line up prints
	// says what up did with that number.
	var started bytes.Buffer
	out := c.Out
	c.Out, c.ViaUp = &started, true
	code := lifecycle.Start(c, ctx, startArgs)
	c.Out, c.ViaUp = out, false
	if code != 0 {
		// A question for the user (reuse, dispatcher, replace) or a failure: nothing else runs.
		c.Out.Write(started.Bytes())
		return code
	}
	first, rest, _ := strings.Cut(started.String(), "\n")
	n, ok := statedir.ParseSession(strings.TrimSpace(first))
	if !ok {
		c.Out.Write(started.Bytes())
		fmt.Fprintln(c.Err, "walkie up: start gave no session number")
		return 1
	}
	head := func(format string, a ...any) {
		fmt.Fprintf(c.Out, format+"\n", a...)
		fmt.Fprint(c.Out, rest)
	}
	// These harnesses are woken by a detached watcher, which has no stream. The refusal comes
	// first, so a paused session is not said to be resumed.
	name := harnessrt.SessionIdentity(c, n).Name
	detached := name == "Codex" || name == "OpenCode"
	if stream && detached {
		fmt.Fprintf(c.Err, "walkie up: --stream is for Claude Code; session #%d runs %s\n", n, name)
		return 2
	}
	// A stop mark is the user's own pause. up never ends it: an agent runs up again to re-arm
	// its watcher, and that must not wake a session the user stopped. A stream goes back to
	// waiting in the pause; every other form starts nothing. /resume or walkie resume wakes it.
	if clienv.Paused(c, n) {
		head("session #%d: stopped; /resume on WhatsApp or walkie resume %d wakes it", n, n)
		if !stream || noWatch {
			return 0
		}
		return UpExecWatch(c, n, true)
	}
	if UpPaused(c, n) {
		if noWatch {
			if err := lifecycle.ClearPauseMarks(c, n); err != nil {
				fmt.Fprintf(c.Err, "session #%d: cannot clear the pause: %v\n", n, err)
				return 1
			}
			head("session #%d: resumed", n)
			return 0
		}
		// Resume's own path drops the batch the old watcher printed and never accepts it.
		head("session #%d: resumed", n)
		resumeArgs := []string{strconv.Itoa(n)}
		if stream {
			resumeArgs = append(resumeArgs, "--stream")
		}
		return lifecycle.Resume(c, ctx, resumeArgs)
	}
	if lifecycle.Watching(c, n) || clienv.Watched(c, n) {
		head("session #%d is already watched", n)
		return 0
	}
	// A session this call made says started; one it handed back says what runs it now.
	what := "watching"
	if !known[n] {
		what = "started"
	}
	if noWatch {
		if known[n] {
			what = "owned"
		}
		head("session #%d: %s", n, what)
		return 0
	}
	if detached {
		head("session #%d: %s", n, what)
		return UpDetach(ctx, c, n)
	}
	head("session #%d: %s", n, what)
	return UpExecWatch(c, n, stream)
}
