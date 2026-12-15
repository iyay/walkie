package app

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// attachGroup moves session r.To into a group that already exists in its workspace community,
// found by the name r.Name. It only reads WhatsApp to find the group and never makes one, so it
// works while group creation is blocked. The WhatsApp reads run after s.mu is let go.
func (s *server) attachGroup(r wire.Request) daemonapi.Response {
	return daemonapi.Response{After: func() daemonapi.Response {
		ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
		defer cancel()
		n, d, jid, p, err := wsops.FindAttachGroup(ctx, s.wa, s.dir, r.To, r.Name)
		if err != nil {
			return daemonapi.Fail(err.Error())
		}
		if why := s.attachRefusal(p, "#"+strconv.Itoa(n)); why != "" {
			return daemonapi.Fail(why)
		}
		if err := s.recordAttachGroup(p); err != nil {
			return daemonapi.Fail("cannot record the group: " + brief.Line(err.Error()))
		}
		old, err := s.attachMove(n, d, jid)
		if err != nil {
			return daemonapi.Fail("cannot move session #" + strconv.Itoa(n) + ": " + brief.Line(err.Error()))
		}
		// The dress talks to WhatsApp several times, so it finishes on its own.
		s.wakes.Add(1)
		go func() {
			defer s.wakes.Done()
			s.attachDress(n, d, jid, old)
		}()
		return daemonapi.Response{OK: true, Text: fmt.Sprintf("Session #%d moved to %q; walkie names, pins and announces it now.", n, strings.TrimSpace(r.Name))}
	}}
}

// recordAttachGroup makes the group walkie's own, as takeGroup does for a phone group: a waiting
// record, state/groups and the workspace's Groups, so its messages reach the session.
func (s *server) recordAttachGroup(p chatgroups.PendingGroup) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := chatgroups.SavePendingGroup(s.dir, p); err != nil {
		return err
	}
	set, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		return err
	}
	if !set[p.Group] {
		set[p.Group] = true
		if err := clienv.SaveGroups(s.dir, set, community); err != nil {
			return err
		}
	}
	_, err = workspaces.Update(s.dir, p.Workspace, func(cur *workspaces.Workspace) {
		if !slices.Contains(cur.Groups, p.Group) {
			cur.Groups = append(slices.Clone(cur.Groups), p.Group)
		}
	})
	return err
}
