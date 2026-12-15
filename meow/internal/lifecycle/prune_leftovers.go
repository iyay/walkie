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
	"walkie/internal/parking"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// PruneDeliveries removes the delivery folder of every session number that has no session
// folder. A folder whose name is not a plain number is not walkie's and stays.
func PruneDeliveries(c *clienv.Env) int {
	entries, err := os.ReadDir(filepath.Join(c.Dir, "delivery"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		fmt.Fprintf(c.Out, "delivery records could not be listed: %v\n", err)
		return 1
	}
	rc := 0
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil || n < 1 || strconv.Itoa(n) != e.Name() {
			continue
		}
		// A session that is still there keeps its records. When the folder cannot be
		// checked, the answer is to keep them.
		if _, err := os.Lstat(c.SessionDir(n)); !os.IsNotExist(err) {
			continue
		}
		if err := clienv.RemoveDeliveryDir(clienv.DeliveryDir(c, n)); err != nil {
			fmt.Fprintf(c.Out, "delivery #%d: cannot remove its records: %v\n", n, err)
			rc = 1
			continue
		}
		fmt.Fprintf(c.Out, "delivery #%d: records of a gone session removed\n", n)
	}
	return rc
}

// PruneLeftovers retries the groups a failed leave left behind and asks the daemon to delete
// again the chats of groups walkie left before, which the phone can bring back.
func PruneLeftovers(c *clienv.Env, ctx context.Context) int {
	rc := 0
	orphans := filepath.Join(c.Dir, "orphan-groups")
	leftGroups := filepath.Join(c.Dir, "left-groups")
	data, orphanErr := os.ReadFile(orphans)
	hasOrphans := orphanErr == nil && len(strings.TrimSpace(string(data))) > 0
	left, leftErr := os.ReadFile(leftGroups)
	hasLeft := leftErr == nil && len(strings.TrimSpace(string(left))) > 0
	if !hasOrphans && !hasLeft {
		return 0
	}
	// The leaves and the chat deletes go through the daemon. Say so when it is not there,
	// instead of printing empty reasons, the way clean did.
	if err := c.Ensure(ctx); err != nil {
		fmt.Fprintf(c.Out, "prune needs the daemon: %v\n", err)
		return 1
	}
	if hasOrphans {
		// Only the ids that are done come out of the file afterwards. An id a writer adds while
		// the leaves below wait for WhatsApp has not been tried, so it must stay.
		var done []string
		for _, g := range strings.Fields(string(data)) {
			// An old id can name a group that is live again: a session saved it as its own, or a
			// pending record waits there for its agent. Such a group is never left. Each leave
			// waits on WhatsApp while a start may bind a group, so both are read again each time.
			named := wsops.SessionGroups(c.Dir)
			pending, pendingErr := whatsapp.PendingGroupIDs(c.Dir)
			// An Announcement is never left, so it does not wait here for a retry either.
			if chatgroups.WorkspaceAnnouncement(c.Dir, g) {
				done = append(done, g)
				continue
			}
			// A parked group waits for its next session and is never left, so its old id has
			// nothing more to do here. A list nobody can read proves nothing: the id stays.
			if parked, err := parking.HasParked(c.Dir, g); err != nil {
				fmt.Fprintf(c.Out, "old group %s: NOT LEFT: %v\n", g, err)
				rc = 1
				continue
			} else if parked {
				fmt.Fprintf(c.Out, "old group %s is parked for a later session; dropped from the old groups\n", g)
				done = append(done, g)
				continue
			}
			// The same holds for a group a start took from the parked list: it is on its way
			// to a new session.
			if claimed, err := parking.HasClaim(c.Dir, g); err != nil {
				fmt.Fprintf(c.Out, "old group %s: NOT LEFT: %v\n", g, err)
				rc = 1
				continue
			} else if claimed {
				fmt.Fprintf(c.Out, "old group %s is taken by a starting session; dropped from the old groups\n", g)
				done = append(done, g)
				continue
			}
			if named[g] {
				fmt.Fprintf(c.Out, "old group %s is the group of a session; dropped from the old groups\n", g)
				done = append(done, g)
				continue
			}
			// Pending records nobody can read cannot say the group is free: the id stays.
			if pendingErr != nil {
				fmt.Fprintf(c.Out, "old group %s: NOT LEFT: %v\n", g, pendingErr)
				rc = 1
				continue
			}
			if pending[g] {
				fmt.Fprintf(c.Out, "old group %s waits for its agent; dropped from the old groups\n", g)
				done = append(done, g)
				continue
			}
			if left, err := c.Ask(wire.Request{Cmd: "leave", To: g}); err == nil && left.OK {
				fmt.Fprintf(c.Out, "left an old group %s\n", g)
				done = append(done, g)
			} else if err == nil && left.Error == NotMadeRefusal {
				// The daemon will say this on every run, so keeping the id only makes each
				// later prune fail.
				fmt.Fprintf(c.Out, "old group %s is not a group walkie made; dropped from the old groups\n", g)
				done = append(done, g)
			} else {
				why := left.Error
				if err != nil {
					why = err.Error()
				}
				fmt.Fprintf(c.Out, "old group %s: NOT LEFT: %s\n", g, why)
				rc = 1
			}
		}
		if err := RemoveOrphanGroups(c.Dir, done); err != nil {
			fmt.Fprintf(c.Out, "orphan-groups could not be updated: %v\n", err)
			rc = 1
		}
	}
	// The phone can bring a left group's chat back, so the daemon deletes them again.
	if hasLeft {
		if del, err := c.Ask(wire.Request{Cmd: "deleteleft"}); err == nil && del.OK {
			fmt.Fprintf(c.Out, "old chats: %s\n", del.Status)
		} else {
			why := del.Error
			if err != nil {
				why = err.Error()
			}
			fmt.Fprintf(c.Out, "old chats: %s\n", why)
			rc = 1
		}
	}
	return rc
}
