package wsops

import (
	"errors"
	"slices"
	"time"

	"walkie/internal/parking"
	"walkie/internal/workspaces"
)

var errParkedNotThere = errors.New("the group is not in the parked list")

// ClaimParkedByID claims one named parked group, the one a /start was typed in, even when an
// older one waits. It refuses a group a start holds already, and one a session folder still
// names, the same two rules claimOldestParked keeps.
func ClaimParkedByID(dir, id string, now time.Time) (workspaces.ParkedClaim, error) {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, err
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, err
	}
	at := slices.IndexFunc(list, func(g workspaces.ParkedGroup) bool { return g.ID == id })
	if at < 0 {
		return workspaces.ParkedClaim{}, errParkedNotThere
	}
	if slices.ContainsFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == id }) {
		return workspaces.ParkedClaim{}, parking.ErrParkedClaimed
	}
	held, err := HeldGroups(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, err
	}
	if held[id] {
		return workspaces.ParkedClaim{}, parking.ErrParkedHeld
	}
	return parking.MoveToClaims(dir, list, claims, at, now)
}
