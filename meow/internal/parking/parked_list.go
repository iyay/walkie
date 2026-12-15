// Package parking keeps the list of parked groups: free WhatsApp groups walkie holds to hand to
// the next new session, and the claims made on them.
package parking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// ParkedGroupsFile holds the parked list in the state folder.
const ParkedGroupsFile = "parked-groups.json"

var (
	ErrParkedTwice      = errors.New("the group is parked already")
	ErrParkedNumberUsed = errors.New("another parked group has this number")
	ErrParkedBadEntry   = errors.New("a parked group needs an id, a number from 1 and a park time")
)

// LockParked takes the lock every writer of the parked list holds while it reads and writes
// the file. Never hold it across a call to WhatsApp.
func LockParked(dir string) (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), workspaces.OrphanLockWait)
	defer cancel()
	return statedir.LockPathCtx(ctx, filepath.Join(dir, ParkedGroupsFile+".lock"), "the parked list")
}

// LoadParked reads the parked list. A missing file is an empty list. A file that cannot be
// read or that breaks a rule is an error: an empty list there would let a close hand out a
// number in use, or leave a group that is still parked.
func LoadParked(dir string) ([]workspaces.ParkedGroup, error) {
	data, err := os.ReadFile(filepath.Join(dir, ParkedGroupsFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the parked list: %w", err)
	}
	var list []workspaces.ParkedGroup
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("cannot read the parked list: %w", err)
	}
	for i, g := range list {
		if err := CheckParked(list[:i], g); err != nil {
			return nil, fmt.Errorf("cannot read the parked list: %w", err)
		}
	}
	return list, nil
}

// CheckParked says why g cannot join list, or nil when it can.
func CheckParked(list []workspaces.ParkedGroup, g workspaces.ParkedGroup) error {
	if strings.TrimSpace(g.ID) == "" || strings.ContainsAny(g.ID, " \t\r\n") || g.Number < 1 || g.Parked.IsZero() {
		return ErrParkedBadEntry
	}
	for _, p := range list {
		if p.ID == g.ID {
			return ErrParkedTwice
		}
		if p.Number == g.Number {
			return ErrParkedNumberUsed
		}
	}
	return nil
}

// SaveParked writes the whole list with a temp file and a rename, so a reader never sees
// half a list. An empty list removes the file.
func SaveParked(dir string, list []workspaces.ParkedGroup) error {
	path := filepath.Join(dir, ParkedGroupsFile)
	if len(list) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return statedir.WriteTemp(path, data, true)
}

// HasParked says whether id is in the parked list.
func HasParked(dir, id string) (bool, error) {
	list, err := LoadParked(dir)
	if err != nil {
		return false, err
	}
	for _, g := range list {
		if g.ID == id {
			return true, nil
		}
	}
	return false, nil
}

// ParkedOrClaimed is every group in the parked list or the claims. Walkie still owns each one,
// though none is in state/groups.
func ParkedOrClaimed(dir string) (map[string]bool, error) {
	list, err := LoadParked(dir)
	if err != nil {
		return nil, err
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(list)+len(claims))
	for _, g := range list {
		ids[g.ID] = true
	}
	for _, c := range claims {
		ids[c.ID] = true
	}
	return ids, nil
}

// SetParkedCommunity writes the community WhatsApp says a parked group is in into its entry,
// the way the refresh does, so the next take reads the truth. A group no longer in the list
// is fine: there is nothing to correct.
func SetParkedCommunity(dir, id, community string) error {
	unlock, err := LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := LoadParked(dir)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(list, func(g workspaces.ParkedGroup) bool { return g.ID == id })
	if at < 0 || list[at].Community == community {
		return nil
	}
	next := slices.Clone(list)
	next[at].Community = community
	return SaveParked(dir, next)
}

// ParkedWaiting says whether a parked group is free to take. A list nobody can read counts as
// none, so a start still gets its group the old way.
func ParkedWaiting(dir string) bool {
	list, err := LoadParked(dir)
	return err == nil && len(list) > 0
}
