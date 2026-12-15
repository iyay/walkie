package lifecycle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// PruneClass is what prune knows about one session.
type PruneClass int

const (
	PruneLive PruneClass = iota
	PruneUnknown
	PruneDead
)

// NotMadeRefusal is what the daemon answers to a leave for a group it has no record of. Prune
// reads it to tell a refusal that can never pass from one that may pass later.
const NotMadeRefusal = "not a group walkie made"

// RemoveOrphanGroups drops every copy of the given ids from orphan-groups and removes the file
// when nothing is left. It reads under the lock, so an id added since prune last looked stays.
func RemoveOrphanGroups(dir string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	unlock, err := workspaces.LockOrphanGroups(dir)
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(dir, "orphan-groups")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	gone := make(map[string]bool, len(ids))
	for _, id := range ids {
		gone[id] = true
	}
	var kept []string
	for _, id := range strings.Fields(string(data)) {
		if !gone[id] {
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		return os.Remove(path)
	}
	return statedir.WriteFile(path, strings.Join(kept, "\n")+"\n")
}

// Prune lists the sessions that can never run again and removes them when asked. It is the one
// cleanup command: it replaced clean, so a leftover has one place to go and no number has to be
// named first.

func Prune(c *clienv.Env, ctx context.Context, args []string) int {
	all, yes := false, false
	for _, a := range args {
		switch a {
		case "all":
			all = true
		case "--yes":
			yes = true
		default:
			fmt.Fprint(c.Err, "usage: walkie prune [all] [--yes]\n")
			return 2
		}
	}
	// A dispatcher or worker shell prunes only its own workspace. The steps that belong to the
	// whole machine stay for an unscoped prune, since they cannot tell which workspace they reach.
	scope := harnessrt.CallerScope(c)
	if scope.Scoped() && all && scope.Role != "dispatcher" {
		fmt.Fprintln(c.Err, "walkie prune all: a worker may not act on its whole workspace; name the session.")
		return 2
	}
	if !scope.Scoped() {
		// A failed or interrupted removal may have left a folder under a private name. Put it
		// back before the scan, so its number and group stay reachable for a retry.
		RestoreStaleClaims(c)
		// A worker group whose start died goes to orphan-groups first, so the leave below finds it.
		wsops.SweepAllStrandedGroups(c.Dir, c.Out, c.Err)
	}
	targets, ok := Targets(c, []string{"all"})
	if !ok {
		return 2
	}
	if scope.Scoped() {
		var keep []int
		for _, n := range targets {
			if scope.Refusal(c, n) != "" {
				continue
			}
			// all never takes the caller's own sessions, the same as close all, and says so.
			if all && scope.Own[n] {
				fmt.Fprintln(c.Out, SkippedOwn(n))
				continue
			}
			keep = append(keep, n)
		}
		targets = keep
	}
	rc := 0
	listed, deadCount := 0, 0
	for _, n := range targets {
		before := ScanOf(c, n)
		class, reason := PruneState(c, n)
		dead := class == PruneDead
		if !all && !dead {
			// A record walkie cannot check is named, so a person can look at it. A live
			// session stays quiet.
			if class == PruneUnknown {
				d := c.SessionDir(n)
				harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
				if harness == "" {
					harness = "no harness"
				}
				fmt.Fprintf(c.Out, "session #%d: %s, %s; kept\n", n, harness, reason)
				listed++
			}
			continue
		}
		d := c.SessionDir(n)
		harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
		if harness == "" {
			harness = "no harness"
		}
		listed++
		if !dead && !(all && yes) {
			fmt.Fprintf(c.Out, "session #%d: %s, %s; kept\n", n, harness, reason)
			continue
		}
		if !yes {
			deadCount++
			fmt.Fprintf(c.Out, "session #%d: %s, %s; would remove\n", n, harness, reason)
			continue
		}
		// The scan and the removal are not one step. Rename the folder to a private name
		// first, so a start or a takeover can no longer put another session on this path; the
		// removal then acts on the folder the scan proved dead, never on whatever holds the
		// number now.
		PruneBeforeRemove(n)
		if before != ScanOf(c, n) {
			fmt.Fprintf(c.Out, "session #%d: changed since the scan; kept\n", n)
			continue
		}
		// The daemon reads held answers from the session's own folder, so they get their ✅
		// before the rename below takes the folder off that path.
		if err := wsops.EndHeld(c, ctx, n); err != nil {
			fmt.Fprintf(c.Out, "session #%d: NOT CLOSED: %v\n", n, err)
			rc = 1
			continue
		}
		claimed := filepath.Join(c.SessionsDir(), fmt.Sprintf(".prune-%d-%d", n, os.Getpid()))
		if err := os.Rename(c.SessionDir(n), claimed); err != nil {
			if os.IsNotExist(err) {
				fmt.Fprintf(c.Out, "session #%d: changed since the scan; kept\n", n)
			} else {
				fmt.Fprintf(c.Out, "session #%d: cannot claim its folder: %v\n", n, err)
				rc = 1
			}
			continue
		}
		if before.ID == (clienv.FolderID{}) || before != ScanOfPath(c, claimed) {
			RestoreClaim(c, n, claimed)
			fmt.Fprintf(c.Out, "session #%d: changed since the scan; kept\n", n)
			continue
		}
		PruneAfterClaim(n)
		if code := wsops.EndSessionAt(c, ctx, n, claimed, clienv.LeaveGroup); code != 0 {
			RestoreClaim(c, n, claimed)
			rc = 1
			continue
		}
		fmt.Fprintf(c.Out, "session #%d: %s, %s; removed\n", n, harness, reason)
	}
	switch {
	case listed == 0:
		fmt.Fprintln(c.Out, "nothing to prune")
	case !yes && all:
		fmt.Fprintf(c.Out, "%d sessions listed; walkie prune all --yes removes them\n", listed)
	case !yes && deadCount > 0:
		fmt.Fprintf(c.Out, "%d sessions listed; walkie prune --yes removes the %d dead\n", listed, deadCount)
	case !yes:
		fmt.Fprintf(c.Out, "%d sessions listed; none can be removed yet\n", listed)
	}
	if all && yes && !scope.Scoped() {
		if code := PruneDeliveries(c); code != 0 {
			rc = 1
		}
		if code := PruneLeftovers(c, ctx); code != 0 {
			rc = 1
		}
	}
	return rc
}
