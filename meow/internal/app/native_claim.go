package app

import (
	"errors"
	"fmt"
	"os"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/harnessrt"
	"walkie/internal/workspaces"
)

// A phone group that asks for a native app keeps its usual launch claim: the pending group and
// its launch token. A native launch writes which app and source session the claim went to, and
// the new conversation in that app binds with walkie start --launch <group>/<token>, which the
// stored claim must match. App children get no environment from walkie, so the claim is the
// only thing that carries the group to them.

// The stages of a native launch: requested once the claim went to a source, created once the
// app made the child's conversation.
const (
	nativeRequested = "requested"
	nativeCreated   = "created"
)

// nativeClaimAfterRead is a test seam between the first read of a claim and its locked write.
var nativeClaimAfterRead func()

// claimNativeLaunch spends a group's launch claim on one native launch. It is read again under
// the daemon's lock, so two deliveries that both saw it free still start one launch.
func (s *server) claimNativeLaunch(group, launch, harness string, owner func(int) harnessrt.OwnerLive) (chatgroups.PendingGroup, error) {
	first, err := chatgroups.LoadPendingGroup(s.dir, group)
	if err != nil {
		return chatgroups.PendingGroup{}, err
	}
	if nativeClaimAfterRead != nil {
		nativeClaimAfterRead()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := chatgroups.LoadPendingGroup(s.dir, group)
	switch {
	case err != nil:
		return chatgroups.PendingGroup{}, err
	case cur.Dead:
		return chatgroups.PendingGroup{}, errors.New("this group's launch may have started already")
	case cur.Launch == "" || cur.Launch != launch:
		return chatgroups.PendingGroup{}, errors.New("not the launch this group is waiting for")
	case cur.Native != nil:
		return chatgroups.PendingGroup{}, errors.New("this group's native launch is already under way")
	case time.Since(cur.ClaimedAt) > chatgroups.PendingGrace:
		return chatgroups.PendingGroup{}, errors.New("this group's launch claim has expired; reply in the group to try again")
	case cur.Workspace != first.Workspace:
		return chatgroups.PendingGroup{}, errors.New("the group moved to another workspace")
	}
	w, err := workspaces.LoadIn(s.dir, cur.Workspace)
	if err != nil {
		return chatgroups.PendingGroup{}, err
	}
	if w.Removing {
		return chatgroups.PendingGroup{}, workspaces.ErrRemoving(w.ID)
	}
	reg, err := nativeAppFor(s.dir, cur.Workspace, harness, owner)
	if err != nil {
		return chatgroups.PendingGroup{}, err
	}
	cur.Native = &harnessrt.NativeLaunch{Harness: harness, App: reg.App, Source: reg.Session, SourceID: reg.HarnessID, Stage: nativeRequested}
	if err := chatgroups.SavePendingGroup(s.dir, cur); err != nil {
		return chatgroups.PendingGroup{}, err
	}
	return cur, nil
}

// noteNativeEvidence records what the app made for a claim. uncertain marks the launch dead, so
// it is never tried again: a second conversation could join the same group.
func (s *server) noteNativeEvidence(p chatgroups.PendingGroup, evidence string, uncertain bool) bool {
	return s.updateClaim(p, func(cur *chatgroups.PendingGroup) {
		if cur.Native == nil {
			return
		}
		native := *cur.Native
		if evidence != "" {
			native.Evidence, native.Stage = evidence, nativeCreated
		}
		cur.Native = &native
		cur.Dead = cur.Dead || uncertain
	})
}

// markNativeHandoff starts the child's grace now: the conversation only gets its start once the
// handoff is done, and a slow bootstrap must not eat its time.
func (s *server) markNativeHandoff(p chatgroups.PendingGroup) {
	// A false answer means the child bound already, or the save failed and was logged; either
	// way the claim keeps its older time, so say which group it was.
	if !s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.ClaimedAt = time.Now() }) {
		fmt.Fprintf(os.Stderr, "walkie: pending group %s: the child's grace was not restarted at the handoff\n", p.Group)
	}
}
