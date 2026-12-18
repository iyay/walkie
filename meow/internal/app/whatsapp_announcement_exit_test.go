package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/lifecycle"
	"walkie/internal/orderbook"
	"walkie/internal/wire"

	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// workerAtWork shows work on the worker's screen alone. The dispatcher keeps the rig's idle
// screen.
func workerAtWork(t *testing.T) {
	t.Helper()
	old := terminals.PaneWorkOf
	terminals.PaneWorkOf = func(ctx context.Context, d string) (bool, string) {
		if filepath.Base(d) == "1" {
			return true, "a turn is at work"
		}
		return old(ctx, d)
	}
	t.Cleanup(func() { terminals.PaneWorkOf = old })
}

func saidIn(wa *fakeWA, text string) bool {
	return slices.ContainsFunc(wa.sentLines(), func(l string) bool { return strings.Contains(l, text) })
}

// workspaceKept says whether the workspace record is still on disk.
func workspaceKept(t *testing.T, dir string, ws workspaces.Workspace) bool {
	t.Helper()
	path, err := workspaces.PathIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(path)
	return err == nil
}

// nothingRemoved fails when anything of the workspace went away.
func nothingRemoved(t *testing.T, dir string, ws workspaces.Workspace, wa *fakeWA, r exitWordRig) {
	t.Helper()
	if !workspaceKept(t, dir, ws) || len(wa.left) != 0 || len(*r.killed) != 0 {
		t.Fatalf("kept %v left %v killed %v; sent %q", workspaceKept(t, dir, ws), wa.left, *r.killed, wa.sentLines())
	}
	for _, n := range []string{"1", "2"} {
		if _, err := os.Stat(filepath.Join(dir, "sessions", n)); err != nil {
			t.Fatalf("session %s: %v", n, err)
		}
	}
	if w, err := workspaces.LoadIn(dir, ws.ID); err != nil || w.Removing {
		t.Fatalf("record %+v %v", w, err)
	}
}

const confirmLine = "Send /exit again within 2 minutes to remove workspace shop-api: every group here and this community go away."

func TestAFirstExitInTheAnnouncementOnlyAsks(t *testing.T) {
	for _, word := range []string{"/exit", "exit", "keluar"} {
		t.Run(word, func(t *testing.T) {
			s, wa, dir, ws, r := announcedDispatcherRig(t)
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: word})
			nothingRemoved(t, dir, ws, wa, r)
			if lines := wa.sentLines(); len(lines) != 1 || !strings.Contains(lines[0], confirmLine) {
				t.Fatalf("sent %q", lines)
			}
		})
	}
}

func TestTwoExitsInTheAnnouncementRemoveTheWorkspace(t *testing.T) {
	s, wa, dir, ws, r := announcedDispatcherRig(t)
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "/exit"})
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "y", Text: "keluar"})
	if !saidIn(wa, "Removing workspace shop-api...") {
		t.Fatalf("sent %q", wa.sentLines())
	}
	if workspaceKept(t, dir, ws) {
		t.Fatalf("record kept; sent %q", wa.sentLines())
	}
	// Every other group goes first and the Announcement last, so the community goes with it.
	if len(wa.left) == 0 || wa.left[len(wa.left)-1] != ws.Announcement || !slices.Contains(wa.left, ws.Groups[0]) {
		t.Fatalf("left %v", wa.left)
	}
	for _, n := range []string{"1", "2"} {
		if _, err := os.Stat(filepath.Join(dir, "sessions", n)); err == nil {
			t.Fatalf("session %s kept", n)
		}
	}
	// The dispatcher was the idle harness walkie could prove, so it is ended.
	if len(*r.killed) != 1 || (*r.killed)[0] != 9800002 {
		t.Fatalf("killed %v", *r.killed)
	}
}

func TestExitInTheAnnouncementKeepsAHarnessItCannotProve(t *testing.T) {
	s, wa, dir, ws, r := announcedDispatcherRig(t)
	// A start time that is not the process's own: the pid may belong to someone else now.
	statedir.WriteFile(filepath.Join(dir, "sessions", "2", "harness-pid"), `{"pid":9800002,"start":1}`+"\n")
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "exit"})
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "y", Text: "exit"})
	if workspaceKept(t, dir, ws) || len(*r.killed) != 0 {
		t.Fatalf("kept %v killed %v; sent %q", workspaceKept(t, dir, ws), *r.killed, wa.sentLines())
	}
}

