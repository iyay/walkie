package wsops

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// strandedAfter is how long a new worker group may wait for its session. A start writes the
// session's group file only after the daemon recorded the group, so a younger group may still
// belong to a start that is running now.
const strandedAfter = 10 * time.Minute

// SweepStrandedGroups hands to prune the worker groups of one workspace that no session names.
// A start that died after the group was made but before it saved the group file leaves one,
// and nothing else would ever leave it. Each one leaves the record under the record lock and
// goes into orphan-groups under its own lock, where prune leaves it. A group with no time, a
// young one, one a session names and the Announcement always stay.
func SweepStrandedGroups(state, id string, out io.Writer) error {
	named := SessionGroups(state)
	// A group a start took from the parked list has no session yet, but it is not stranded:
	// its start binds it, or the stale claim pass gives it back. Claims nobody can read
	// cannot say which group is safe, so nothing moves.
	claims, err := workspaces.LoadClaims(state)
	if err != nil {
		return err
	}
	for _, c := range claims {
		named[c.ID] = true
	}
	// A group a pending record names waits for its agent, which may bind after 10 minutes,
	// as a /start group does when its terminal waits on a prompt.
	pending, err := whatsapp.PendingGroupIDs(state)
	if err != nil {
		return err
	}
	for g := range pending {
		named[g] = true
	}
	var stranded []string
	_, err = workspaces.UpdateCheck(state, id, func(w *workspaces.Workspace) error {
		stranded = nil
		cutoff := platform.LeaseNow().Add(-strandedAfter).Unix()
		for _, g := range w.Groups {
			made, ok := w.GroupsMade[g]
			if !ok || made > cutoff || named[g] || g == w.Announcement || g == w.Community {
				continue
			}
			stranded = append(stranded, g)
		}
		if len(stranded) == 0 {
			return errNothingStranded
		}
		// orphan-groups first: if it cannot be written, the record keeps the groups and the
		// next sweep tries again, so no group is lost from both.
		for _, g := range stranded {
			if err := workspaces.AddOrphanGroup(state, g); err != nil {
				return err
			}
		}
		w.Groups = slices.DeleteFunc(slices.Clone(w.Groups), func(g string) bool { return slices.Contains(stranded, g) })
		made := make(map[string]int64, len(w.GroupsMade))
		for g, at := range w.GroupsMade {
			if !slices.Contains(stranded, g) {
				made[g] = at
			}
		}
		w.GroupsMade = made
		return nil
	})
	if err == errNothingStranded {
		return nil
	}
	if err != nil {
		return err
	}
	for _, g := range stranded {
		fmt.Fprintf(out, "worker group %s: no session names it 10 minutes after it was made; handed to prune\n", g)
	}
	return nil
}

// errNothingStranded stops the record save when the sweep found nothing to move.
var errNothingStranded = fmt.Errorf("no stranded group")

// SweepAllStrandedGroups runs the sweep over every workspace record. A record that cannot be
// swept is named and the others still go.
func SweepAllStrandedGroups(state string, out, errOut io.Writer) {
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if err != nil {
		return
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !workspaces.IDPattern.MatchString(id) {
			continue
		}
		if err := SweepStrandedGroups(state, id, out); err != nil {
			fmt.Fprintf(errOut, "workspace %s: cannot hand stranded groups to prune: %v\n", id, err)
		}
	}
}

// SessionGroups is the set of groups some session's group file names.
func SessionGroups(state string) map[string]bool {
	named := map[string]bool{}
	for n := 1; n <= statedir.MaxSession; n++ {
		if g := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, n), "group")); g != "" {
			named[g] = true
		}
	}
	return named
}

// HeldGroups is SessionGroups for a take, which must never hand out a group a session still
// holds. It also reads the folders a prune, a freeDead or a Codex exit moved aside, since such
// a folder may still close its group. A group file it cannot read is an error, so a group never
// looks free by mistake.
func HeldGroups(state string) (map[string]bool, error) {
	// A folder can move while it is read. Then the read runs again, so the move is not missed.
	for range 3 {
		named, moved, err := readHeldGroups(state)
		if err != nil || !moved {
			return named, err
		}
	}
	return nil, errors.New("session folders kept moving while their groups were read")
}

// readHeldGroups reads the group file of every session folder once. moved says a folder went
// away between the listing and its read.
func readHeldGroups(state string) (map[string]bool, bool, error) {
	named := map[string]bool{}
	moved := false
	// The sessions are read before the Codex exit claims, so a folder that moves from one to
	// the other during the read is still seen.
	for _, where := range []struct{ dir, prefix string }{{"sessions", ""}, {"codex-exits", "claimed-"}} {
		entries, err := os.ReadDir(filepath.Join(state, where.dir))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("cannot read the session folders: %w", err)
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), where.prefix) {
				continue
			}
			d := filepath.Join(state, where.dir, e.Name())
			data, err := os.ReadFile(filepath.Join(d, "group"))
			switch {
			case err == nil:
				if g := strings.TrimSpace(string(data)); g != "" {
					named[g] = true
				}
			case !os.IsNotExist(err):
				return nil, false, fmt.Errorf("cannot read the group of %s: %w", e.Name(), err)
			default:
				// No group file is no group, unless the folder itself has gone.
				if _, err := os.Lstat(d); os.IsNotExist(err) {
					moved = true
				}
			}
		}
	}
	return named, moved, nil
}
