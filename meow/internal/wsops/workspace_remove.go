package wsops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// removeOptions are the flags of `walkie workspace remove`.
type removeOptions struct {
	// Workspace is the id to remove. Empty means the workspace of this folder.
	Workspace string
	// Yes says the user wants the removal to run, not only the listing.
	Yes bool
}

// ParseRemoveArgs reads the flags. ok is false for anything it does not know, so the caller
// prints the usage.
func ParseRemoveArgs(args []string) (opts removeOptions, ok bool) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--workspace" && i+1 < len(args):
			i++
			opts.Workspace = args[i]
		case args[i] == "--yes":
			opts.Yes = true
		default:
			return removeOptions{}, false
		}
	}
	return opts, true
}

// RemoveWorkspace ends the workspace in a fixed order. It stops at the first step that fails
// and keeps the record with its mark, so the next run goes on from there. Sessions that already
// ended are no longer bound, so a retry never ends one twice.
func RemoveWorkspace(c *clienv.Env, ctx context.Context, ws workspaces.Workspace, bound []int, caller int) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(c.Err, "walkie workspace remove: "+format+"\n", a...)
		return 1
	}
	// The mark goes first: from here on no start, agent or phone group can join.
	if !ws.Removing {
		// The marked record is the one used from here: a phone group may have joined it since
		// the caller read it, and that group must be left too.
		cur, err := workspaces.Update(c.Dir, ws.ID, func(w *workspaces.Workspace) { w.Removing = true })
		if err != nil {
			return fail("cannot mark %s as being removed, so nothing removed: %v", ws.ID, err)
		}
		ws = cur
	}
	// Each bound session leaves its own group when it closes, so those are not left again below.
	owned := map[string]bool{}
	for _, n := range bound {
		if g := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "group")); g != "" {
			owned[g] = true
		}
	}
	for _, n := range bound {
		if n == caller {
			continue
		}
		// The guard read this screen before the watcher stopped, so a message could still have
		// started a turn. Stop the watcher first, then look again: nothing new can arrive now.
		d := c.SessionDir(n)
		// EndSession prints this line when it stops the watcher, so print it here instead.
		if msg := clienv.StopSessionAt(c, d, n); strings.HasSuffix(msg, " stopped") {
			fmt.Fprintln(c.Out, msg)
		}
		if work, _ := terminals.PaneWorkOf(ctx, d); work {
			return fail("session #%d started work; resume its watcher from that agent, then run this again", n)
		}
		if EndSession(c, ctx, n, clienv.LeaveGroup) != 0 {
			return fail("session #%d did not close; run this again to go on", n)
		}
	}
	if err := leaveListedGroups(c, ctx, ws, owned); err != nil {
		return fail("%v; run this again to go on", err)
	}
	// A free group parked in the community would stay on the phone once the community is gone,
	// with no start left to take it, so it is left now.
	if ws.Community != "" {
		if err := c.Ensure(ctx); err != nil {
			return fail("%v; run this again to go on", err)
		}
		resp, why := c.AskText(wire.Request{Cmd: "parkedleave", To: ws.Community})
		if !resp.OK {
			return fail("%s; run this again to go on", why)
		}
		for _, g := range strings.Fields(resp.Status) {
			fmt.Fprintf(c.Out, "left the parked group %s\n", g)
		}
	}
	// The community has no members of its own, so leaving the Announcement after every other
	// group should take the community away too.
	if ws.Announcement != "" {
		if err := c.Ensure(ctx); err != nil {
			return fail("%v; run this again to go on", err)
		}
		if left, why := c.AskText(wire.Request{Cmd: "leave", To: ws.Announcement}); !left.OK {
			return fail("WhatsApp did not let the account leave the Announcement: %s. To go on, deactivate the community on the phone, then run this again", why)
		}
		fmt.Fprintf(c.Out, "left the Announcement %s\n", ws.Announcement)
	}
	// The caller goes last, so a dispatcher can still report until the Announcement is gone.
	if caller != 0 && EndSession(c, ctx, caller, clienv.LeaveGroup) != 0 {
		return fail("this shell's session #%d did not close; run this again to go on", caller)
	}
	path, err := workspaces.PathIn(c.Dir, ws.ID)
	if err != nil {
		return fail("%v", err)
	}
	// The locks go before the record, so a failure here still leaves the record for a retry.
	for _, p := range []string{path + ".lock", path + ".launch.lock", path} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fail("cannot remove the record or its locks (%s): %v", filepath.Base(p), err)
		}
	}
	fmt.Fprintf(c.Out, "workspace %s removed\n", ws.ID)
	return 0
}

