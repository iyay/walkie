package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// noSharedGroup reads the group file of every session folder, the numbered ones and the ones
// a prune, a lifecycle.FreeDead or a Codex exit moved aside, and fails when two of them name one group.
// It logs what each folder names, so a run with -v lists the state after each step.
func noSharedGroup(t *testing.T, dir, step string) map[string]string {
	t.Helper()
	folders, _ := filepath.Glob(filepath.Join(dir, "sessions", "*"))
	claimed, _ := filepath.Glob(filepath.Join(dir, "codex-exits", "claimed-*"))
	byFolder := map[string]string{}
	owner := map[string]string{}
	for _, d := range append(folders, claimed...) {
		g := strings.TrimSpace(statedir.SessionFile(d, "group"))
		if g == "" {
			continue
		}
		name, _ := filepath.Rel(dir, d)
		byFolder[name] = g
		if other, ok := owner[g]; ok {
			t.Fatalf("%s: %s and %s both name group %s", step, other, name, g)
		}
		owner[g] = name
	}
	t.Logf("%s: %v", step, byFolder)
	return byFolder
}

// cutShortClose parks the group of session n through the daemon and leaves the session folder
// in place, as a close does when the CLI dies or the daemon answers an error after the park.
func cutShortClose(t *testing.T, s *server, dir string, n int) string {
	t.Helper()
	g := strings.TrimSpace(readSessionFile(t, dir, n, "group"))
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	return g
}

// stripCalls lists the park steps a call list made on group g.
func stripCalls(calls []string, g string) []string {
	var strips []string
	for _, c := range calls {
		for _, step := range []string{"unpin ", "clear ", "photo ", "rename ", "archive ", "unlink "} {
			if strings.HasPrefix(c, step) && strings.Contains(c, g) {
				strips = append(strips, c)
			}
		}
	}
	return strips
}

func forgetCalls(wa *fakeWA) {
	wa.mu.Lock()
	wa.calls = nil
	wa.mu.Unlock()
}

// A take must never hand out a parked group that a session folder still names, wherever that
// folder sits, and a folder it cannot read means it cannot tell which group is free.
func TestTakeSkipsAParkedGroupASessionFolderStillNames(t *testing.T) {
	cases := []struct {
		name   string
		folder string // where the folder that names the oldest parked group sits
	}{
		{name: "a numbered session folder", folder: "sessions/1"},
		{name: "a folder prune claimed", folder: "sessions/.prune-1-77"},
		{name: "a folder freeDead moved aside", folder: "sessions/.old-1-77"},
		{name: "a folder a Codex exit claimed", folder: "codex-exits/claimed-op1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir, _, parked := takeRig(t, 2)
			d := filepath.Join(dir, tc.folder)
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := statedir.WriteFile(filepath.Join(d, "group"), parked[0]+"\n"); err != nil {
				t.Fatal(err)
			}
			r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace})
			if !r.OK || r.ID != parked[1] {
				t.Fatalf("take = %+v, want the next parked group %s", r, parked[1])
			}
			if got := parkedIDs(t, dir); !slices.Equal(got, []string{parked[0]}) {
				t.Fatalf("parked list %v, want the named group %s kept", got, parked[0])
			}
		})
	}
	t.Run("only named groups are parked", func(t *testing.T) {
		s, wa, dir, _, parked := takeRig(t, 1)
		if err := os.MkdirAll(statedir.SessionDir(dir, 4), 0o700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 4), "group"), parked[0]+"\n")
		r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace})
		if !r.OK || r.ID != "" || !strings.HasPrefix(r.Status, "none") {
			t.Fatalf("take = %+v, want none so a create may follow", r)
		}
		if len(fakeCalls(wa)) != 0 || len(claimIDs(t, dir)) != 0 || !slices.Equal(parkedIDs(t, dir), parked) {
			t.Fatalf("calls %v claims %v parked %v, want nothing touched", fakeCalls(wa), claimIDs(t, dir), parkedIDs(t, dir))
		}
	})
	t.Run("a session folder that cannot be read", func(t *testing.T) {
		s, wa, dir, _, parked := takeRig(t, 1)
		// A group file that is a folder cannot be read, so it may name any group.
		if err := os.MkdirAll(filepath.Join(statedir.SessionDir(dir, 2), "group"), 0o700); err != nil {
			t.Fatal(err)
		}
		r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace})
		if !r.OK || r.ID != "" || !strings.HasPrefix(r.Status, "none") {
			t.Fatalf("take = %+v, want none", r)
		}
		if len(fakeCalls(wa)) != 0 || !slices.Equal(parkedIDs(t, dir), parked) {
			t.Fatalf("calls %v parked %v, want the group kept parked", fakeCalls(wa), parkedIDs(t, dir))
		}
	})
}

