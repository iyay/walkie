package app

import (
	"context"
	"fmt"
	"os"
	"slices"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/parking"
	"walkie/internal/workspaces"
)

// sweepParkedIcons gives one free parked group of an older look the dim W and archives it
// again, since a photo change can bring the chat back into the list. One group a sweep, so a
// long list never sends a burst of uploads.
func (s *server) sweepParkedIcons(ctx context.Context) {
	// Before WhatsApp is linked and connected an upload can only fail.
	if s.linkStatus() != "" || !s.wa.Connected() {
		return
	}
	// The upload and the archive hold parkMu, and the archive holds appMu too. Without a time
	// limit a slow server would hold both for good.
	ctx, cancel := context.WithTimeout(ctx, daemonapi.RequestTimeout)
	defer cancel()
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	id, ok := oldLookParked(s.dir)
	if !ok {
		return
	}
	_, err := s.wa.SetGroupPhoto(ctx, id, chatgroups.FreePicture())
	owed := false
	switch {
	case err == nil:
		owed = s.withApp(ctx, func() error { return s.wa.Archive(ctx, id) }) != nil
	case chatgroups.RefusedPicture(err):
		// A group that refuses once refuses every time. It gets the look, so no sweep asks again.
		fmt.Fprintf(os.Stderr, "walkie: parked %s: WhatsApp refused the new photo: %s\n", id, brief.Line(err.Error()))
	default:
		// The entry stays as it was, so the next sweep tries again.
		return
	}
	if err := markParkedLook(s.dir, id, owed); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: parked %s: look not saved: %v\n", id, err)
	}
}

// oldLookParked is the first free parked group whose photo is of another look. A group a
// start claimed is skipped: the start gives it its own icon. A list or a claims file nobody
// can read gives no group, since a guess could paint a group a session is taking.
func oldLookParked(dir string) (string, bool) {
	list, err := parking.LoadParked(dir)
	if err != nil {
		return "", false
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return "", false
	}
	for _, g := range list {
		claimed := slices.ContainsFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == g.ID })
		if g.Look != chatgroups.IconLook && !claimed {
			return g.ID, true
		}
	}
	return "", false
}

// markParkedLook saves the current look on one parked entry. owed also marks its archive as
// owed, so the retry pass archives a chat the sweep could not.
func markParkedLook(dir, id string, owed bool) error {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(list, func(g workspaces.ParkedGroup) bool { return g.ID == id })
	if at < 0 {
		return nil
	}
	next := slices.Clone(list)
	next[at].Look = chatgroups.IconLook
	next[at].ArchiveOwed = next[at].ArchiveOwed || owed
	return parking.SaveParked(dir, next)
}
