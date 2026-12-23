package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/lifecycle"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// goneCommunity is the answer WhatsApp gives for a community the phone deleted.
func goneCommunity() error {
	return &whatsmeow.IQError{Code: 404, Text: "item-not-found"}
}

// forbiddenCommunity is the answer WhatsApp gives for a community this account cannot use,
// as seen live for one deleted from the phone.
func forbiddenCommunity() error {
	return &whatsmeow.IQError{Code: 403, Text: "forbidden"}
}

// doneWorkspace writes a record that claims a finished workspace, the way provisioning leaves it.
func doneWorkspace(t *testing.T, dir, community, announcement string) workspaces.Workspace {
	t.Helper()
	ws := savedWorkspace(t, dir, "skills")
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Community = community
		cur.Announcement = announcement
		cur.Stage = wsops.StageAnnouncement
	})
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

// WhatsApp answers in two ways for a community that cannot be used any more. Both make it
// again.
func TestWorkspaceGroupReplacesLostCommunity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func() error
	}{
		{name: "a deleted community", answer: goneCommunity},
		{name: "a forbidden community", answer: forbiddenCommunity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			wa.subGroups = map[string][]string{}
			wa.facts = map[string]wsops.GroupFacts{}
			dead := "120363000000000777@g.us"
			ws := doneWorkspace(t, dir, dead, "120363000000000778@g.us")
			wa.subErrFor = map[string]error{dead: tc.answer()}
			// The community the fake makes next, with the Announcement WhatsApp makes with it.
			community := "120363000000000001@g.us"
			announcement := announceFake(wa, community)

			got := s.handle(wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • skills"})
			if !got.OK || got.ID == "" {
				t.Fatalf("workspacegroup: %+v", got)
			}
			if last := wa.madeParents[len(wa.madeParents)-1]; last != community {
				t.Fatalf("worker group parent = %s, want the community made again %s", last, community)
			}
			saved, err := workspaces.LoadIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Community != community || saved.Announcement != announcement || saved.Stage != wsops.StageAnnouncement {
				t.Fatalf("record after the repair %+v", saved)
			}
		})
	}
}