// A start whose only parked groups are still named by half-closed sessions makes a new group.
func TestStartCreatesWhenEveryParkedGroupIsStillNamed(t *testing.T) {
	t.Run("the stale folder has the lower number", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "one")
		g1 := cutShortClose(t, s, dir, 1)
		noSharedGroup(t, dir, "after cut-short close 1")
		made := len(wa.madeNames)
		if n := startSession(t, dir, "two"); n != "2" {
			t.Fatalf("second start got #%s", n)
		}
		if g2 := strings.TrimSpace(readSessionFile(t, dir, 2, "group")); g2 == "" || g2 == g1 || len(wa.madeNames) != made+1 {
			t.Fatalf("session 2 group %q, made %v; want a new group, not %s", g2, wa.madeNames[made:], g1)
		}
		if !slices.Equal(parkedIDs(t, dir), []string{g1}) {
			t.Fatalf("parked %v, want %s kept", parkedIDs(t, dir), g1)
		}
		noSharedGroup(t, dir, "after start 2")
	})
	t.Run("the stale folder has the higher number", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "one")
		startSession(t, dir, "two")
		g1 := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
		g2 := cutShortClose(t, s, dir, 2)
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("close 1: exit %d %q %q", code, out, errOut)
		}
		noSharedGroup(t, dir, "after cut-short close 2 and close 1")
		startSession(t, dir, "three")
		// g2 was parked first, but session 2 still names it, so the start takes g1.
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != g1 {
			t.Fatalf("session 1 group %q, want %s and never %s", got, g1, g2)
		}
		noSharedGroup(t, dir, "after start 3")
	})
}

// The retry of a close that was cut short after the park only finishes the saves: it strips
// nothing, so it can never strip a group a new session holds.
func TestCloseRetryOfACutShortCloseFinishesWithoutStripping(t *testing.T) {
	for _, daemonErr := range []bool{false, true} {
		name := "the CLI died after the park"
		if daemonErr {
			name = "the daemon answered an error after the park"
		}
		t.Run(name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			serveTest(t, s, dir)
			t.Setenv("WALKIE_HARNESS", "Claude Code")
			startSession(t, dir, "one")
			g1 := cutShortClose(t, s, dir, 1)
			if daemonErr {
				// The park was recorded but state/groups was not saved, so it still lists g1.
				set, community, err := clienv.GroupsIn(s.dir)
				if err != nil {
					t.Fatal(err)
				}
				set[g1] = true
				if err := clienv.SaveGroups(s.dir, set, community); err != nil {
					t.Fatal(err)
				}
			}
			startSession(t, dir, "two")
			g2 := strings.TrimSpace(readSessionFile(t, dir, 2, "group"))
			noSharedGroup(t, dir, "after cut-short close 1 and start 2")
			forgetCalls(wa)
			code, out, errOut := runTestCLI(t, dir, "close", "1")
			if code != 0 || !strings.Contains(out, "session #1: parked its group") {
				t.Fatalf("retry close 1: exit %d %q %q", code, out, errOut)
			}
			if strips := append(stripCalls(fakeCalls(wa), g1), stripCalls(fakeCalls(wa), g2)...); len(strips) != 0 {
				t.Fatalf("the retry ran park steps again: %v", strips)
			}
			if _, err := os.Stat(statedir.SessionDir(dir, 1)); !os.IsNotExist(err) {
				t.Fatalf("the retry kept the folder: %v", err)
			}
			if set, _, _ := clienv.GroupsIn(s.dir); set[g1] || !set[g2] || !slices.Equal(parkedIDs(t, dir), []string{g1}) {
				t.Fatalf("state/groups %v parked %v, want %s parked and %s live", set, parkedIDs(t, dir), g1, g2)
			}
			noSharedGroup(t, dir, "after retry close 1")
			startSession(t, dir, "three")
			if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != g1 {
				t.Fatalf("start 3 group %q, want the parked %s", got, g1)
			}
			noSharedGroup(t, dir, "after start 3")
		})
	}
}

