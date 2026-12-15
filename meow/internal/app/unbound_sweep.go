package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/phonestart"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// unboundSweepEvery is how often the daemon looks for launches that never joined their group.
const unboundSweepEvery = 30 * time.Second

// runUnboundSweep looks once at daemon start and then every unboundSweepEvery.
func (s *server) runUnboundSweep() {
	tick := time.NewTicker(unboundSweepEvery)
	defer tick.Stop()
	now := time.Now()
	for {
		s.sweepUnbound(context.Background(), now)
		select {
		case <-s.quit:
			return
		case now = <-tick.C:
		}
	}
}

// sweepUnbound tells each group whose terminal launch has not joined after chatgroups.PendingGrace why,
// once. Without it a group stays silent until the user writes there.
func (s *server) sweepUnbound(ctx context.Context, now time.Time) {
	ids, err := whatsapp.PendingGroupIDs(s.dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: unbound sweep:", err)
		return
	}
	for group := range ids {
		p, err := chatgroups.LoadPendingGroup(s.dir, group)
		// A native app launch has its own end, so only terminal launches are told here.
		if err != nil || p.Launch == "" || p.Native != nil || p.Dead || !p.NotifiedAt.IsZero() ||
			now.Sub(p.ClaimedAt) < chatgroups.PendingGrace {
			continue
		}
		// The mark is saved first: a crash after it loses one notice, never sends two.
		if !s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.NotifiedAt = now }) {
			continue
		}
		s.tellUnbound(ctx, p)
	}
}

// tellUnbound sends one group its notice, or parks it. Each group gets its own time limit, so
// a slow screen read in one group never makes the next one look unreadable.
func (s *server) tellUnbound(parent context.Context, p chatgroups.PendingGroup) {
	ctx, cancel := context.WithTimeout(parent, daemonapi.RequestTimeout)
	defer cancel()
	f := phonestart.UnboundFacts(ctx, s.dir, p)
	if f.OneHarness {
		s.parkUnbound(ctx, p, f)
		return
	}
	s.groupNote(p.Group, terminals.UnboundNotice(f))
}

// parkUnbound ends a launch that cannot be swapped for another harness: it stops the agent,
// then parks the group with the notice on top of the parked note, so the reason stays after
// the park clears the chat. An agent that may still run keeps its group.
func (s *server) parkUnbound(ctx context.Context, p chatgroups.PendingGroup, f terminals.UnboundFacts) {
	if err := s.stopUnboundLaunch(p); err != nil {
		// The agent joined after all, so its group works and is told nothing.
		if errors.Is(err, errUnboundJoined) {
			return
		}
		f.OneHarness = false
		s.groupNote(p.Group, terminals.UnboundNotice(f)+"\n\nThe agent could not be stopped: "+brief.Line(err.Error())+
			"\nSo this group stays as it is. Close its terminal, then reply here.")
		return
	}
	if _, err := workspaces.Update(s.dir, p.Workspace, func(cur *workspaces.Workspace) {
		if i := cur.WorkerIndex(p.Launch); i >= 0 {
			cur.DropWorker(i)
		}
	}); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: unbound sweep:", err)
	}
	if r := s.handle(wire.Request{Cmd: "park", To: p.Group, Parts: map[string]string{"why": terminals.UnboundNotice(f)}}); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: unbound sweep: park", p.Group+":", brief.Line(r.Error))
		return
	}
	// The group is parked, so its claim is over. A claim left behind would catch the next
	// message there as a reply to a launch that is gone.
	s.mu.Lock()
	defer s.mu.Unlock()
	if path, err := chatgroups.PendingGroupPath(s.dir, p.Group); err == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			fmt.Fprintln(os.Stderr, "walkie: unbound sweep:", err)
		}
	}
}
