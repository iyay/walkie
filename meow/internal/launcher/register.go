package launcher

import (
	"context"
	"fmt"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// WaitRegistered waits for the session a managed launch started to register itself. Only a
// session that recorded this workspace and this role counts, so a stale session is never taken
// for the new agent.
func WaitRegistered(c *clienv.Env, ctx context.Context, workspaceID, harness, role string, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	// The launch may be one an earlier run started, so the moment comes from the record, not
	// from this run. A record from before the moment was saved falls back to the launch's
	// own process start.
	var since int64
	if w, err := workspaces.LoadIn(c.Dir, workspaceID); err == nil {
		since = w.DispatcherLaunched
		if since == 0 {
			since = w.DispatcherStart
		}
	}
	for {
		for n := 1; n <= statedir.MaxSession; n++ {
			d := c.SessionDir(n)
			if strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != workspaceID {
				continue
			}
			if statedir.SessionRole(d) != role {
				continue
			}
			if strings.TrimSpace(statedir.SessionFile(d, "harness")) != harness {
				continue
			}
			if strings.TrimSpace(statedir.SessionFile(d, "group")) == "" {
				continue
			}
			if !startedFor(d, since) {
				continue
			}
			return n, nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("the %s did not register within %s", role, timeout)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// launchSlack is how long before a launch began its agent may have started: the launch moment
// is saved just before the terminal runs the command, and clocks round to whole seconds.
const launchSlack = 5

// startedFor says whether the harness of session folder d belongs to a launch that began at
// since. A session with no process on record never counts. With no moment known at all, a
// session counts only while its harness is proven to run. An OpenCode session always counts:
// its recorded process is the shared service, which says nothing about this launch.
func startedFor(d string, since int64) bool {
	// OpenCode's recorded process is its shared service, so a session there matches as before.
	if workspaces.SharedHarnessProcess(d) {
		return true
	}
	rec, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return false
	}
	if since == 0 {
		alive, _ := ownership.State(rec)
		return alive
	}
	return rec.Start >= since-launchSlack
}
