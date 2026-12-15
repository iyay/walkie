package parking

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// SaveClaims writes all claims with a temp file and a rename. No claims removes the file.
func SaveClaims(dir string, claims []workspaces.ParkedClaim) error {
	path := filepath.Join(dir, workspaces.ParkedClaimsFile)
	if len(claims) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(claims)
	if err != nil {
		return err
	}
	return statedir.WriteTemp(path, data, true)
}

// ClaimClock is the time a claim is stamped with and the stale pass reads. A test pins it to
// stand on the exact edge of the 10 minutes.
var ClaimClock = time.Now

// HasClaim says whether a start holds id right now.
func HasClaim(dir, id string) (bool, error) {
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return false, err
	}
	for _, c := range claims {
		if c.ID == id {
			return true, nil
		}
	}
	return false, nil
}

var (
	ErrParkedClaimed = errors.New("a start holds the group already")
	ErrParkedHeld    = errors.New("a session folder still names the group")
)

// MoveToClaims moves entry at of the list into the claims. The caller holds the parked-list
// lock. The claim is written before the list, so a crash between the two leaves the group in
// both and never in neither.
func MoveToClaims(dir string, list []workspaces.ParkedGroup, claims []workspaces.ParkedClaim, at int, now time.Time) (workspaces.ParkedClaim, error) {
	claim := workspaces.ParkedClaim{ParkedGroup: list[at], Claimed: now}
	if err := SaveClaims(dir, append(slices.Clone(claims), claim)); err != nil {
		return workspaces.ParkedClaim{}, err
	}
	if err := SaveParked(dir, slices.Delete(slices.Clone(list), at, at+1)); err != nil {
		return workspaces.ParkedClaim{}, err
	}
	return claim, nil
}

// DropClaim ends a claim: the session saved the group as its own.
func DropClaim(dir, id string) error {
	unlock, err := LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == id })
	if at < 0 {
		return nil
	}
	return SaveClaims(dir, slices.Delete(slices.Clone(claims), at, at+1))
}

// errNoParkedGroup stops the record save of a workspace that does not name the group.
var errNoParkedGroup = errors.New("the workspace does not name the group")

// DropWorkspaceGroup takes group out of the Groups list of every workspace that names it.
func DropWorkspaceGroup(state, group string) error {
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !workspaces.IDPattern.MatchString(id) {
			continue
		}
		_, err := workspaces.UpdateCheck(state, id, func(w *workspaces.Workspace) error {
			if !slices.Contains(w.Groups, group) {
				return errNoParkedGroup
			}
			w.Groups = slices.DeleteFunc(slices.Clone(w.Groups), func(g string) bool { return g == group })
			made := maps.Clone(w.GroupsMade)
			delete(made, group)
			w.GroupsMade = made
			return nil
		})
		if err != nil && err != errNoParkedGroup {
			return err
		}
	}
	return nil
}
