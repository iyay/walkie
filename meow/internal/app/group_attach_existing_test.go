package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

const cxLeads = "120363000000000095@g.us"

// existingRig is attachRig with no waiting phone group: CX Leads only exists in WhatsApp, under
// the workspace community, owned by the account.
func newExistingRig(t *testing.T) *attachRig {
	t.Helper()
	r := newAttachRig(t)
	chatgroups.DropPendingGroup(r.dir, adoptGroup)
	user, _ := r.wa.Self()
	if r.wa.subGroups == nil {
		r.wa.subGroups = map[string][]string{}
	}
	if r.wa.facts == nil {
		r.wa.facts = map[string]wsops.GroupFacts{}
	}
	r.wa.subGroups[adoptCommunity] = []string{cxLeads, attachOld}
	r.wa.facts[cxLeads] = wsops.GroupFacts{Name: "CX Leads", Parent: adoptCommunity, Owner: user}
	r.wa.facts[attachOld] = wsops.GroupFacts{Name: "#4 ouranos", Parent: adoptCommunity, Owner: user}
	return r
}

func (r *attachRig) attachGroup(t *testing.T, name string) daemonapi.Response {
	t.Helper()
	resp := r.s.handle(wire.Request{Cmd: "attachgroup", To: "4", Name: name})
	r.s.wakes.Wait()
	return resp
}

// An existing group the daemon never recorded takes the session: it is recorded, the session
// moves into it, and it is dressed once. Case and outer spaces in the name do not matter.
func TestAttachGroupTakesAnExistingGroup(t *testing.T) {
	r := newExistingRig(t)
	if resp := r.attachGroup(t, "  cx leads "); !resp.OK {
		t.Fatalf("attachgroup: %+v", resp)
	}
	if st := delivery.ReadSessions(r.dir, time.Now()); st.Group[cxLeads] != 4 || st.Group[attachOld] != 0 {
		t.Fatalf("routing %v", st.Group)
	}
	set, _, _ := clienv.GroupsIn(r.s.dir)
	w, _ := workspaces.LoadIn(r.dir, r.w.ID)
	if !set[cxLeads] || !strings.Contains(strings.Join(w.Groups, " "), cxLeads) {
		t.Fatal("CX Leads is not recorded as a walkie group")
	}
	if len(r.wa.renamed) != 1 || r.wa.renamed[0] != cxLeads+" #4 ouranos" || r.count("pin "+cxLeads) != 1 {
		t.Fatalf("renamed %q, sent %q", r.wa.renamed, r.wa.sent)
	}
}

// Each group that must not take the session is refused and nothing moves.
func TestAttachGroupRefuses(t *testing.T) {
	cases := map[string]struct {
		set  func(r *attachRig)
		name string
		want string
	}{
		"no such name": {func(*attachRig) {}, "Sales", "no group"},
		"two of the name": {func(r *attachRig) {
			r.wa.subGroups[adoptCommunity] = append(r.wa.subGroups[adoptCommunity], "120363000000000096@g.us")
			r.wa.facts["120363000000000096@g.us"] = r.wa.facts[cxLeads]
		}, "CX Leads", "2 groups"},
		"the default subgroup": {func(r *attachRig) { f := r.wa.facts[cxLeads]; f.Default = true; r.wa.facts[cxLeads] = f }, "CX Leads", "default"},
		"the Announcement": {func(r *attachRig) {
			r.wa.subGroups[adoptCommunity] = append(r.wa.subGroups[adoptCommunity], r.w.Announcement)
			r.wa.facts[r.w.Announcement] = wsops.GroupFacts{Name: "Announcements", Parent: adoptCommunity}
		}, "Announcements", "Announcement"},
		"not the account's": {func(r *attachRig) { f := r.wa.facts[cxLeads]; f.Owner = "999@s.whatsapp.net"; r.wa.facts[cxLeads] = f }, "CX Leads", "not yours"},
		"another community": {func(r *attachRig) {
			f := r.wa.facts[cxLeads]
			f.Parent = "120363000000000097@g.us"
			r.wa.facts[cxLeads] = f
		}, "CX Leads", "no group"},
		"bound to a session": {func(r *attachRig) { liveSession(t, r.dir, 6, cxLeads) }, "CX Leads", "session #6"},
		"a fresh claim": {func(r *attachRig) {
			chatgroups.SavePendingGroup(r.dir, chatgroups.PendingGroup{Group: cxLeads, Workspace: r.w.ID, Launch: "tok", ClaimedAt: time.Now()})
		}, "CX Leads", "starting"},
		// A parked group waits for a start. Attached, it would stay parked, and the gates that
		// read the parked list first would mute the session.
		"a parked group": {func(r *attachRig) {
			if err := addParked(r.dir, workspaces.ParkedGroup{ID: cxLeads, Number: 1, Parked: time.Now(), Community: adoptCommunity}); err != nil {
				t.Fatal(err)
			}
		}, "CX Leads", "walkie start takes it"},
		"a group a start is taking": {func(r *attachRig) {
			if err := parking.SaveClaims(r.dir, []workspaces.ParkedClaim{{ParkedGroup: workspaces.ParkedGroup{ID: cxLeads, Number: 1, Parked: time.Now(), Community: adoptCommunity}, Claimed: time.Now()}}); err != nil {
				t.Fatal(err)
			}
		}, "CX Leads", "walkie start takes it"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newExistingRig(t)
			c.set(r)
			resp := r.attachGroup(t, c.name)
			if resp.OK || !strings.Contains(resp.Error, c.want) {
				t.Fatalf("attachgroup %+v, want a refusal naming %q", resp, c.want)
			}
			if got := strings.TrimSpace(statedir.SessionFile(r.d, "group")); got != attachOld {
				t.Fatalf("session moved to %q", got)
			}
		})
	}
}

