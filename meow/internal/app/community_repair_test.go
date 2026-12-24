package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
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
	for _, tc := range []struct {
		name string
		send func(s *server, ws workspaces.Workspace) daemonapi.Response
	}{
		{"workspacegroup", func(s *server, ws workspaces.Workspace) daemonapi.Response {
			return s.handle(wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • skills"})
		}},
		{"mkgroup", func(s *server, _ workspaces.Workspace) daemonapi.Response {
			return s.handle(wire.Request{Cmd: "mkgroup", Name: "#1 op • proj"})
		}},
		{"provision", provision},
		{"mkcommunity", func(s *server, _ workspaces.Workspace) daemonapi.Response {
			return s.handle(wire.Request{Cmd: "mkcommunity", Name: "Walkie"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			ws := doneWorkspace(t, dir, dead, "120363000000000778@g.us")
			savedCommunityFile(t, dir, dead)
			wa.subErrFor = map[string]error{dead: errors.New("no answer from WhatsApp")}
			if got := tc.send(s, ws); got.OK || wa.makeCount != 0 {
				t.Fatalf("made %d on an unclear answer: %+v", wa.makeCount, got)
			}
			saved, err := workspaces.LoadIn(dir, ws.ID)
			if err != nil || saved.Community != dead || saved.Stage != wsops.StageAnnouncement {
				t.Fatalf("record changed on an unclear answer %+v: %v", saved, err)
			}
			if _, line, err := clienv.GroupsIn(dir); err != nil || line != dead {
				t.Fatalf("saved community is %q on an unclear answer: %v", line, err)
			}
		})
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
