package app

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"walkie/internal/chatgroups"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// goneRig is a state folder with three workspaces, four sessions and two parked groups. Only
// the ids a test puts in the fake joined list are still on WhatsApp.
//
//	ws A: community ca and Announcement aa, no session
//	ws B: community cb, Announcement ab, groups gb and keep; session 3 in gb, dispatcher 6 in ab
//	ws C: community cc, session 4 in keep
//	session 5 in keep2, bound to B
//	parked: p1 and p2
const (
	goneA = "ws_a0a0a0a0a0a0a0a0"
	goneB = "ws_b0b0b0b0b0b0b0b0"
	goneC = "ws_c0c0c0c0c0c0c0c0"
)

func goneRig(t *testing.T) (*server, *fakeWA, string) {
	t.Helper()
	s, wa, state := newTestServer(t)
	root := t.TempDir()
	for _, w := range []workspaces.Workspace{
		{ID: goneA, Root: root, Name: "a", Kind: "dir", Community: "ca@g.us", Announcement: "aa@g.us", Stage: wsops.StageAnnouncement},
		{ID: goneB, Root: root, Name: "b", Kind: "dir", Community: "cb@g.us", Announcement: "ab@g.us", DispatcherSession: 6,
			Groups: []string{"gb@g.us", "keep@g.us"}, GroupsMade: map[string]int64{"gb@g.us": 1, "keep@g.us": 2}},
		{ID: goneC, Root: root, Name: "c", Kind: "dir", Community: "cc@g.us", Announcement: "ac@g.us"},
	} {
		if err := workspaces.SaveIn(state, w); err != nil {
			t.Fatal(err)
		}
	}
	place, _ := terminals.PlacePathIn(state, goneA)
	if err := os.MkdirAll(filepath.Dir(place), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(place, []byte(`{"workspace":"`+goneA+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, sess := range []struct {
		n            int
		group, ws    string
		isDispatcher bool
	}{{3, "gb@g.us", goneB, false}, {4, "keep@g.us", goneC, false}, {5, "keep2@g.us", goneB, false}, {6, "ab@g.us", goneB, true}} {
		bindSession(t, state, strconv.Itoa(sess.n), sess.ws)
		d := statedir.SessionDir(state, sess.n)
		if err := os.WriteFile(filepath.Join(d, "group"), []byte(sess.group+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if sess.isDispatcher {
			if err := os.WriteFile(filepath.Join(d, "role"), []byte("dispatcher\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, id := range []string{"p1@g.us", "p2@g.us"} {
		if err := addParked(state, workspaces.ParkedGroup{ID: id, Number: i + 1, Parked: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	return s, wa, state
}

func TestDropGoneGroupsTrustRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		joined map[string]string
		err    error
	}{
		{"a read error", nil, errors.New("timed out")},
		{"an empty list", map[string]string{}, nil},
		{"a list with none of the recorded groups", map[string]string{"other@g.us": "x"}, nil},
	} {
		t.Run(tc.name+" drops nothing", func(t *testing.T) {
			s, wa, state := goneRig(t)
			wa.joined, wa.joinedErr = tc.joined, tc.err
			before := stateFiles(t, state)

			logged := captureStderr(t, func() { wsops.DropGoneGroups(context.Background(), s.wa, s.dir) })

			if after := stateFiles(t, state); !maps.Equal(before, after) {
				t.Fatalf("files changed:\nbefore %v\nafter  %v", before, after)
			}
			if logged == "" || strings.Count(strings.TrimSpace(logged), "\n") != 0 {
				t.Fatalf("log %q, want one line", logged)
			}
		})
	}

	t.Run("a trusted list drops every gone id after a backup", func(t *testing.T) {
		s, wa, state := goneRig(t)
		wa.joined = map[string]string{"cb@g.us": "b", "keep@g.us": "k", "keep2@g.us": "k2", "p2@g.us": "walkie free 2"}
		groupFile := filepath.Join(statedir.SessionDir(state, 3), "group")
		recordA, _ := workspaces.PathIn(state, goneA)
		recordABytes, _ := os.ReadFile(recordA)
		// A queued Codex wake of session 3 goes when the session closes, so it needs a backup.
		wake := filepath.Join(state, "codex-wake-3.queued-1")
		if err := os.WriteFile(wake, []byte("wake\n"), 0600); err != nil {
			t.Fatal(err)
		}

		wsops.DropGoneGroups(context.Background(), s.wa, s.dir)

		// ws A lost its community and has no session, so it goes with its own files.
		if _, err := os.Stat(recordA); !os.IsNotExist(err) {
			t.Fatalf("record A is still there: %v", err)
		}
		if place, _ := terminals.PlacePathIn(state, goneA); statedir.FileExists(place) {
			t.Fatal("record A's terminal file is still there")
		}
		b, err := workspaces.LoadIn(state, goneB)
		if err != nil {
			t.Fatal(err)
		}
		if b.Community != "cb@g.us" || b.Announcement != "" || !slices.Equal(b.Groups, []string{"keep@g.us"}) {
			t.Fatalf("ws B %+v, want community kept, Announcement cleared, gb dropped", b)
		}
		c, err := workspaces.LoadIn(state, goneC)
		if err != nil {
			t.Fatal(err)
		}
		if c.Community != "" || c.Announcement != "" {
			t.Fatalf("ws C %+v, want its gone community cleared and the record kept for session 4", c)
		}
		for _, n := range []int{3, 6} {
			if statedir.FileExists(statedir.SessionDir(state, n)) {
				t.Fatalf("session %d with a gone group is still there", n)
			}
		}
		for _, n := range []int{4, 5} {
			if !statedir.FileExists(statedir.SessionDir(state, n)) {
				t.Fatalf("session %d with a joined group was closed", n)
			}
		}
		list, err := parking.LoadParked(state)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].ID != "p2@g.us" {
			t.Fatalf("parked %+v, want only p2; nothing gone may be parked", list)
		}
		rel := func(p string) string { r, _ := filepath.Rel(state, p); return r }
		backupHolds(t, state, "gone", rel(groupFile), "gb@g.us\n")
		backupHolds(t, state, "gone", rel(recordA), string(recordABytes))
		if statedir.FileExists(wake) {
			t.Fatal("the queued wake of closed session 3 is still there")
		}
		backupHolds(t, state, "gone", rel(wake), "wake\n")
	})

	t.Run("a group made while the list is read keeps its session", func(t *testing.T) {
		s, wa, state := goneRig(t)
		wa.joined = map[string]string{"cb@g.us": "b", "keep@g.us": "k", "keep2@g.us": "k2"}
		// A start lands while WhatsApp answers: its group is new, so the list cannot hold it yet.
		wa.onJoined = func() {
			bindSession(t, state, "7", goneB)
			if err := os.WriteFile(filepath.Join(statedir.SessionDir(state, 7), "group"), []byte("fresh@g.us\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}

		wsops.DropGoneGroups(context.Background(), s.wa, s.dir)

		if got := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, 7), "group")); got != "fresh@g.us" {
			t.Fatalf("session 7 group %q, want the fresh session kept", got)
		}
		if statedir.FileExists(statedir.SessionDir(state, 3)) {
			t.Fatal("session 3 with a gone group is still there")
		}
	})

	// Each row changes the saved state while WhatsApp answers. The drop must act only on what
	// still holds the scanned value, and still drop the gone items nobody touched.
	writeGroup := func(t *testing.T, state string, n int, group string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(statedir.SessionDir(state, n), "group"), []byte(group+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	changeRecord := func(t *testing.T, state, id string, change func(*workspaces.Workspace)) {
		t.Helper()
		if _, err := workspaces.Update(state, id, change); err != nil {
			t.Fatal(err)
		}
	}
	sessionGroup := func(state string, n int) string {
		return strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, n), "group"))
	}
	for _, row := range []struct {
		name   string
		during func(t *testing.T, state string)
		check  func(t *testing.T, state string)
	}{
		{
			name: "a community replaced during the read is kept",
			during: func(t *testing.T, state string) {
				// A start found community ca gone and made a new one, as replaceCommunity does.
				changeRecord(t, state, goneA, func(w *workspaces.Workspace) { w.Community, w.Announcement = "ca2@g.us", "aa2@g.us" })
			},
			check: func(t *testing.T, state string) {
				a, err := workspaces.LoadIn(state, goneA)
				if err != nil {
					t.Fatalf("record A with its new community was removed: %v", err)
				}
				if a.Community != "ca2@g.us" || a.Announcement != "aa2@g.us" {
					t.Fatalf("ws A %+v, want the new community and Announcement kept", a)
				}
				if statedir.FileExists(statedir.SessionDir(state, 3)) {
					t.Fatal("unchanged session 3 with a gone group is still there")
				}
			},
		},
		{
			name: "an Announcement replaced during the read is kept",
			during: func(t *testing.T, state string) {
				changeRecord(t, state, goneB, func(w *workspaces.Workspace) { w.Announcement = "ab2@g.us" })
			},
			check: func(t *testing.T, state string) {
				b, err := workspaces.LoadIn(state, goneB)
				if err != nil {
					t.Fatal(err)
				}
				if b.Announcement != "ab2@g.us" {
					t.Fatalf("ws B Announcement %q, want the new one kept", b.Announcement)
				}
				if _, err := os.Stat(func() string { p, _ := workspaces.PathIn(state, goneA); return p }()); !os.IsNotExist(err) {
					t.Fatalf("unchanged record A with a gone community is still there: %v", err)
				}
			},
		},
		{
			name: "a session attached to a new group during the read stays",
			during: func(t *testing.T, state string) {
				// The user moved session 3 to group f, as attachMove does.
				writeGroup(t, state, 3, "f@g.us")
			},
			check: func(t *testing.T, state string) {
				if got := sessionGroup(state, 3); got != "f@g.us" {
					t.Fatalf("session 3 group %q, want it kept in its new group", got)
				}
				if statedir.FileExists(statedir.SessionDir(state, 6)) {
					t.Fatal("unchanged dispatcher 6 with a gone Announcement is still there")
				}
			},
		},
		{
			name: "a closed number taken by a new start during the read stays",
			during: func(t *testing.T, state string) {
				// Session 3 closed and a new start took its number with a group of its own.
				if err := os.RemoveAll(statedir.SessionDir(state, 3)); err != nil {
					t.Fatal(err)
				}
				bindSession(t, state, "3", goneC)
				writeGroup(t, state, 3, "new3@g.us")
			},
			check: func(t *testing.T, state string) {
				if got := sessionGroup(state, 3); got != "new3@g.us" {
					t.Fatalf("session 3 group %q, want the new live session kept", got)
				}
				if statedir.FileExists(statedir.SessionDir(state, 6)) {
					t.Fatal("unchanged dispatcher 6 with a gone Announcement is still there")
				}
			},
		},
		{
			name: "a parked entry replaced during the read stays",
			during: func(t *testing.T, state string) {
				if err := removeParked(state, "p1@g.us"); err != nil {
					t.Fatal(err)
				}
				if err := addParked(state, workspaces.ParkedGroup{ID: "p1@g.us", Number: 3, Parked: time.Now().Add(time.Minute)}); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, state string) {
				list, err := parking.LoadParked(state)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(list, func(p workspaces.ParkedGroup) bool { return p.ID == "p1@g.us" && p.Number == 3 }) {
					t.Fatalf("parked %+v, want the new p1 entry kept", list)
				}
			},
		},
		{
			name: "a gone item saved again with the same value is still dropped",
			during: func(t *testing.T, state string) {
				// A rewrite that keeps the gone ids is not a change: the drop still goes ahead.
				changeRecord(t, state, goneA, func(w *workspaces.Workspace) { w.Name = "a again" })
				writeGroup(t, state, 3, "gb@g.us")
			},
			check: func(t *testing.T, state string) {
				if _, err := os.Stat(func() string { p, _ := workspaces.PathIn(state, goneA); return p }()); !os.IsNotExist(err) {
					t.Fatalf("record A with a gone community is still there: %v", err)
				}
				if statedir.FileExists(statedir.SessionDir(state, 3)) {
					t.Fatal("session 3 still in its gone group is still there")
				}
				list, err := parking.LoadParked(state)
				if err != nil {
					t.Fatal(err)
				}
				if len(list) != 1 || list[0].ID != "p2@g.us" {
					t.Fatalf("parked %+v, want only p2", list)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, wa, state := goneRig(t)
			wa.joined = map[string]string{"cb@g.us": "b", "keep@g.us": "k", "keep2@g.us": "k2", "p2@g.us": "walkie free 2"}
			wa.onJoined = func() { row.during(t, state) }

			wsops.DropGoneGroups(context.Background(), s.wa, s.dir)

			row.check(t, state)
		})
	}

	t.Run("a delete or the linked account leaving starts a drop", func(t *testing.T) {
		group := types.NewJID("g1", types.GroupServer)
		me := types.NewJID("628001", types.DefaultUserServer)
		other := types.NewJID("628002", types.DefaultUserServer)
		user, lid := me.String(), "1001@lid"
		for _, row := range []struct {
			name string
			ev   *events.GroupInfo
			want bool
		}{
			{"delete", &events.GroupInfo{JID: group, Delete: &types.GroupDelete{Deleted: true}}, true},
			{"own leave", &events.GroupInfo{JID: group, Leave: []types.JID{me}}, true},
			{"another member leaves", &events.GroupInfo{JID: group, Leave: []types.JID{other}}, false},
			{"a topic change", &events.GroupInfo{JID: group, Topic: &types.GroupTopic{Topic: "x"}}, false},
		} {
			if got := chatgroups.GroupLeftOrDeleted(row.ev, user, lid); got != row.want {
				t.Fatalf("%s: got %v, want %v", row.name, got, row.want)
			}
		}
	})
}
