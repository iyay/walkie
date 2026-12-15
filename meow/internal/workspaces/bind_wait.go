package workspaces

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"walkie/internal/statedir"
)

// BindWaitNow and BindWaitSleep are the clock of the bind wait. Tests swap them so a 2 minute
// wait runs at once.
var (
	BindWaitNow   = time.Now
	BindWaitSleep = sleepOrEnd
)

const (
	bindWaitLimit = 2 * time.Minute
	bindWaitEvery = time.Second
)

var ErrDispatcherNotBound = errors.New("walkie start: the dispatcher did not join the Announcement within 2m; no group was made")

// sleepOrEnd sleeps for d, but stops at once when ctx ends, so Ctrl-C never sits out the wait.
func sleepOrEnd(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// DispatcherMayBind says if a dispatcher join can still come for this record. Only a launch on
// its way can bind: a started terminal, or an uncertain launch that may have started one. A
// pending, failed, stopped or detached dispatcher is never launched again by a worker start,
// so waiting for it would only fail the start.
func DispatcherMayBind(w Workspace) bool {
	switch w.DispatcherStage {
	case "started":
		return w.DispatcherTerminal != ""
	case "uncertain":
		return true
	}
	return false
}

// WaitForDispatcherBind holds a worker start until the workspace dispatcher has joined the
// Announcement. A group asked for before that would be made before the community is ready.
// It reads the record on its own each time and never takes the launch lock, so the dispatcher
// launch that must bind is never blocked by this wait. When no join can come, the group is
// made at once as before, and warn says why.
func WaitForDispatcherBind(ctx context.Context, dir, wsID string, warn io.Writer) error {
	deadline := BindWaitNow().Add(bindWaitLimit)
	for {
		w, err := LoadIn(dir, wsID)
		if err != nil {
			// With no readable record there is nothing to wait for. The daemon checks the
			// workspace itself and refuses the group if the workspace is not ready.
			return nil
		}
		// An empty name is a record from before the dispatcher choice. It is treated like the none dispatcher.
		if w.Dispatcher == "" || w.Dispatcher == statedir.NoDispatcher || w.DispatcherSession > 0 {
			return nil
		}
		if !DispatcherMayBind(w) {
			fmt.Fprintf(warn, "walkie start: warning: the %s dispatcher is not running now, so the group is made before it joins the Announcement\n", w.Dispatcher)
			return nil
		}
		if !BindWaitNow().Before(deadline) {
			return ErrDispatcherNotBound
		}
		if err := BindWaitSleep(ctx, bindWaitEvery); err != nil {
			return err
		}
	}
}
