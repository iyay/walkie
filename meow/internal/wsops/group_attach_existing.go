package wsops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// staleClaim is how long a phone group may stay claimed by a launch before attach may take it:
// a launch that has not bound by then is not coming.
const staleClaim = 30 * time.Minute

// FindAttachGroup finds the one subgroup of session n's workspace community called name, and
// checks it is the user's own plain group that no session uses. It gives the group's waiting
// record, made fresh for a group walkie never recorded.
func FindAttachGroup(ctx context.Context, wa whatsapp.Service, state string, to, name string) (int, string, string, chatgroups.PendingGroup, error) {
	n, ok := statedir.ParseSession(to)
	d := filepath.Join(state, "sessions", strconv.Itoa(n))
	if !ok || !statedir.FileExists(d) {
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("no session #%s", to)
	}
	w, err := workspaces.LoadIn(state, strings.TrimSpace(statedir.SessionFile(d, workspaces.File)))
	if err != nil || w.Community == "" {
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("session #%d is in no workspace community, so it has no group to move to", n)
	}
	dir, ok := wa.(GroupDirectory)
	if !ok {
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("this daemon cannot read communities")
	}
	ids, err := dir.SubGroups(ctx, w.Community)
	if err != nil {
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("cannot read the community's groups: %s", brief.Line(err.Error()))
	}
	want := strings.TrimSpace(name)
	var found []string
	var facts GroupFacts
	for _, id := range ids {
		f, err := dir.GroupFacts(ctx, id)
		if err == nil && f.Parent == w.Community && strings.EqualFold(strings.TrimSpace(f.Name), want) {
			found, facts = append(found, id), f
		}
	}
	switch {
	case len(found) == 0:
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("no group called %q in this workspace's community", want)
	case len(found) > 1:
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("%d groups are called %q; rename one so the name picks one group", len(found), want)
	}
	jid := found[0]
	user, lid := wa.Self()
	switch {
	case facts.Default:
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("%q is the community's default group, which belongs to everyone", want)
	case jid == w.Announcement:
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("%q is the workspace Announcement", want)
	case !madeByAccount(facts, user, lid):
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("%q is not yours: only a group this account made can take a session", want)
	}
	// A parked group waits for a start, which takes it out of the parked list the right way.
	// Attached here, it would stay in that list, and every gate that reads the list first would
	// mute the session. A list nobody can read proves nothing, so attach goes on as before.
	if owned, err := parking.ParkedOrClaimed(state); err == nil && owned[jid] {
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("%q is a parked group kept for a later session; walkie start takes it", want)
	}
	if m := clienv.SessionOfGroup(state, jid); m != 0 && m != n {
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("%q is the group of session #%d", want, m)
	}
	p, err := chatgroups.LoadPendingGroup(state, jid)
	switch {
	case os.IsNotExist(err):
		p = chatgroups.PendingGroup{Group: jid, Workspace: w.ID}
	case err != nil:
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("cannot read the group's record: %s", brief.Line(err.Error()))
	case p.Launch != "" && time.Since(p.ClaimedAt) < staleClaim:
		return 0, "", "", chatgroups.PendingGroup{}, fmt.Errorf("an agent is still starting for %q; try again in half an hour if it never comes", want)
	}
	// A claim that never bound is dropped, so the session checks see a plain waiting group.
	p.Launch, p.Dead, p.Workspace = "", false, w.ID
	return n, d, jid, p, nil
}

// madeByAccount says whether the account made the group. WhatsApp may name the maker by LID or by
// phone number, and the account's LID can be unknown, so each form is checked.
func madeByAccount(f GroupFacts, user, lid string) bool {
	for _, owner := range []string{f.Owner, f.OwnerPN} {
		if owner != "" && (owner == user || owner == lid) {
			return true
		}
	}
	return false
}
