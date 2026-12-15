package app

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/harnessrt"
	"walkie/internal/parking"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// unboundRig is a claimed group whose Codex launch opened a tmux terminal and never joined.
func unboundRig(t *testing.T) (*server, *fakeWA, string, *launchRecorder, chatgroups.PendingGroup) {
	t.Helper()
	s, wa, dir, rec, p := launchRig(t)
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
	wa.sent = nil
	p, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil {
		t.Fatal(err)
	}
	useUnboundScreen(t, "Error: No API key found for the selected model.\nsecret abc123\n", nil)
	useInstalled(t, "claude", "codex", "omp", "pi", "opencode")
	// The notice lists the terminals walkie can open, so every program is found here,
	// whatever this machine has.
	oldLook := platform.LookProgram
	platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
	t.Cleanup(func() { platform.LookProgram = oldLook })
	return s, wa, dir, rec, p
}

// useInstalled says which harness programs are found on the login PATH.
func useInstalled(t *testing.T, programs ...string) {
	t.Helper()
	old := phonestart.HarnessInstalled
	phonestart.HarnessInstalled = func(_, program string) bool { return slices.Contains(programs, program) }
	t.Cleanup(func() { phonestart.HarnessInstalled = old })
}

func TestUnboundSweepOneHarness(t *testing.T) {
	rig := func(t *testing.T) (*server, *fakeWA, string, *unboundStopper, chatgroups.PendingGroup) {
		s, wa, dir, rec, p := unboundRig(t)
		useInstalled(t, "codex")
		stopper := &unboundStopper{launchRecorder: rec}
		terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return stopper }
		if wa.facts == nil {
			wa.facts = map[string]wsops.GroupFacts{}
		}
		wa.facts[adoptGroup] = wsops.GroupFacts{Parent: adoptCommunity}
		return s, wa, dir, stopper, p
	}

	t.Run("the launch is stopped and the group parked with the reason", func(t *testing.T) {
		s, wa, dir, stopper, p := rig(t)
		s.sweepUnbound(context.Background(), p.ClaimedAt.Add(chatgroups.PendingGrace+time.Second))
		if len(stopper.wants) != 1 {
			t.Fatalf("stops %+v; sent %q", stopper.wants, wa.sent)
		}
		if parked, err := parking.HasParked(dir, adoptGroup); err != nil || !parked {
			t.Fatalf("parked %v %v; sent %q", parked, err, wa.sent)
		}
		if _, ok := pendingOf(t, dir); ok {
			t.Fatal("the claim file stays after the park")
		}
		if saved, _ := workspaces.LoadIn(dir, p.Workspace); saved.WorkerIndex(p.Launch) >= 0 {
			t.Fatalf("the stopped worker stays: %+v", saved.Workers)
		}
		note := strings.Join(wa.sent, "\n")
		for _, want := range []string{"> Error: No API key found", "No other harness is installed here", "This group is free"} {
			if !strings.Contains(note, want) {
				t.Fatalf("the park note lacks %q:\n%s", want, note)
			}
		}
		if strings.Index(note, "No other harness is installed here") > strings.Index(note, "This group is free") {
			t.Fatalf("the reason is not above the parked note:\n%s", note)
		}
	})

	t.Run("a failed stop leaves the group claimed", func(t *testing.T) {
		s, wa, dir, stopper, p := rig(t)
		stopper.refuse = true
		s.sweepUnbound(context.Background(), p.ClaimedAt.Add(chatgroups.PendingGrace+time.Second))
		if parked, _ := parking.HasParked(dir, adoptGroup); parked {
			t.Fatal("a group whose agent may still run was parked")
		}
		back, ok := pendingOf(t, dir)
		if !ok || back.Launch != p.Launch {
			t.Fatalf("claim %+v %v", back, ok)
		}
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "could not be stopped") || !strings.Contains(wa.sent[0], "> Error: No API key found") {
			t.Fatalf("sent %q", wa.sent)
		}
	})

	t.Run("an agent that joins during the sweep is not stopped", func(t *testing.T) {
		s, _, dir, stopper, p := rig(t)
		// The bind lands while the sweep reads the screen.
		old := phonestart.UnboundScreen
		phonestart.UnboundScreen = func(context.Context, terminals.PaneRecord) (string, error) {
			if path, err := chatgroups.PendingGroupPath(dir, adoptGroup); err == nil {
				os.Remove(path)
			}
			if _, err := workspaces.Update(dir, p.Workspace, func(cur *workspaces.Workspace) {
				i := cur.WorkerIndex(p.Launch)
				cur.Workers[i].Session, cur.Workers[i].Stage = 7, "registered"
			}); err != nil {
				t.Error(err)
			}
			return "Error: no key", nil
		}
		t.Cleanup(func() { phonestart.UnboundScreen = old })
		s.sweepUnbound(context.Background(), p.ClaimedAt.Add(chatgroups.PendingGrace+time.Second))
		if parked, _ := parking.HasParked(dir, adoptGroup); parked || len(stopper.wants) != 0 {
			t.Fatalf("a bound agent was stopped %+v or its group parked %v", stopper.wants, parked)
		}
	})

	t.Run("two installed harnesses never park", func(t *testing.T) {
		s, wa, dir, stopper, p := rig(t)
		useInstalled(t, "codex", "claude")
		s.sweepUnbound(context.Background(), p.ClaimedAt.Add(chatgroups.PendingGrace+time.Second))
		if parked, _ := parking.HasParked(dir, adoptGroup); parked || len(stopper.wants) != 0 {
			t.Fatalf("parked %v stops %+v", parked, stopper.wants)
		}
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "`claude`, `codex`") || strings.Contains(wa.sent[0], "`omp`") {
			t.Fatalf("the choices are not the installed ones: %q", wa.sent)
		}
	})
}

