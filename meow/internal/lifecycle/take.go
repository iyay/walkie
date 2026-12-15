package lifecycle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// Take makes session n's folder and everything the session needs. A session that cannot get
// its group gives the folder back, so no half session ever looks live.
// join is a workspace this fresh start joins as a worker, or "". self makes the session the
// workspace dispatcher instead.
func Take(c *clienv.Env, ctx context.Context, n int, label string, ident harnessrt.Identity, model, join string, self bool) TakeResult {
	d := c.SessionDir(n)
	if err := os.Mkdir(d, 0700); err != nil {
		return NumberTaken
	}
	giveUp := func() TakeResult {
		wsops.ClearWorkerSession(c.Dir, n)
		RemoveFiles(d, "label", "project", "name", "thinking", "seen", "sent-ids", "inbox-cursor", "harness", "harness-id", "codex-home", "owner", "harness-pid", "pane", "path", "link", "group", "group-name", "workspace", "role", "start-dir", "model", "runs-in", workspaces.LaunchFile)
		os.Remove(d)
		return NumberRefused
	}
	// Queued wake markers of a dead session never belong to the new one, so they go.
	clienv.DropWakeMarkers(c, n)
	if err := statedir.WriteFile(filepath.Join(d, "label"), label+"\n"); err != nil {
		return giveUp()
	}
	// Save the project so later commands use this session's choice.
	if err := statedir.WriteFile(filepath.Join(d, "project"), label+"\n"); err != nil {
		return giveUp()
	}
	// The word is written here, in a folder this start just made, so nothing else writes over it.
	// Only a /rename from WhatsApp changes it later.
	if word := PickName(c, chatgroups.SessionWords); word != "" {
		if err := statedir.WriteFile(filepath.Join(d, "name"), word+"\n"); err != nil {
			return giveUp()
		}
	}
	// A managed launch handed this process its workspace and role, so the session records them
	// instead of guessing from a folder. An unknown workspace stops the start: an agent never
	// runs against a record that is not there.
	ws, role := strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE")), statedir.CanonicalRole(os.Getenv("WALKIE_ROLE"))
	// A fresh start in a workspace's folder joins it the way a worker launch would.
	if ws == "" && join != "" {
		ws, role = join, "worker"
	}
	// No live dispatcher is there, so this start takes the role, even when walkie could not
	// prove it launched this agent.
	if self && ws != "" {
		role = "dispatcher"
	}
	if ws != "" {
		w, err := wsops.BindWorkspaceID(c, n, ws)
		if err != nil {
			fmt.Fprintln(c.Err, err)
			return giveUp()
		}
		if role != "" {
			if err := statedir.WriteFile(filepath.Join(d, statedir.RoleFile), role+"\n"); err != nil {
				return giveUp()
			}
			// The worker's own registration is what proves which session the launch started,
			// so a later stop can name it instead of any session that once held the role.
			if role == "worker" {
				// The session keeps its own launch token, so a later start of the same agent
				// finds this session even after the workspace record dropped its entry.
				if launch := workspaces.EnvLaunch(); launch != "" {
					if err := statedir.WriteFile(filepath.Join(d, workspaces.LaunchFile), launch+"\n"); err != nil {
						return giveUp()
					}
				}
				if err := wsops.RecordWorker(c.Dir, w.ID, workspaces.EnvLaunch(), n); err != nil {
					fmt.Fprintf(c.Err, "session #%d: cannot record this worker on workspace %s: %v\n", n, w.ID, err)
					return giveUp()
				}
			}
		}
	}
	// The inbox is read from here on, so a new session never gets older replies.
	cursor := int64(0)
	if st, err := os.Stat(filepath.Join(c.Dir, "inbox.jsonl")); err == nil {
		cursor = st.Size()
	}
	if err := statedir.WriteFile(filepath.Join(d, "inbox-cursor"), strconv.FormatInt(cursor, 10)+"\n"); err != nil {
		return giveUp()
	}
	if err := statedir.WriteFile(filepath.Join(d, "sent-ids"), ""); err != nil {
		return giveUp()
	}
	// The harness and its own name for this session: a later command, and a hook, reads them
	// here instead of guessing from whatever shell happens to run it.
	if err := statedir.WriteFile(filepath.Join(d, "harness"), ident.Name+"\n"); err != nil {
		return giveUp()
	}
	if ident.ID != "" {
		if err := statedir.WriteFile(filepath.Join(d, "harness-id"), ident.ID+"\n"); err != nil {
			return giveUp()
		}
	}
	// A Codex thread lives in one Codex home; record it now, while this is the thread's shell.
	if ident.Name == "Codex" && ident.ID != "" {
		harnessrt.BindCodexHome(d)
	} else if ident.ID != "" && harnessrt.ProcessOwned(ident.Name) {
		// Any other harness but OpenCode is tied to the process that runs it now, so a later
		// start can tell whether this session's owner has stopped.
		harnessrt.RecordOwner(d, ident.Name)
	}
	// Every harness gets its process recorded, so the daemon can tell a peer request's real
	// sender. Without one the session still works, but it can send no peer requests.
	if !terminals.RecordHarnessPID(d, ident.Name) {
		fmt.Fprintf(c.Err, "warning: cannot find the %s process; this session cannot send peer requests\n", ident.Name)
	}
	if err := RecordPath(d); err != nil {
		return giveUp()
	}
	clienv.TouchSeen(d)
	// The record takes this session's process and pane, which were written just above, so the
	// bind below finds it as the dispatcher and the Announcement goes to it, not a new group.
	if ws := strings.TrimSpace(statedir.SessionFile(d, workspaces.File)); self && ws != "" {
		warn, err := wsops.TakeOverDispatcher(ctx, terminals.RealTermRun, c.Dir, ws, n)
		if warn != "" {
			fmt.Fprintf(c.Err, "warning: session #%d: %s\n", n, warn)
		}
		if err != nil {
			fmt.Fprintf(c.Err, "session #%d: cannot become the dispatcher of workspace %s: %v\n", n, ws, err)
			return giveUp()
		}
	}
	if err := MakeGroup(c, ctx, n, label, d, ident, model); err != nil {
		fmt.Fprintln(c.Err, err)
		return giveUp()
	}
	// The group has its name now, even one adopted from the phone, so the pane and the harness
	// take it once. The pane this start wrote does not count as a second change.
	clienv.NameSession(c, n)
	// The first workspace start inside Rex names the space later launches open their tabs in.
	// The session works without it, so a failure is only reported.
	if err := terminals.ClaimRexSpace(ctx, terminals.RealTermRun, c.Dir, n); err != nil {
		fmt.Fprintf(c.Err, "warning: session #%d: cannot save this workspace's Rex space: %v\n", n, err)
	}
	return NumberStarted
}

