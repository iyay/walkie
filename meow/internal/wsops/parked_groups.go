package wsops

import (
	"context"
	"errors"
	"fmt"
	"os"

	"walkie/internal/chatgroups"
	"walkie/internal/parking"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// RefreshParked asks WhatsApp which community each free parked group is in now, and writes
// every change into the parked list. A free entry is one no start has claimed. When any one
// of them cannot be asked, nothing is written, so a take never picks from a half-known list.
// A group WhatsApp says is gone, or that the account is no longer in, was deleted or left on
// the phone, so its entry leaves the list and the refresh goes on.
// The caller holds parkMu, so no park or take changes the list while WhatsApp is asked.
func RefreshParked(ctx context.Context, wa whatsapp.Service, dir string) error {
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return err
	}
	claimed := make(map[string]bool, len(claims))
	for _, c := range claims {
		claimed[c.ID] = true
	}
	d, ok := wa.(GroupDirectory)
	if !ok && len(list) > 0 {
		return errors.New("this WhatsApp connection cannot tell a group's community")
	}
	// The parked-list lock is not held here: asking WhatsApp can take a while.
	now := map[string]string{}
	gone := map[string]bool{}
	for _, g := range list {
		if claimed[g.ID] {
			continue
		}
		facts, err := d.GroupFacts(ctx, g.ID)
		if chatgroups.MissingGroup(err) {
			gone[g.ID] = true
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot tell the community of parked group %s: %w", g.ID, err)
		}
		now[g.ID] = facts.Parent
	}
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err = parking.LoadParked(dir)
	if err != nil {
		return err
	}
	changed := false
	next := make([]workspaces.ParkedGroup, 0, len(list))
	for _, g := range list {
		// Nobody can use a group that is not there, so it is forgotten. It is not left: the
		// account is not in it.
		if gone[g.ID] {
			fmt.Fprintf(os.Stderr, "walkie: parked group %s is gone from WhatsApp, so it leaves the parked list\n", g.ID)
			changed = true
			continue
		}
		if parent, asked := now[g.ID]; asked && parent != g.Community {
			g.Community = parent
			changed = true
		}
		next = append(next, g)
	}
	if !changed {
		return nil
	}
	return parking.SaveParked(dir, next)
}
