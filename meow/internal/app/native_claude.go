package app

import (
	"fmt"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/harnessrt"
	"walkie/internal/workspaces"
)

// A phone group that asks for "claude app" gets its child from a Claude session already running
// in the workspace's Claude app. Only that app's own session tool makes a conversation the app
// shows, so walkie hands the source one LAUNCH item and the source starts the child with it.
// The child's own walkie start, checked against the stored claim, is the only proof.

// claudeLaunchText is what the source reads. It names the exact tool call and its limits: the
// user asked for this group, so user_asked; a fresh conversation in the project folder; no
// worktree, model or permission change the user did not ask for.
func claudeLaunchText(p chatgroups.PendingGroup, root string) string {
	claim := p.Group + "/" + p.Launch
	var b strings.Builder
	fmt.Fprintf(&b, "The user made a WhatsApp group on the phone and asked for a new Claude app session for it. ")
	fmt.Fprintf(&b, "Start it now with the mcp__ccd_session__start_session tool: mode user_asked, fresh context, cwd %s, ", root)
	b.WriteString("no worktree, no model change, and permissions inherited or lower, never higher. ")
	fmt.Fprintf(&b, "Its prompt is exactly: Run `walkie start --launch %s` with the Bash tool, then follow the walkie skill for the session number it prints. ", claim)
	b.WriteString("Do nothing else for this item. If the tool is missing, only offers a proposal, or fails, do not run a command in its place: tell the user here with walkie send that the group's app session did not start, and why.")
	return b.String()
}

// launchNativeClaude spends the group's claim on one child of the workspace's Claude source and
// hands the source its LAUNCH item. With no reachable source nothing is queued and the claim
// stays free, so the user can answer again. It never runs claude itself: a headless conversation
// would not appear in the app.
func (s *server) launchNativeClaude(p chatgroups.PendingGroup, owner func(int) harnessrt.OwnerLive) error {
	claimed, err := s.claimNativeLaunch(p.Group, p.Launch, "Claude Code", owner)
	if err != nil {
		return err
	}
	w, err := workspaces.LoadIn(s.dir, claimed.Workspace)
	if err == nil {
		err = s.q.LaunchControl(s.dir, claimed, claudeLaunchText(claimed, w.Root))
	}
	if err != nil {
		s.updateClaim(claimed, func(cur *chatgroups.PendingGroup) { cur.Native = nil })
		return err
	}
	s.markNativeHandoff(claimed)
	return nil
}