// leaveListedGroups leaves each group in the record that no bound session owned and that is
// still live, such as a phone group whose agent never came. A group already left, or one walkie
// never made, is done: asking again would only send one more chat delete. A pending record goes
// once its group is done, so no later text to that group looks for the removed workspace.
func leaveListedGroups(c *clienv.Env, ctx context.Context, ws workspaces.Workspace, owned map[string]bool) error {
	live, _, err := clienv.GroupsIn(c.Dir)
	if err != nil {
		return fmt.Errorf("cannot read state/groups: %w", err)
	}
	for _, g := range ws.Groups {
		if owned[g] || !whatsapp.GroupIDPattern.MatchString(g) {
			continue
		}
		if live[g] {
			if err := c.Ensure(ctx); err != nil {
				return err
			}
			if left, why := c.AskText(wire.Request{Cmd: "leave", To: g}); !left.OK {
				return fmt.Errorf("WhatsApp did not let the account leave %s: %s", g, why)
			}
			fmt.Fprintf(c.Out, "left the group %s\n", g)
		}
		if err := chatgroups.DropPendingGroup(c.Dir, g); err != nil {
			return fmt.Errorf("cannot remove the pending record of %s: %w", g, err)
		}
	}
	return nil
}

// ActiveSessions names every bound session other than the caller's whose agent is at work on
// screen. Closing an idle one only takes its group: the agent keeps running in its terminal.
// A watcher or a live owner alone does not count, so an agent that sits at its prompt never
// blocks the removal.
func ActiveSessions(c *clienv.Env, ctx context.Context, bound []int, caller int) []string {
	var lines []string
	for _, n := range bound {
		if n == caller {
			continue
		}
		if work, why := terminals.PaneWorkOf(ctx, c.SessionDir(n)); work {
			lines = append(lines, fmt.Sprintf("session #%d is working: %s", n, why))
		}
	}
	return lines
}

// ResolveRemoveWorkspace finds the workspace to remove: the one named by --workspace, else the
// one of this folder. It only reads. A non-zero code means the reason is already printed.
func ResolveRemoveWorkspace(c *clienv.Env, id string) (workspaces.Workspace, int) {
	named := id != ""
	if !named {
		dir, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(c.Err, "walkie workspace remove: %v\n", err)
			return workspaces.Workspace{}, 1
		}
		here, err := workspaces.For(dir)
		if err != nil {
			fmt.Fprintf(c.Err, "walkie workspace remove: no workspace record for %s: %v\n", dir, err)
			return workspaces.Workspace{}, 1
		}
		id = here.ID
	} else if !workspaces.IDPattern.MatchString(id) {
		fmt.Fprintf(c.Err, "walkie workspace remove: bad workspace id %q\n", id)
		return workspaces.Workspace{}, 1
	}
	ws, err := workspaces.LoadIn(c.Dir, id)
	switch {
	case err == nil:
		return ws, 0
	case os.IsNotExist(err) && named:
		fmt.Fprintf(c.Err, "walkie workspace remove: unknown workspace %s\n", id)
	case os.IsNotExist(err):
		fmt.Fprintf(c.Err, "walkie workspace remove: no workspace record for this folder (%s)\n", id)
	default:
		// A record that cannot be read may still name a community and an Announcement, so
		// nothing is guessed from it and nothing is removed.
		fmt.Fprintf(c.Err, "walkie workspace remove: the record of %s is unreadable, nothing removed: %v\n", id, err)
	}
	return workspaces.Workspace{}, 1
}

// BoundSessions returns the number of every session whose workspace file names the workspace,
// lowest first.
func BoundSessions(c *clienv.Env, id string) []int {
	var out []int
	for n := 1; n <= statedir.MaxSession; n++ {
		if strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), workspaces.File)) == id {
			out = append(out, n)
		}
	}
	return out
}

// PrintRemoveListing names the workspace, what WhatsApp holds for it, and each bound session
// with the one fact the guard judges it by: whether its agent is at work on screen.
func PrintRemoveListing(c *clienv.Env, ctx context.Context, ws workspaces.Workspace, sessions []int) {
	fmt.Fprintf(c.Out, "workspace %s %s\n", ws.ID, ws.Name)
	if ws.Community != "" {
		fmt.Fprintf(c.Out, "community %s\n", ws.Community)
	}
	if ws.Announcement != "" {
		fmt.Fprintf(c.Out, "announcement %s\n", ws.Announcement)
	}
	for _, g := range ws.Groups {
		fmt.Fprintf(c.Out, "group %s\n", g)
	}
	if len(sessions) == 0 {
		fmt.Fprintln(c.Out, "no session is bound to this workspace")
		return
	}
	for _, n := range sessions {
		state := "idle"
		work, why := terminals.PaneWorkOf(ctx, c.SessionDir(n))
		if work {
			state = "working"
		}
		fmt.Fprintf(c.Out, "session #%d: %s: %s\n", n, state, why)
	}
}
