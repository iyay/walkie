package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/ownership"
	"walkie/internal/phonestart"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// errUnboundJoined says the launch joined its group after all, so it must not be stopped.
var errUnboundJoined = errors.New("the agent joined its group")

// replaceUnbound handles a reply in a group that was told its agent has not joined. A reply
// that names an installed harness and a terminal stops the old launch and starts the new one
// in the same group. Anything else gets the installed choices again.
func (s *server) replaceUnbound(p chatgroups.PendingGroup, text string) {
	w, err := workspaces.LoadIn(s.dir, p.Workspace)
	if err != nil {
		s.groupNote(p.Group, "Cannot read this project's workspace record, so no agent can start.")
		return
	}
	installed, err := phonestart.InstalledHarnesses(s.dir)
	if err != nil {
		s.groupNote(p.Group, "Cannot read the launch commands: "+brief.Line(err.Error()))
		return
	}
	// The notice shows "/start <harness> <terminal>", so a reply may carry the word or leave it
	// out, the same as resolveGroup reads it.
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 || (words[0] != "/start" && words[0] != "start") {
		words = append([]string{"/start"}, words...)
	}
	// Only an installed harness can start here, so the choices list no other one.
	if c, _, refusal, _ := phonestart.StartChoice(s.dir, w, words); refusal != "" || !slices.Contains(installed, c.Harness) {
		s.groupNote(p.Group, phonestart.UnboundChoices(s.dir, w, installed, "Pick an installed harness and a terminal."))
		return
	}
	if err := s.stopUnboundLaunch(p); err != nil {
		if errors.Is(err, errUnboundJoined) {
			s.groupNote(p.Group, "The agent is here now. Send this again.")
			return
		}
		s.groupNote(p.Group, "The old agent could not be stopped: "+brief.Line(err.Error())+"\nNothing new was started. Close its terminal, then reply again.")
		return
	}
	if !s.updateClaim(p, func(cur *chatgroups.PendingGroup) {
		cur.Launch, cur.ClaimedAt, cur.NotifiedAt = "", time.Time{}, time.Time{}
	}) {
		// The old agent joined while this ran, so the group works now.
		s.groupNote(p.Group, "The agent is here now. Send this again.")
		return
	}
	if _, err := workspaces.Update(s.dir, p.Workspace, func(cur *workspaces.Workspace) {
		if i := cur.WorkerIndex(p.Launch); i >= 0 {
			cur.DropWorker(i)
		}
	}); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
	}
	fresh, err := chatgroups.LoadPendingGroup(s.dir, p.Group)
	if err != nil {
		s.groupNote(p.Group, "Cannot read this group's record, so no agent can start: "+brief.Line(err.Error()))
		return
	}
	s.resolveGroup(fresh, text, true)
}

// stopUnboundLaunch stops the agent a claim launched, when its terminal may still run. It
// stops only the process walkie recorded, so it never closes something else. A launch that
// joined its group in the meantime is a working session, so it is never stopped.
func (s *server) stopUnboundLaunch(p chatgroups.PendingGroup) error {
	s.mu.Lock()
	cur, err := chatgroups.LoadPendingGroup(s.dir, p.Group)
	s.mu.Unlock()
	// A join removes the claim, and a missing or changed claim proves nothing is stuck.
	if err != nil || cur.Launch != p.Launch {
		return errUnboundJoined
	}
	w, err := workspaces.LoadIn(s.dir, p.Workspace)
	if err != nil {
		return err
	}
	i := w.WorkerIndex(p.Launch)
	if i < 0 {
		return nil
	}
	e := w.Workers[i]
	if e.Session > 0 {
		return errUnboundJoined
	}
	if !wsops.LaunchMayLive(s.dir, p) {
		return nil
	}
	if e.PID <= 0 {
		return errors.New("walkie did not record which process it started")
	}
	backend, place, err := terminals.WorkerTerminal(s.dir, w, e)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	_, err = backend.Stop(ctx, place, e.Terminal, ownership.Record{Pid: e.PID, Start: e.Start})
	return err
}
