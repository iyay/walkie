package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/parking"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

func owedIDs(t *testing.T, dir string) []string {
	t.Helper()
	ids, err := parking.LoadUnarchiveOwed(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// failedTakes takes n groups while the unarchive fails, so each is claimed and owed. The
// fake works again after that and has no calls on record.
func failedTakes(t *testing.T, n int) (*server, *fakeWA, string, []string) {
	t.Helper()
	s, wa, dir, _, parked := takeRig(t, n)
	wa.unarchiveErr = errors.New("app state conflict")
	for range parked {
		if r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace}); !r.OK || r.ID == "" {
			t.Fatalf("take = %+v", r)
		}
	}
	wa.mu.Lock()
	wa.unarchiveErr = nil
	wa.calls = nil
	wa.mu.Unlock()
	if got := owedIDs(t, dir); !slices.Equal(got, parked) {
		t.Fatalf("owed list %v, want %v", got, parked)
	}
	return s, wa, dir, parked
}

// bindToSession ends the claim of g and makes session n name it, as a session that saved its
// group does.
func bindToSession(t *testing.T, dir, g string, n int) {
	t.Helper()
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		t.Fatal(err)
	}
	rest := slices.DeleteFunc(slices.Clone(claims), func(c workspaces.ParkedClaim) bool { return c.ID == g })
	if err := parking.SaveClaims(dir, rest); err != nil {
		t.Fatal(err)
	}
	writeSessionGroup(t, dir, n, g)
}

func TestUnarchiveOwedPassKeepsAFailedIdAndTheNextWorkingPassLandsIt(t *testing.T) {
	s, wa, dir, parked := failedTakes(t, 1)
	g := parked[0]
	bindToSession(t, dir, g, 1)
	wa.mu.Lock()
	wa.unarchiveErr = errors.New("app state conflict")
	wa.mu.Unlock()
	log := stderrOf(t, func() { s.retryOwedUnarchives(context.Background()) })
	if got := owedIDs(t, dir); !slices.Equal(got, []string{g}) {
		t.Fatalf("owed list after a failed pass %v, want %s kept", got, g)
	}
	if n := strings.Count(log, "walkie: unarchive retry: still owed, tried again later: "+g); n != 1 {
		t.Fatalf("log has %d still-owed lines for %s, want 1: %q", n, g, log)
	}
	wa.mu.Lock()
	wa.unarchiveErr = nil
	wa.mu.Unlock()
	// The working pass is the one the minute loop runs.
	log = stderrOf(t, func() {
		s.closeIntake()
		s.runCommunityIcons()
	})
	if got := owedIDs(t, dir); len(got) != 0 {
		t.Fatalf("owed list after a working pass %v, want it empty", got)
	}
	// The loop also paints icons, so only the unarchive calls are compared.
	calls := slices.DeleteFunc(fakeCalls(wa), func(c string) bool { return !strings.HasPrefix(c, "unarchive ") })
	if want := []string{"unarchive " + g, "unarchive " + g}; !slices.Equal(calls, want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	if strings.Contains(log, "still owed") {
		t.Fatalf("a working pass logged %q", log)
	}
}

// A start that holds the group keeps its owed id and gets no call: right after a take the
// group is only claimed, and in the /start window only a pending record names it. When the
// agent binds and a session names it, the next pass unarchives it once.
func TestUnarchiveOwedPassKeepsTheIdWhileAStartHoldsTheGroup(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir, g string)
		bind  func(t *testing.T, dir, g string)
	}{
		{"claimed by the take", func(*testing.T, string, string) {}, func(t *testing.T, dir, g string) {
			bindToSession(t, dir, g, 2)
		}},
		{"named by a pending start record", func(t *testing.T, dir, g string) {
			// What launchFromChat does: the record goes in and the claim goes out.
			if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: g, Workspace: parkTestWorkspace}); err != nil {
				t.Fatal(err)
			}
			if err := parking.DropClaim(dir, g); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, dir, g string) {
			writeSessionGroup(t, dir, 2, g)
			if err := chatgroups.DropPendingGroup(dir, g); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, parked := failedTakes(t, 2)
			c.setup(t, dir, parked[0])
			bindToSession(t, dir, parked[1], 1)
			s.retryOwedUnarchives(context.Background())
			if got := owedIDs(t, dir); !slices.Equal(got, []string{parked[0]}) {
				t.Fatalf("owed list %v, want %s kept", got, parked[0])
			}
			if want := []string{"unarchive " + parked[1]}; !slices.Equal(fakeCalls(wa), want) {
				t.Fatalf("calls %v, want only %v", fakeCalls(wa), want)
			}
			c.bind(t, dir, parked[0])
			s.retryOwedUnarchives(context.Background())
			if got := owedIDs(t, dir); len(got) != 0 {
				t.Fatalf("owed list after the bind %v, want it empty", got)
			}
			if want := []string{"unarchive " + parked[1], "unarchive " + parked[0]}; !slices.Equal(fakeCalls(wa), want) {
				t.Fatalf("calls %v, want %v", fakeCalls(wa), want)
			}
		})
	}
}