// Prune of a session whose close was cut short after the park ends it with no leave, since the
// daemon never leaves a parked group, and the group stays parked for the next session.
func TestPruneOfAHalfClosedSessionEndsItWithoutALeave(t *testing.T) {
	t.Run("the group is parked", func(t *testing.T) {
		useDeadClaimPid(t)
		s, wa, dir, g := pruneRig(t)
		cutShortClose(t, s, dir, 1)
		forgetCalls(wa)
		code, out, errOut := runTestCLI(t, dir, "prune", "--yes")
		if code != 0 || !strings.Contains(out, "session #1: its group is already parked") || !strings.Contains(out, "removed") {
			t.Fatalf("prune --yes: exit %d %q %q", code, out, errOut)
		}
		if len(wa.left) != 0 || len(stripCalls(fakeCalls(wa), g)) != 0 {
			t.Fatalf("left %v calls %v, want no leave and no park steps", wa.left, fakeCalls(wa))
		}
		if _, err := os.Stat(statedir.SessionDir(dir, 1)); !os.IsNotExist(err) {
			t.Fatalf("prune kept the folder: %v", err)
		}
		if !slices.Equal(parkedIDs(t, dir), []string{g}) {
			t.Fatalf("parked %v, want %s kept", parkedIDs(t, dir), g)
		}
		noSharedGroup(t, dir, "after prune")
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "next")
		noSharedGroup(t, dir, "after start")
	})
	t.Run("the parked list cannot be read", func(t *testing.T) {
		useDeadClaimPid(t)
		s, wa, dir, g := pruneRig(t)
		cutShortClose(t, s, dir, 1)
		breakParkedList(t, dir)
		code, out, _ := runTestCLI(t, dir, "prune", "--yes")
		// The old way: the leave goes to the daemon, which cannot prove the group is free.
		if code == 0 || strings.Contains(out, "already parked") || !strings.Contains(out, "NOT CLOSED") {
			t.Fatalf("prune --yes: exit %d %q, want the leave refused as before", code, out)
		}
		if len(wa.left) != 0 || strings.TrimSpace(readSessionFile(t, dir, 1, "group")) != g {
			t.Fatalf("left %v, session 1 group %q; want the session kept with %s", wa.left, readSessionFile(t, dir, 1, "group"), g)
		}
		noSharedGroup(t, dir, "after a refused prune")
	})
}

// lifecycle.FreeDead of a half-closed session parks nothing again: the group stays parked, and only once
// the folder is gone may a start take it.
func TestFreeDeadOfAHalfClosedSessionKeepsTheGroupParked(t *testing.T) {
	s, wa, dir, g := pruneRig(t)
	cutShortClose(t, s, dir, 1)
	forgetCalls(wa)
	if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if len(wa.left) != 0 || len(stripCalls(fakeCalls(wa), g)) != 0 {
		t.Fatalf("left %v calls %v, want no leave and no park steps", wa.left, fakeCalls(wa))
	}
	if !slices.Equal(parkedIDs(t, dir), []string{g}) || len(orphanIDs(dir)) != 0 {
		t.Fatalf("parked %v orphans %v, want %s parked and no old id", parkedIDs(t, dir), orphanIDs(dir), g)
	}
	if set, _, _ := clienv.GroupsIn(s.dir); set[g] {
		t.Fatalf("state/groups still lists the parked group %s", g)
	}
	noSharedGroup(t, dir, "after lifecycle.FreeDead 1")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "next")
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != g {
		t.Fatalf("start group %q, want the parked %s", got, g)
	}
	noSharedGroup(t, dir, "after start")
}

// A leave waits on WhatsApp, and a start can bind a group meanwhile. Prune must see that before
// the next leave, not trust what it read before the first one.
func TestPruneLeftoversReadsTheSessionsAgainBeforeEachLeave(t *testing.T) {
	cases := []struct {
		name     string
		bind     func(t *testing.T, dir, g string)
		wantLine string
	}{
		{
			name: "a session saves the group",
			bind: func(t *testing.T, dir, g string) {
				if err := os.MkdirAll(statedir.SessionDir(dir, 3), 0o700); err != nil {
					t.Error(err)
				}
				if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 3), "group"), g+"\n"); err != nil {
					t.Error(err)
				}
			},
			wantLine: "old group %s is the group of a session",
		},
		{
			name: "a pending record names the group",
			bind: func(t *testing.T, dir, g string) {
				if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: g, Workspace: parkTestWorkspace}); err != nil {
					t.Error(err)
				}
			},
			wantLine: "old group %s waits for its agent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			serveTest(t, s, dir)
			first := makeGroup(t, s, "#2 old")
			second := makeGroup(t, s, "#3 old")
			statedir.WriteFile(filepath.Join(dir, "orphan-groups"), first+"\n"+second+"\n")
			wa.onLeave = func(jid string) {
				if jid == first {
					tc.bind(t, dir, second)
				}
			}
			c := newCLI(dir)
			var out strings.Builder
			c.Out = &out
			lifecycle.PruneLeftovers(&c.Env, context.Background())
			if !slices.Equal(wa.left, []string{first}) {
				t.Fatalf("left %v, want only %s; printed %q", wa.left, first, out.String())
			}
			if want := strings.Replace(tc.wantLine, "%s", second, 1); !strings.Contains(out.String(), want) {
				t.Fatalf("printed %q, want %q", out.String(), want)
			}
			noSharedGroup(t, dir, "after prune leftovers")
		})
	}
}