func TestExitInTheAnnouncementRefusesAndDropsTheConfirm(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *server, dir string, ws workspaces.Workspace, r exitWordRig) func()
		says  []string
	}{
		{"the dispatcher has open work", func(t *testing.T, s *server, dir string, ws workspaces.Workspace, r exitWordRig) func() {
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "w", Text: "check the workers"})
			return func() { clearOpenOrders(t, dir, 2) }
		}, []string{lifecycle.BusyNote("exit")}},
		{"the dispatcher screen works", func(t *testing.T, s *server, dir string, ws workspaces.Workspace, r exitWordRig) func() {
			r.newCatch.screen = claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)
			return func() { r.newCatch.screen = "" }
		}, []string{"exit: the agent's terminal is not ready (the prompt is grey, so a turn runs). Send /exit again when it is."}},
		{"the dispatcher has an open order and its screen works", func(t *testing.T, s *server, dir string, ws workspaces.Workspace, r exitWordRig) func() {
			if err := orderbook.WriteOrders(dir, 2, []orderbook.OpenOrder{{ID: "O1"}}); err != nil {
				t.Fatal(err)
			}
			r.newCatch.screen = claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)
			return func() {
				clearOpenOrders(t, dir, 2)
				r.newCatch.screen = ""
			}
		}, []string{"exit: the agent's terminal is not ready (the prompt is grey, so a turn runs). Send /exit again when it is."}},
		{"a worker works", func(t *testing.T, s *server, dir string, ws workspaces.Workspace, r exitWordRig) func() {
			old := terminals.PaneWorkOf
			workerAtWork(t)
			return func() { terminals.PaneWorkOf = old }
		}, []string{"session #1 is working:", "Nothing removed."}},
	} {
		for _, second := range []bool{false, true} {
			name := tc.name + "/first exit"
			if second {
				name = tc.name + "/second exit"
			}
			t.Run(name, func(t *testing.T) {
				s, wa, dir, ws, r := announcedDispatcherRig(t)
				if second {
					s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "a", Text: "/exit"})
				}
				undo := tc.setup(t, s, dir, ws, r)
				s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "/exit"})
				nothingRemoved(t, dir, ws, wa, r)
				for _, want := range tc.says {
					if !saidIn(wa, want) {
						t.Fatalf("sent %q, want %q", wa.sentLines(), want)
					}
				}
				// The refusal dropped any confirm, so the next exit only asks again.
				undo()
				before := len(wa.sentLines())
				s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "z", Text: "/exit"})
				nothingRemoved(t, dir, ws, wa, r)
				if lines := wa.sentLines(); len(lines) != before+1 || !strings.Contains(lines[before], confirmLine) {
					t.Fatalf("sent %q", lines)
				}
			})
		}
	}
}

func TestAnOldOrForgottenConfirmOnlyAsksAgain(t *testing.T) {
	t.Run("older than 2 minutes", func(t *testing.T) {
		s, wa, dir, ws, r := announcedDispatcherRig(t)
		now := time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)
		old := announcementExitNow
		announcementExitNow = func() time.Time { return now }
		t.Cleanup(func() { announcementExitNow = old })
		s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "/exit"})
		now = now.Add(2*time.Minute + time.Second)
		s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "y", Text: "/exit"})
		nothingRemoved(t, dir, ws, wa, r)
		if lines := wa.sentLines(); len(lines) != 2 || !strings.Contains(lines[1], confirmLine) {
			t.Fatalf("sent %q", lines)
		}
	})
	t.Run("a daemon restart", func(t *testing.T) {
		s, wa, dir, ws, r := announcedDispatcherRig(t)
		s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "/exit"})
		// A new daemon on the same state keeps nothing of the old one's memory.
		again, wa2, _ := newTestServer(t)
		again.dir = dir
		again.background = func(f func()) { f() }
		again.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "y", Text: "/exit"})
		nothingRemoved(t, dir, ws, wa, r)
		if lines := wa2.sentLines(); len(lines) != 1 || !strings.Contains(lines[0], confirmLine) {
			t.Fatalf("sent %q", lines)
		}
	})
}

func TestAnExitWhileTheRemovalRunsStartsNothing(t *testing.T) {
	s, wa, dir, ws, r := announcedDispatcherRig(t)
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "/exit"})
	release := holdAnnouncementExit(s, ws.Announcement)
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "y", Text: "/exit"})
	release()
	nothingRemoved(t, dir, ws, wa, r)
	if !saidIn(wa, "exit: the removal is already running.") {
		t.Fatalf("sent %q", wa.sentLines())
	}
}