// An answer that does not say the community is gone makes nothing and changes nothing, on
// every request that probes it.
func TestUnclearProbeKeepsTheCommunity(t *testing.T) {
	dead := "120363000000000777@g.us"
	// record checks the workspace record, for the requests that work on one.
	record := func(t *testing.T, dir, id string) {
		t.Helper()
		saved, err := workspaces.LoadIn(dir, id)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Community != dead || saved.Stage != wsops.StageAnnouncement {
			t.Fatalf("record changed on an unclear answer %+v", saved)
		}
	}
	// simple checks the community line of the Simple layout.
	simple := func(t *testing.T, dir string) {
		t.Helper()
		_, saved, err := clienv.GroupsIn(dir)
		if err != nil {
			t.Fatal(err)
		}
		if saved != dead {
			t.Fatalf("saved community changed to %s on an unclear answer", saved)
		}
	}
	for _, tc := range []struct {
		name string
		// run sends the request and checks what was saved, after the common checks.
		run func(t *testing.T, s *server, wa *fakeWA, dir string) (daemonapi.Response, func())
	}{
		{name: "workspacegroup", run: func(t *testing.T, s *server, wa *fakeWA, dir string) (daemonapi.Response, func()) {
			wa.subGroups = map[string][]string{}
			wa.facts = map[string]wsops.GroupFacts{}
			ws := doneWorkspace(t, dir, dead, "120363000000000778@g.us")
			return s.handle(wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • skills"}), func() { record(t, dir, ws.ID) }
		}},
		{name: "mkgroup", run: func(t *testing.T, s *server, _ *fakeWA, dir string) (daemonapi.Response, func()) {
			savedCommunityFile(t, dir, dead)
			return s.handle(wire.Request{Cmd: "mkgroup", Name: "#1 op • proj"}), func() { simple(t, s.dir) }
		}},
		{name: "provision", run: func(t *testing.T, s *server, _ *fakeWA, dir string) (daemonapi.Response, func()) {
			ws := doneWorkspace(t, dir, dead, "120363000000000778@g.us")
			return provision(s, ws), func() { record(t, dir, ws.ID) }
		}},
		{name: "mkcommunity", run: func(t *testing.T, s *server, _ *fakeWA, dir string) (daemonapi.Response, func()) {
			savedCommunityFile(t, dir, dead)
			return s.handle(wire.Request{Cmd: "mkcommunity", Name: "Walkie"}), func() { simple(t, s.dir) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			wa.subErrFor = map[string]error{dead: errors.New("no answer from WhatsApp")}
			got, check := tc.run(t, s, wa, dir)
			if got.OK {
				t.Fatalf("an unclear probe answer was ignored: %+v", got)
			}
			if wa.makeCount != 0 {
				t.Fatalf("made %d on an unclear answer", wa.makeCount)
			}
			check()
		})
	}
}

func TestProvisionReplacesDeletedCommunity(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	dead := "120363000000000777@g.us"
	ws := doneWorkspace(t, dir, dead, "120363000000000778@g.us")
	wa.subErrFor = map[string]error{dead: goneCommunity()}
	community := "120363000000000001@g.us"
	announcement := announceFake(wa, community)

	got := provision(s, ws)
	if !got.OK || got.ID != community || got.Parts["announcement"] != announcement {
		t.Fatalf("provision: %+v", got)
	}
	if wa.makeCount != 1 {
		t.Fatalf("made %d communities, want 1", wa.makeCount)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Community != community || saved.Announcement != announcement || saved.Stage != wsops.StageAnnouncement {
		t.Fatalf("record after the repair %+v", saved)
	}
}

func TestMkCommunityReplacesDeletedCommunity(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	dead := "120363000000000777@g.us"
	wa.subErrFor = map[string]error{dead: goneCommunity()}
	if err := os.WriteFile(filepath.Join(dir, "groups"), []byte("community "+dead+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	got := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Walkie"})
	if !got.OK || got.ID == "" || got.ID == dead {
		t.Fatalf("mkcommunity: %+v", got)
	}
	_, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if community != got.ID {
		t.Fatalf("saved community = %s, want %s", community, got.ID)
	}
}

// savedCommunityFile writes the Simple layout's community line, the way setup leaves it.
func savedCommunityFile(t *testing.T, dir, community string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "groups"), []byte("community "+community+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMkGroupReplacesDeletedCommunity(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	dead := "120363000000000777@g.us"
	wa.subErrFor = map[string]error{dead: goneCommunity()}
	savedCommunityFile(t, dir, dead)

	got := s.handle(wire.Request{Cmd: "mkgroup", Name: "#1 op • proj"})
	if !got.OK || got.ID == "" {
		t.Fatalf("mkgroup: %+v", got)
	}
	community := "120363000000000001@g.us"
	if last := wa.madeParents[len(wa.madeParents)-1]; last != community {
		t.Fatalf("session group parent = %s, want the community made again %s", last, community)
	}
	_, saved, err := clienv.GroupsIn(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved != community {
		t.Fatalf("saved community = %s, want %s", saved, community)
	}
}

func TestDispatcherJoinRepairsDeletedCommunity(t *testing.T) {
	_, wa, dir, ws := fixRig(t, "dispatcher", true)
	wa.subErrFor = map[string]error{ws.Community: goneCommunity()}
	if wa.subGroups == nil {
		wa.subGroups = map[string][]string{}
	}
	// The fake hands out the next id in order, so the repair's community is the next one.
	community := "12036300000000000" + string(rune('0'+wa.nextGroup+1)) + "@g.us"
	announcement := announceFake(wa, community)

	if err := lifecycle.JoinAnnouncement(&newCLI(dir).Env, 1, filepath.Join(dir, "sessions", "1"), ws.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Community != community || saved.Announcement != announcement {
		t.Fatalf("record after the repair %+v", saved)
	}
	group, err := os.ReadFile(filepath.Join(dir, "sessions", "1", "group"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(group)) != announcement {
		t.Fatalf("dispatcher group = %q, want %q", strings.TrimSpace(string(group)), announcement)
	}
}

func TestClearCommunityClearsAnnouncementPin(t *testing.T) {
	s, _, dir, ws := annPinRig(t)
	workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.AnnouncementPin = 1 })
	got, err := workspaces.ClearCommunity(s.dir, ws.ID)
	if err != nil || got.AnnouncementPin != 0 || got.Announcement != "" {
		t.Fatalf("clear left stale pin: %+v %v", got, err)
	}
}
