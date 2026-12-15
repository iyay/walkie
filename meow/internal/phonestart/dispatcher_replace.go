package phonestart

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// ReplaceLiveDispatcher ends dispatcher session n and saves the new harness, all under the
// workspace launch lock so no other start can launch in between. The agent is stopped first
// through the guarded agent stop, which only stops the terminal on record with its recorded
// process. Then its session is closed. The new harness is saved only once four things hold:
// the stop and close worked, the record names no dispatcher, the session is gone, and the
// backend no longer sees the old terminal. A dispatcher with no terminal on record is refused
// before anything stops, since walkie could not prove it ended. Any failure keeps the old choice.
func ReplaceLiveDispatcher(c *clienv.Env, ctx context.Context, id, harness string, n int) int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(c.Err, "walkie start: dispatcher not replaced: "+format+"\n", args...)
		return 1
	}
	unlock, err := wsops.LockWorkspaceLaunch(ctx, c.Dir, id)
	if err != nil {
		return fail("%v", err)
	}
	defer unlock()
	w, err := workspaces.LoadIn(c.Dir, id)
	if err != nil {
		return fail("%v", err)
	}
	// Another start may have made the same change while this one waited.
	if w.Dispatcher == harness {
		return 0
	}
	if w.DispatcherSession != n {
		AskReplace(c, w, harness)
		return 4
	}
	terminal, saved := w.DispatcherTerminal, w.DispatcherPlace
	// With no terminal on record walkie has nothing it can stop and check, and a close never
	// ends the harness, so the old dispatcher could keep running beside the new one.
	if terminal == "" {
		return fail("dispatcher #%d has no terminal walkie can stop; end it by hand, then start again", n)
	}
	if resp, why := c.AskText(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": strconv.Itoa(n)}}); !resp.OK {
		return fail("%s", why)
	}
	// Close writes its progress lines to stdout; here they go to stderr, since stdout carries
	// only the session number.
	quiet := *c
	quiet.Out = c.Err
	if wsops.EndSession(&quiet, ctx, n, clienv.LeaveGroup) != 0 {
		return fail("session #%d stopped but did not close", n)
	}
	after, err := workspaces.LoadIn(c.Dir, id)
	if err != nil {
		return fail("%v", err)
	}
	if after.DispatcherSession != 0 || after.DispatcherTerminal != "" || c.SessionExists(n) {
		return fail("the record still names a dispatcher")
	}
	dest, err := terminals.LoadPlaceIn(c.Dir, id)
	if err != nil {
		return fail("cannot check terminal %s: %v", terminal, err)
	}
	backend, place, err := terminals.LaunchTerminal(saved, dest, id)
	if err != nil {
		return fail("cannot check terminal %s: %v", terminal, err)
	}
	ready, err := backend.Ready(ctx, place, terminal)
	if err != nil {
		return fail("cannot check terminal %s: %v", terminal, err)
	}
	if ready {
		return fail("the backend still sees terminal %s", terminal)
	}
	if _, err := wsops.ReplaceDispatcher(c.Dir, id, harness, time.Now()); err != nil {
		return fail("%v", err)
	}
	return 0
}