func TestAFailedRemovalSaysWhyAndKeepsTheMark(t *testing.T) {
	s, wa, dir, ws, r := announcedDispatcherRig(t)
	wa.leaveErrFor = map[string]bool{ws.Groups[0]: true}
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "/exit"})
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "y", Text: "/exit"})
	if !saidIn(wa, "exit: the workspace was not removed:") {
		t.Fatalf("sent %q", wa.sentLines())
	}
	w, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil || !w.Removing {
		t.Fatalf("record %+v %v", w, err)
	}
	if slices.Contains(wa.left, ws.Announcement) || len(*r.killed) != 0 {
		t.Fatalf("left %v killed %v", wa.left, *r.killed)
	}
}

// clearOpenOrders takes session n's queued and open orders away, as an answer would.
func clearOpenOrders(t *testing.T, dir string, n int) {
	t.Helper()
	for _, name := range []string{"queue.jsonl", "open-orders"} {
		if err := os.Remove(filepath.Join(dir, "sessions", strconv.Itoa(n), name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

// holdAnnouncementExit marks a removal as running in chat, the way a slow one would be, and
// gives back the call that ends it.
func holdAnnouncementExit(s *server, chat string) func() {
	if !announcementExits.start(s, chat) {
		panic("a removal already runs")
	}
	return func() { announcementExits.finish(s, chat) }
}

// A removal acts on one record and closes the session the router named. Both must point at the
// same workspace, or two exits could remove one workspace and end another one's dispatcher.
func TestExitInTheAnnouncementNeedsOneOwningRecord(t *testing.T) {
	for _, second := range []bool{false, true} {
		name := "first exit"
		if second {
			name = "second exit"
		}
		t.Run("two records name the Announcement/"+name, func(t *testing.T) {
			s, wa, dir, ws, r := announcedDispatcherRig(t)
			if second {
				s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "a", Text: "/exit"})
			}
			other := savedWorkspace(t, dir, "other")
			other.Announcement, other.DispatcherSession = ws.Announcement, 2
			if err := workspaces.SaveIn(dir, other); err != nil {
				t.Fatal(err)
			}
			// The router may refuse a chat two records claim, or still name a dispatcher for it,
			// depending on which record it reads first. The handler must refuse either way.
			s.exitFromAnnouncement(2, ws.Announcement)
			nothingRemoved(t, dir, ws, wa, r)
			if !workspaceKept(t, dir, other) {
				t.Fatal("the other record went")
			}
			// A chat the router refuses takes no send, so the refusal is read where it is made.
			if _, why := announcementOwner(dir, 2, ws.Announcement); why != "more than one workspace record names this Announcement." {
				t.Fatalf("refusal %q", why)
			}
			if saidIn(wa, "Removing workspace") {
				t.Fatalf("sent %q", wa.sentLines())
			}
			// Once only one record names it, the refusals left no confirm behind.
			path, err := workspaces.PathIn(dir, other.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			before := len(wa.sentLines())
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "z", Text: "/exit"})
			nothingRemoved(t, dir, ws, wa, r)
			if lines := wa.sentLines(); len(lines) != before+1 || !strings.Contains(lines[before], confirmLine) {
				t.Fatalf("sent %q", lines)
			}
		})
		t.Run("the record names another dispatcher/"+name, func(t *testing.T) {
			s, wa, dir, ws, r := announcedDispatcherRig(t)
			if second {
				s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "a", Text: "/exit"})
			}
			// The router read session 2 before the record changed under it.
			if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 5 }); err != nil {
				t.Fatal(err)
			}
			s.exitFromAnnouncement(2, ws.Announcement)
			_, why := announcementOwner(dir, 2, ws.Announcement)
			if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 2 }); err != nil {
				t.Fatal(err)
			}
			nothingRemoved(t, dir, ws, wa, r)
			if why != "the dispatcher on record is not session #2." || saidIn(wa, "Removing workspace") {
				t.Fatalf("refusal %q sent %q", why, wa.sentLines())
			}
			before := len(wa.sentLines())
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "z", Text: "/exit"})
			nothingRemoved(t, dir, ws, wa, r)
			if lines := wa.sentLines(); len(lines) != before+1 || !strings.Contains(lines[before], confirmLine) {
				t.Fatalf("sent %q", lines)
			}
		})
	}
}