func useUnboundScreen(t *testing.T, screen string, err error) {
	t.Helper()
	old := phonestart.UnboundScreen
	phonestart.UnboundScreen = func(context.Context, terminals.PaneRecord) (string, error) { return screen, err }
	t.Cleanup(func() { phonestart.UnboundScreen = old })
}

func TestUnboundSweepSendsOneNotice(t *testing.T) {
	s, wa, dir, _, p := unboundRig(t)
	ctx := context.Background()
	s.sweepUnbound(ctx, p.ClaimedAt.Add(chatgroups.PendingGrace-time.Second))
	if len(wa.sent) != 0 {
		t.Fatalf("a claim inside the grace was told: %q", wa.sent)
	}
	s.sweepUnbound(ctx, p.ClaimedAt.Add(chatgroups.PendingGrace+time.Second))
	if len(wa.sent) != 1 {
		t.Fatalf("sent %q, want one notice", wa.sent)
	}
	got := wa.sent[0]
	for _, want := range []string{"text " + adoptGroup + " ", "The Codex agent has not joined after 3 minutes.",
		"> Error: No API key found for the selected model.", "*Harness*"} {
		if !strings.Contains(got, want) {
			t.Fatalf("notice lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "abc123") {
		t.Fatalf("a line with no error reached the group:\n%s", got)
	}
	back, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || back.NotifiedAt.IsZero() || back.Launch != p.Launch {
		t.Fatalf("claim after the notice %+v %v", back, err)
	}
	// A later sweep reads the saved mark from disk, as a restarted daemon would.
	s.sweepUnbound(ctx, p.ClaimedAt.Add(chatgroups.PendingGrace+time.Hour))
	if len(wa.sent) != 1 {
		t.Fatalf("a second sweep told the group again: %q", wa.sent)
	}
}

func TestUnboundSweepSkipsWhatItMustNotTell(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*chatgroups.PendingGroup)
	}{
		{"a native launch", func(p *chatgroups.PendingGroup) { p.Native = &harnessrt.NativeLaunch{Harness: "Claude Code"} }},
		{"a dead claim", func(p *chatgroups.PendingGroup) { p.Dead = true }},
		{"an unclaimed group", func(p *chatgroups.PendingGroup) { p.Launch, p.ClaimedAt = "", time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, _, p := unboundRig(t)
			at := p.ClaimedAt
			tc.change(&p)
			if err := chatgroups.SavePendingGroup(dir, p); err != nil {
				t.Fatal(err)
			}
			s.sweepUnbound(context.Background(), at.Add(chatgroups.PendingGrace+time.Minute))
			if len(wa.sent) != 0 {
				t.Fatalf("sent %q", wa.sent)
			}
		})
	}
}

func TestUnboundSweepWithoutAScreen(t *testing.T) {
	t.Run("a failed read says walkie cannot read it", func(t *testing.T) {
		s, wa, _, _, p := unboundRig(t)
		useUnboundScreen(t, "", errors.New("no such pane"))
		s.sweepUnbound(context.Background(), p.ClaimedAt.Add(chatgroups.PendingGrace+time.Second))
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "walkie cannot read its tmux terminal") {
			t.Fatalf("sent %q", wa.sent)
		}
	})
	t.Run("a closed terminal says so", func(t *testing.T) {
		s, wa, _, rec, p := unboundRig(t)
		rec.notReady = true
		s.sweepUnbound(context.Background(), p.ClaimedAt.Add(chatgroups.PendingGrace+time.Second))
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "Its tmux terminal is closed") {
			t.Fatalf("sent %q", wa.sent)
		}
	})
}
