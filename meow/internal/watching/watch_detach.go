package watching

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// DefaultDetachSeams are the real run, the real wait and the real notice.
func DefaultDetachSeams(c *clienv.Env, n int) DetachSeams {
	return DetachSeams{
		Run: DetachRun(c, func(n int) harnesskit.Adapter { return AdapterFor(c, n) }),
		Wait: func(ctx context.Context, d time.Duration) {
			// A stop mark ends the pause early, so a stop never waits two minutes.
			PauseUnlessStopped(c, ctx, n, d)
		},
		Notify: func(n int, text string, emergency bool) {
			if !SendNotice(c, n, text, emergency) {
				fmt.Fprintln(c.Err, "WATCHER NOTICE NOT IN THE GROUP; sent as a push when ntfy is set up and the session allows it")
			}
		},
	}
}

// DetachRun is one run of the background watcher with the harness adapter chosen by the
// caller, so a test can stand in for a harness. Replies a person sent back with
// `walkie replies retry` go first, before the run blocks on the next wait.
func DetachRun(c *clienv.Env, adapterOf func(int) harnesskit.Adapter) func(ctx context.Context, n int) WatchOutcome {
	return func(ctx context.Context, n int) WatchOutcome {
		if o, ended := HandOverRetried(c, ctx, n, adapterOf); ended {
			return o
		}
		return WatchBatchMode(c, ctx, n, false, true, adapterOf)
	}
}

// WatchDetach starts the watcher of session n in the background and returns at once. A
// session whose harness reads the printed reply has nobody to read a detached process, so it
// keeps its own background job.
func WatchDetach(c *clienv.Env, _ context.Context, n int) int {
	if !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "session #%d does not exist; run walkie start first\n", n)
		return 2
	}
	if _, printed := AdapterFor(c, n).(StdoutAdapter); printed {
		fmt.Fprintf(c.Err, "walkie watch --detach: session #%d reads the printed reply, so run walkie watch %d as a background job instead\n", n, n)
		return 2
	}
	if clienv.WatchedByOther(c, n) {
		fmt.Fprintf(c.Err, "session #%d already has a watcher\n", n)
		return 1
	}
	exe, err := statedir.ExePath()
	if err != nil {
		fmt.Fprintf(c.Err, "walkie: cannot find my own program: %v\n", err)
		return 1
	}
	logFile, err := os.OpenFile(filepath.Join(c.SessionDir(n), "watch.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		fmt.Fprintf(c.Err, "cannot open the watch log: %v\n", err)
		return 1
	}
	defer logFile.Close()
	cmd := DetachCmd(exe, n)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// A new session cuts the watcher off from this terminal, so closing it does not end it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(c.Err, "cannot start the watcher: %v\n", err)
		return 1
	}
	// Reap the child if it ends while we are still here; otherwise it would stay a zombie.
	go cmd.Wait()
	fmt.Fprintf(c.Out, "started %d\n", cmd.Process.Pid)
	return 0
}

// DetachLoop is the background watcher: it holds the session's lease once, then runs one
// batch after another until the user stops it, the idle time runs out or walkie itself fails
// for good. A reply that needs a person never ends it: the run sets that reply aside and the
// loop tells the user once. Every ending but the stop mark sends one notice, so nobody is
// left waiting on a watcher that is gone.
func DetachLoop(c *clienv.Env, ctx context.Context, n int, seams DetachSeams) int {
	if !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "session #%d does not exist; run walkie start first\n", n)
		return 3
	}
	if clienv.WatchedByOther(c, n) {
		fmt.Fprintf(c.Err, "session #%d already has a watcher\n", n)
		return 1
	}
	release, err := HoldWatch(c, n)
	if err != nil {
		fmt.Fprintf(c.Err, "WATCHER ERROR: %v\n", err)
		return 3
	}
	defer release()
	harness := harnessrt.SessionIdentity(c, n).Name
	// retries counts the runs in a row with a reply still being retried; a run that gets
	// through starts it over.
	retries := 0
	// retry is the run of walkie-side failures in a row, if one is going.
	var retry RetryState
	ctx = WithIdleWarned(WithReached(ctx, func() { RetryReached(c, n, &retry) }))
	for {
		if ctx.Err() != nil {
			if line, ok := MoveLine(c, ctx, n); ok {
				fmt.Fprintln(c.Out, line)
				return 0
			}
			fmt.Fprintln(c.Out, "WATCHER INTERRUPTED")
			return 1
		}
		o := seams.Run(ctx, n)
		// Replies a run set aside are on disk already, so the notice goes out whatever else
		// the run did, and a later run that sees them again stays quiet.
		NoticeParked(c, n, harness, o.Parked, seams)
		if o.Retry {
			// A cancelled run is caught at the top of the loop.
			if ctx.Err() != nil {
				continue
			}
			// walkie's own trouble: wait and ask again. The lease stays held the whole time.
			end := RetryFailure(c, ctx, n, &retry, o, func(ctx context.Context, d time.Duration) { seams.Wait(ctx, d) })
			if end == nil {
				continue
			}
			o = *end
		} else if o.Kind != WatchError {
			RetryReached(c, n, &retry)
		}
		switch o.Kind {
		case WatchAcked, WatchNoItems:
			retries = 0
		case WatchStopped:
			fmt.Fprintln(c.Out, "WATCHER STOPPED")
			return 0
		case WatchIdle:
			fmt.Fprintln(c.Out, "WATCHER STOPPED")
			seams.Notify(n, IdleNotice(c, n), true)
			return 0
		case WatchError:
			// A stop for a move is no error, so it sends no notice either.
			if line, ok := MoveLine(c, ctx, n); ok {
				fmt.Fprintln(c.Out, line)
				return 0
			}
			fmt.Fprintln(c.Err, o.ErrLine)
			// A daemon the user turned off ends the watcher too; the user knows, so it is no
			// emergency and its push follows this session's setting.
			_, off := os.Stat(clienv.OffMark(c))
			seams.Notify(n, ErrorNotice(c, n, o.ErrLine), off != nil)
			return 3
		case WatchRefused:
			// The run sets a reply aside after its last try, so this loop only waits. Another
			// reply of the batch can be on an earlier try, so the longest pause repeats.
			pause := RefusedWaits[min(retries, len(RefusedWaits)-1)]
			fmt.Fprintf(c.Out, "WATCHER RETRY: refused, trying again in %s\n", pause)
			seams.Wait(ctx, pause)
			retries++
		case WatchClaimed:
			// Another process owns that reply, so there is nothing to do but look again.
			seams.Wait(ctx, ClaimedWait)
		}
	}
}
