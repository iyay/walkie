package wsops

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/orderbook"
	"walkie/internal/ownership"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// EndSession stops the watcher, parks or leaves the group as end says, and forgets the session
// only when all of that worked. Anything less leaves the session for a retry, so a number is
// never freed while its group is still on the phone.
func EndSession(c *clienv.Env, ctx context.Context, n int, end clienv.GroupEnd) int {
	return EndSessionAt(c, ctx, n, c.SessionDir(n), end)
}

// EndHeld gives session n's held answers their ✅ before the session goes for good: no turn
// end comes for them once it is gone. A session with nothing held asks nothing, so it ends as
// before, even with no daemon. When the daemon cannot mark them, the error stops the end, so
// the held file is never removed while its items still wait.
func EndHeld(c *clienv.Env, ctx context.Context, n int) error {
	if len(orderbook.ReadHeld(c.Dir, n)) == 0 {
		return nil
	}
	if err := c.Ensure(ctx); err != nil {
		return fmt.Errorf("its held answers cannot get their ✅: %w", err)
	}
	if resp, why := c.AskText(wire.Request{Cmd: "endheld", To: strconv.Itoa(n)}); !resp.OK {
		return fmt.Errorf("its held answers cannot get their ✅: %s", why)
	}
	return nil
}

// EndSessionAt is EndSession for a folder the caller already claimed by renaming it, so the
// folder it removes is the one the caller checked.
func EndSessionAt(c *clienv.Env, ctx context.Context, n int, d string, end clienv.GroupEnd) int {
	// A dispatcher detaches its Announcement binding here: the group and its community stay,
	// since they belong to the workspace, not to this session.
	dispatcher := statedir.IsDispatcherRole(d)
	if dispatcher {
		if err := DetachDispatcherAt(c.Dir, n, d); err != nil {
			fmt.Fprintf(c.Out, "session #%d: NOT CLOSED: cannot detach its dispatcher binding: %v\n", n, err)
			return 1
		}
	}
	// The watcher goes first: nothing may pick up a reply while the group is closing.
	if msg := clienv.StopSessionAt(c, d, n); strings.HasSuffix(msg, " stopped") {
		fmt.Fprintln(c.Out, msg)
	}
	// A caller that renamed the folder ran EndHeld before its rename: the daemon reads held
	// answers from the session's own folder. A gone group skips it: that cleanup runs inside
	// the daemon, which must not ask itself.
	if end != clienv.GroupGone && d == c.SessionDir(n) {
		if err := EndHeld(c, ctx, n); err != nil {
			fmt.Fprintf(c.Out, "session #%d: NOT CLOSED: %v\n", n, err)
			return 1
		}
	}
	// A dispatcher's group is the Announcement, which the workspace keeps, so it is not left.
	if group := strings.TrimSpace(statedir.SessionFile(d, "group")); end != clienv.GroupGone && group != "" && !chatgroups.WorkspaceAnnouncement(c.Dir, group) {
		if err := c.Ensure(ctx); err != nil {
			fmt.Fprintf(c.Out, "session #%d: NOT CLOSED: %v\n", n, err)
			return 1
		}
		req := wire.Request{Cmd: "leave", To: group}
		// A close that keeps its chat wrote its last line there for the user to read, so it
		// leaves, whatever the caller asked for.
		if c.KeepChat {
			req.Parts = map[string]string{"keep-chat": "yes"}
		} else if end == clienv.ParkGroup {
			req = wire.Request{Cmd: "park", To: group, Parts: map[string]string{"pin": strings.TrimSpace(statedir.SessionFile(d, "status-id"))}}
		}
		// A close cut short after the park leaves the folder behind. The daemon never leaves a
		// parked group, so that session ends with no leave and its group stays parked. A list
		// nobody can read proves nothing, so the leave goes as before and the daemon decides.
		if parked, err := parking.HasParked(c.Dir, group); req.Cmd == "leave" && err == nil && parked {
			fmt.Fprintf(c.Out, "session #%d: its group is already parked; nothing to leave\n", n)
		} else {
			resp, why := c.AskText(req)
			if !resp.OK {
				fmt.Fprintf(c.Out, "session #%d: NOT CLOSED: %s\n", n, why)
				return 1
			}
			// The daemon may fall back to a leave, so the line says what really happened.
			if req.Cmd == "park" && strings.HasPrefix(resp.Status, "parked") {
				fmt.Fprintf(c.Out, "session #%d: parked its group\n", n)
			} else {
				fmt.Fprintf(c.Out, "session #%d: left its group\n", n)
			}
		}
	}
	if dispatcher {
		// The community and Announcement are the workspace's, so nothing here leaves them.
		fmt.Fprintf(c.Out, "session #%d: detached from Announcement; the group stays\n", n)
	}
	ws := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	// The folder goes below, so the process it recorded is read while it is still there.
	proc := ownership.SessionProcess(d)
	// The delivery records stop a reply from being handed over twice, so they live as long as
	// the session. Once the folder is gone a start can take this number and write its own
	// records, so they are set aside now, while this close still owns the number.
	aside := clienv.SetDeliveryAside(c, n, d)
	// The folder is the session's identity and its claim on the number, so both go together.
	// A folder that stays keeps the number reserved, and the user must hear about it.
	if err := os.RemoveAll(d); err != nil {
		clienv.RestoreDeliveryAside(c, n, aside)
		fmt.Fprintf(c.Out, "session #%d: NOT CLOSED: cannot forget the session: %v\n", n, err)
		return 1
	}
	clienv.DropDeliveryAside(c, n, aside)
	// A caller that claimed the folder by renaming it no longer holds the number: a start may
	// have taken it while this removal ran. The cleanup below names the number, so it stops
	// when another session already owns it.
	if d != c.SessionDir(n) {
		if _, err := os.Stat(c.SessionDir(n)); err == nil {
			return 0
		}
	}
	clienv.DropWakeMarkers(c, n)
	// The number is free now, so the workspace's worker list must stop naming it.
	if ws != "" {
		if err := ForgetSessionEntry(c.Dir, ws, n, proc); err != nil {
			fmt.Fprintf(c.Out, "session #%d: warning: workspace %s still names this session as a worker: %v\n", n, ws, err)
		}
	}
	return 0
}