// A claim older than 30 minutes is a launch that never came, so the group can take the session.
func TestAttachGroupTakesAStaleClaim(t *testing.T) {
	r := newExistingRig(t)
	chatgroups.SavePendingGroup(r.dir, chatgroups.PendingGroup{Group: cxLeads, Workspace: r.w.ID, Launch: "tok", ClaimedAt: time.Now().Add(-time.Hour)})
	if resp := r.attachGroup(t, "CX Leads"); !resp.OK {
		t.Fatalf("attachgroup: %+v", resp)
	}
	if got := strings.TrimSpace(statedir.SessionFile(r.d, "group")); got != cxLeads {
		t.Fatalf("session group %q", got)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "pending-groups", cxLeads+".json")); !os.IsNotExist(err) {
		t.Fatalf("the pending record stayed: %v", err)
	}
}

// A busy session is refused by the same checks as attach from the phone.
func TestAttachGroupUsesTheSessionChecks(t *testing.T) {
	r := newExistingRig(t)
	statedir.WriteFile(filepath.Join(r.d, "queue.jsonl"), `{"id":"Q1","kind":"ORDER","text":"x"}`+"\n")
	if resp := r.attachGroup(t, "CX Leads"); resp.OK || !strings.Contains(resp.Error, "busy") {
		t.Fatalf("attachgroup %+v, want busy", resp)
	}
}

// walkie attach 4 --group "CX Leads" asks the daemon and prints what it did.
func TestAttachCommand(t *testing.T) {
	r := newExistingRig(t)
	serveTest(t, r.s, r.dir)
	code, out, errOut := runTestCLI(t, r.dir, "attach", "4", "--group", "CX", "Leads")
	r.s.wakes.Wait()
	if code != 0 || !strings.Contains(out, "moved") {
		t.Fatalf("exit %d out %q err %q", code, out, errOut)
	}
	if code, _, errOut := runTestCLI(t, r.dir, "attach", "4"); code != 2 || !strings.Contains(errOut, "usage") {
		t.Fatalf("bare attach: exit %d err %q", code, errOut)
	}
}

// A group WhatsApp reports by an unknown LID still counts as the account's when its phone number
// is the account's.
func TestAttachGroupKnowsTheOwnerByPhoneNumber(t *testing.T) {
	r := newExistingRig(t)
	user, _ := r.wa.Self()
	f := r.wa.facts[cxLeads]
	f.Owner, f.OwnerPN = "999@lid", user
	r.wa.facts[cxLeads] = f
	if resp := r.attachGroup(t, "CX Leads"); !resp.OK {
		t.Fatalf("attachgroup: %+v", resp)
	}
}

// A group made before WhatsApp's current ids has an id of the maker's number, a dash and a time.
// It is still the user's own group, so attach takes it.
func TestAttachGroupTakesAnOldStyleGroupID(t *testing.T) {
	r := newExistingRig(t)
	const old = "628-155559@g.us"
	user, _ := r.wa.Self()
	r.wa.subGroups[adoptCommunity] = []string{old}
	r.wa.facts[old] = wsops.GroupFacts{Name: "CX Leads", Parent: adoptCommunity, Owner: user}
	if resp := r.attachGroup(t, "CX Leads"); !resp.OK {
		t.Fatalf("attachgroup: %+v", resp)
	}
	if got := strings.TrimSpace(statedir.SessionFile(r.d, "group")); got != old {
		t.Fatalf("session group %q", got)
	}
	for _, bad := range []string{"../x@g.us", "1-@g.us", "-1@g.us", "1-2-3@g.us", "1/2@g.us"} {
		if whatsapp.GroupIDPattern.MatchString(bad) {
			t.Fatalf("%q passed as a group id", bad)
		}
	}
}

// A parked list nobody can read proves nothing, so attach goes on as it did before.
func TestAttachGroupWithAnUnreadableParkedListGoesOn(t *testing.T) {
	r := newExistingRig(t)
	if err := os.WriteFile(filepath.Join(r.dir, parking.ParkedGroupsFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resp := r.attachGroup(t, "CX Leads"); !resp.OK {
		t.Fatalf("attachgroup: %+v", resp)
	}
}
