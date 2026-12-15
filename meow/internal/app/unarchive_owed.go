package app

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// retryOwedUnarchivesOnTime runs the pass with the time limit of one request, as the archive
// retry has.
func (s *server) retryOwedUnarchivesOnTime() {
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	s.retryOwedUnarchives(ctx)
}

// retryOwedUnarchives tries again each unarchive a take could not do, so a group a session
// lives in does not stay in Archived for good. An id leaves the list when WhatsApp took the
// unarchive, and with no call at all when the group is parked again or named by no session any
// more: a park archives on purpose and a closed session needs nothing. A group a start holds
// (claimed, or named by a pending start record) gets no call and keeps its id, since its
// session is not saved yet. The pass calls WhatsApp only when the list holds an id.
func (s *server) retryOwedUnarchives(ctx context.Context) {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	owed, err := parking.LoadUnarchiveOwed(s.dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: unarchive retry: %v\n", err)
		return
	}
	if len(owed) == 0 {
		return
	}
	fates, err := unarchiveFates(s.dir, owed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: unarchive retry: %v\n", err)
		return
	}
	var failed []string
	for _, id := range owed {
		var err error
		switch fates[id] {
		case owedKeep:
			continue
		case owedCall:
			err = s.withApp(ctx, func() error { return s.wa.Unarchive(ctx, id) })
		}
		if err == nil {
			err = parking.DropUnarchiveOwed(s.dir, id)
		}
		if err != nil {
			failed = append(failed, id+": "+brief.Line(err.Error()))
		}
	}
	// One line for the whole pass, so a WhatsApp that keeps refusing does not fill the log.
	if len(failed) > 0 {
		fmt.Fprintf(os.Stderr, "walkie: unarchive retry: still owed, tried again later: %s\n", strings.Join(failed, "; "))
	}
}

// owedFate says what the pass does with one owed id. The zero value drops the id with no call.
type owedFate int

const (
	owedDrop owedFate = iota
	owedCall
	owedKeep
)

// unarchiveFates sorts owed. A parked group is dropped: a park archives on purpose. A group a
// start holds is kept with no call, since its agent has not saved the session yet and the
// unarchive is still needed. A group a session names is called. Any other id is dropped.
func unarchiveFates(dir string, owed []string) (map[string]owedFate, error) {
	parked, err := parking.LoadParked(dir)
	if err != nil {
		return nil, err
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return nil, err
	}
	// Records nobody can read cannot say which group a start holds, so the pass stops.
	pending, err := whatsapp.PendingGroupIDs(dir)
	if err != nil {
		return nil, err
	}
	sessions := delivery.ReadSessions(dir, time.Now())
	fates := make(map[string]owedFate, len(owed))
	for _, id := range owed {
		switch {
		case slices.ContainsFunc(parked, func(g workspaces.ParkedGroup) bool { return g.ID == id }):
		case pending[id] || slices.ContainsFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == id }):
			fates[id] = owedKeep
		case sessions.Group[id] != 0:
			fates[id] = owedCall
		}
	}
	return fates, nil
}
