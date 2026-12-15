package phonestart

import (
	"context"
	"fmt"
	"os"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/harnesskit"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// StartWorkspace is the workspace a /start typed in chat belongs to. A session outside any
// workspace has no community to start in, so its /start goes on as an order.
func StartWorkspace(dir string, chat string, announcement bool, n int) (workspaces.Workspace, bool) {
	if announcement {
		w, ok, err := chatgroups.AnnouncementWorkspace(dir, chat)
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: start:", err)
		}
		return w, ok && err == nil
	}
	if n == 0 {
		return workspaces.Workspace{}, false
	}
	id := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(dir, n), workspaces.File))
	if id == "" {
		return workspaces.Workspace{}, false
	}
	w, err := workspaces.LoadIn(dir, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: start:", err)
		return workspaces.Workspace{}, false
	}
	return w, true
}

// ParkedStartChoice runs the checks of a /start in a parked group, with parkMu held: no start
// holds it, WhatsApp says which community it is in, a workspace owns that community, and the
// words are a launch. The claim checks that no session folder names it. A refusal is the line the group gets; an
// empty one means the message is dropped with no answer.
func ParkedStartChoice(ctx context.Context, wa whatsapp.Service, dir, chat string, words []string, sure bool) (workspaces.Workspace, GroupChoice, harnesskit.LaunchTuning, string, bool) {
	var none workspaces.Workspace
	// A bare start with more words is the command only when they are all launch words. That is
	// read first, so an order such as "start claude the build" hears nothing and WhatsApp is
	// never asked, the same as in a session group. Only the words decide here, so any workspace
	// will do for this check.
	if !sure {
		if _, _, refusal, owed := StartChoice(dir, workspaces.Workspace{Dispatcher: statedir.NoDispatcher}, words); refusal != "" && !owed {
			return none, GroupChoice{}, harnesskit.LaunchTuning{}, "", false
		}
	}
	if claimed, err := parking.HasClaim(dir, chat); err != nil || claimed {
		if err != nil {
			fmt.Fprintf(os.Stderr, "walkie: start in parked group %s: %v\n", chat, err)
		}
		return none, GroupChoice{}, harnesskit.LaunchTuning{}, "", false
	}
	d, ok := wa.(wsops.GroupDirectory)
	if !ok {
		return none, GroupChoice{}, harnesskit.LaunchTuning{}, ParkedStartNotAsked + ".", false
	}
	facts, err := d.GroupFacts(ctx, chat)
	if err != nil {
		return none, GroupChoice{}, harnesskit.LaunchTuning{}, ParkedStartNotAsked + ": " + brief.Line(err.Error()), false
	}
	// A person may have moved the group on the phone. The entry learns it, as the refresh
	// would write it, so the next take reads the truth.
	if err := parking.SetParkedCommunity(dir, chat, facts.Parent); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: start in parked group %s: %v\n", chat, err)
	}
	if facts.Parent == "" {
		return none, GroupChoice{}, harnesskit.LaunchTuning{}, ParkedStartNoWorkspace, false
	}
	w, ok := chatgroups.WorkspaceOfCommunity(dir, facts.Parent)
	if !ok {
		return none, GroupChoice{}, harnesskit.LaunchTuning{}, ParkedStartNoWorkspace, false
	}
	c, t, refusal, owed := StartChoice(dir, w, words)
	if refusal != "" {
		if !sure && !owed {
			refusal = ""
		}
		return none, GroupChoice{}, harnesskit.LaunchTuning{}, refusal, false
	}
	return w, c, t, "", true
}

// The answers a /start typed in a parked group gets when no session can start there.
const (
	ParkedStartNoWorkspace = "No new session: this group is in no community of a walkie workspace."
	ParkedStartNotAsked    = "No new session: WhatsApp could not say which community this group is in"
)
