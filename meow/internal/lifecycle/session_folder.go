package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// TakeResult is what one attempt at a session number ended in.
type TakeResult int

const (
	NumberTaken   TakeResult = iota // another session holds this number
	NumberRefused                   // the folder was made but the session gave up
	NumberStarted
)

// FreeDead clears a dead session's folder so its number can be taken. The rename is atomic,
// so when two starts race for the same dead number only one moves the folder away.
func FreeDead(c *clienv.Env, ctx context.Context, n int) error {
	d := c.SessionDir(n)
	// The folder is renamed below, so the process it recorded is read while it is still there.
	proc := ownership.SessionProcess(d)
	old := filepath.Join(c.SessionsDir(), fmt.Sprintf(".old-%d-%d", n, os.Getpid()))
	// The group id is written down before the folder moves. If this process dies after the
	// rename, the id is still in orphan-groups, where prune all --yes finds it.
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	if group != "" && chatgroups.WorkspaceAnnouncement(c.Dir, group) {
		group = ""
	}
	if group != "" {
		if err := workspaces.AddOrphanGroup(c.Dir, group); err != nil {
			fmt.Fprintf(c.Err, "warning: cannot record group %s before freeing session #%d: %v\n", group, n, err)
		}
	}
	if err := os.Rename(d, old); err != nil {
		// The session is still where it was, so its group is not an orphan. A folder that
		// is already gone was moved by a racing start, which now owns the group.
		if group != "" && !errors.Is(err, os.ErrNotExist) {
			RemoveOrphanGroups(c.Dir, []string{group})
		}
		return err
	}
	// A dead dispatcher's binding goes with it, so the next owner of the number is not
	// mistaken for it.
	// A worker leaves its number in the worker list, or a later session on that number would
	// be shown as this workspace's worker.
	if ws := strings.TrimSpace(statedir.SessionFile(old, workspaces.File)); ws != "" && !statedir.IsDispatcherRole(old) {
		if err := wsops.ForgetSessionEntry(c.Dir, ws, n, proc); err != nil {
			fmt.Fprintf(c.Err, "warning: workspace %s still names old session #%d as a worker: %v\n", ws, n, err)
		}
	}
	if ws := strings.TrimSpace(statedir.SessionFile(old, workspaces.File)); ws != "" && statedir.IsDispatcherRole(old) {
		workspaces.Update(c.Dir, ws, func(w *workspaces.Workspace) {
			if w.DispatcherSession == n {
				// The folder is gone, but the agent keeps running: the process read above is
				// the one the next init must still see.
				if proc.Pid > 0 && proc.Start != 0 {
					w.DispatcherPID, w.DispatcherStart = proc.Pid, proc.Start
				}
				w.ForgetDispatcherBinding(n)
			}
		})
	}
	// The group is parked after the rest is cleared. A park that did not happen keeps the id
	// in orphan-groups, where prune all --yes leaves the group later. The daemon can also park
	// the group and still answer an error, or answer too late: the parked list tells, and a
	// parked group must not stay in orphan-groups.
	if group != "" {
		park := wire.Request{Cmd: "park", To: group, Parts: map[string]string{"pin": strings.TrimSpace(statedir.SessionFile(old, "status-id"))}}
		parked, err := c.Ask(park)
		done := err == nil && parked.OK
		if !done {
			done, _ = parking.HasParked(c.Dir, group)
		}
		if done {
			RemoveOrphanGroups(c.Dir, []string{group})
		}
	}
	// Every file goes, whatever wrote it, so the folder itself can go too.
	if entries, err := os.ReadDir(old); err == nil {
		for _, e := range entries {
			if e.Type().IsRegular() {
				os.Remove(filepath.Join(old, e.Name()))
			}
		}
	}
	os.Remove(old)
	return nil
}

// DropOldClaims removes claim folders older than a day: a claim only guards one delivery.
func DropOldClaims(c *clienv.Env) {
	dir := filepath.Join(c.Dir, "claimed")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.IsDir() {
			continue
		}
		if time.Since(info.ModTime()) > 24*time.Hour {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// RecordPath keeps the PATH of whoever started or resumed the session. The daemon may run
// with a short PATH, so a wake from WhatsApp uses this one to find the harness program.
func RecordPath(d string) error {
	return statedir.WriteFile(filepath.Join(d, "path"), os.Getenv("PATH")+"\n")
}

// NotePath records this shell's PATH for session d, unless this resume runs on its behalf:
// then the PATH the session saved is the one a later wake must use.
func NotePath(c *clienv.Env, d string) {
	if !c.OnBehalf {
		RecordPath(d)
	}
}

// RemoveFiles drops the named files of a folder; missing ones are fine.
func RemoveFiles(dir string, names ...string) {
	for _, name := range names {
		os.Remove(filepath.Join(dir, name))
	}
}

// ClearPauseMarks takes the stop and idle marks away, so a waiter that holds the session wakes
// and a watcher started later does not stop on its first poll. Seen goes forward too: a session
// paused for long reads as dead otherwise.
func ClearPauseMarks(c *clienv.Env, n int) error {
	d := c.SessionDir(n)
	for _, mark := range []string{"stop", "idle"} {
		if err := os.Remove(filepath.Join(d, mark)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	clienv.TouchSeen(d)
	NotePath(c, d)
	return nil
}