// RebindAsDispatcher makes an already-bound session the workspace dispatcher. Its worker group
// is parked the way close parks one, so a later start can take it. Then it joins the
// Announcement the way a fresh dispatcher start does.
func RebindAsDispatcher(c *clienv.Env, ctx context.Context, n int, label string, ident harnessrt.Identity, model string) int {
	d := c.SessionDir(n)
	ws := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if ws == "" {
		return 0
	}
	// The choice was made for the workspace of the folder this start runs in. A session bound
	// to another workspace stays a worker there, so that workspace keeps its own dispatcher.
	if cwd, err := os.Getwd(); err != nil {
		return 0
	} else if here, err := workspaces.For(cwd); err != nil || here.ID != ws {
		// The agent asked for a dispatcher here, so say why it did not get one.
		fmt.Fprintf(c.Err, "session #%d stays a worker of its own workspace; no dispatcher was taken for this folder\n", n)
		return 0
	}
	if group := strings.TrimSpace(statedir.SessionFile(d, "group")); group != "" && !chatgroups.WorkspaceAnnouncement(c.Dir, group) {
		park := wire.Request{Cmd: "park", To: group, Parts: map[string]string{"pin": strings.TrimSpace(statedir.SessionFile(d, "status-id"))}}
		if resp, why := c.AskText(park); !resp.OK {
			fmt.Fprintf(c.Err, "session #%d: cannot become the dispatcher: its group was not parked: %s\n", n, why)
			return 1
		}
		// The parked group now waits for another start. If a step below fails, the session must
		// not still point at it.
		RemoveFiles(d, "group")
	}
	warn, err := wsops.TakeOverDispatcher(ctx, terminals.RealTermRun, c.Dir, ws, n)
	if warn != "" {
		fmt.Fprintf(c.Err, "warning: session #%d: %s\n", n, warn)
	}
	if err != nil {
		fmt.Fprintf(c.Err, "session #%d: cannot become the dispatcher of workspace %s: %v\n", n, ws, err)
		return 1
	}
	if err := MakeGroup(c, ctx, n, label, d, ident, model); err != nil {
		fmt.Fprintln(c.Err, err)
		return 1
	}
	clienv.NameSession(c, n)
	return 0
}
