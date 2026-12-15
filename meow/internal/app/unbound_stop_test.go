package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/ownership"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// unboundStopper is the launch backend with a stop a test can refuse.
type unboundStopper struct {
	*launchRecorder
	wants  []ownership.Record
	refuse bool
}

func (u *unboundStopper) Stop(_ context.Context, _ workspaces.TerminalPlace, _ string, want ownership.Record) (int, error) {
	u.wants = append(u.wants, want)
	if u.refuse {
		return 0, errors.New("the backend cannot stop it")
	}
	return want.Pid, nil
}

// notifiedRig is a claim that was told its agent has not joined, with the stops recorded.
func notifiedRig(t *testing.T) (*server, *fakeWA, string, *unboundStopper, chatgroups.PendingGroup, *[]phonestart.GroupChoice) {
	t.Helper()
	s, wa, dir, rec, p := unboundRig(t)
	stopper := &unboundStopper{launchRecorder: rec}
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return stopper }
	// The reply below reads the wall clock, so the claim is made old on disk.
	p.ClaimedAt = time.Now().Add(-chatgroups.PendingGrace - time.Minute)
	if err := chatgroups.SavePendingGroup(dir, p); err != nil {
		t.Fatal(err)
	}
	s.sweepUnbound(context.Background(), time.Now())
	if len(wa.sent) != 1 {
		t.Fatalf("no notice: %q", wa.sent)
	}
	wa.sent = nil
	launched := &[]phonestart.GroupChoice{}
	s.adoptLaunch = func(_ chatgroups.PendingGroup, c phonestart.GroupChoice) { *launched = append(*launched, c) }
	p, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, stopper, p, launched
}

func TestUnboundSwitchHarness(t *testing.T) {
	for _, reply := range []string{"claude tmux", "codex tmux", "/start claude tmux", "Start Claude Tmux"} {
		t.Run("a harness reply replaces the launch: "+reply, func(t *testing.T) {
			s, wa, dir, stopper, p, launched := notifiedRig(t)
			s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: reply})
			if len(stopper.wants) != 1 || stopper.wants[0].Pid != 101 {
				t.Fatalf("stops %+v, want one of the recorded pid 101; sent %q", stopper.wants, wa.sent)
			}
			if saved, _ := workspaces.LoadIn(dir, p.Workspace); saved.WorkerIndex(p.Launch) >= 0 {
				t.Fatalf("the old worker stays: %+v", saved.Workers)
			}
			if len(*launched) != 1 || !strings.EqualFold((*launched)[0].Terminal, "tmux") {
				t.Fatalf("launched %+v; sent %q", *launched, wa.sent)
			}
			again, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
			if err != nil || again.Launch == "" || again.Launch == p.Launch || !again.NotifiedAt.IsZero() {
				t.Fatalf("claim %+v %v, want a fresh one", again, err)
			}
		})
	}

	t.Run("a refused stop launches nothing", func(t *testing.T) {
		s, wa, dir, stopper, p, launched := notifiedRig(t)
		stopper.refuse = true
		s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "claude tmux"})
		if len(*launched) != 0 {
			t.Fatalf("launched %+v", *launched)
		}
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "could not be stopped") || !strings.Contains(wa.sent[0], "the backend cannot stop it") {
			t.Fatalf("sent %q", wa.sent)
		}
		again, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
		if err != nil || again.Launch != p.Launch {
			t.Fatalf("claim %+v %v, want the old one kept", again, err)
		}
		if saved, _ := workspaces.LoadIn(dir, p.Workspace); saved.WorkerIndex(p.Launch) < 0 {
			t.Fatal("the worker of a launch that may still run was dropped")
		}
	})

	t.Run("a launch with no recorded pid is not stopped", func(t *testing.T) {
		s, wa, dir, stopper, p, launched := notifiedRig(t)
		if _, err := workspaces.Update(dir, p.Workspace, func(cur *workspaces.Workspace) {
			cur.Workers[cur.WorkerIndex(p.Launch)].PID = 0
		}); err != nil {
			t.Fatal(err)
		}
		s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "claude tmux"})
		if len(stopper.wants) != 0 || len(*launched) != 0 || len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "could not be stopped") {
			t.Fatalf("stops %+v launched %+v sent %q", stopper.wants, *launched, wa.sent)
		}
	})

	for _, reply := range []string{"hello", "", "foo tmux"} {
		t.Run("a reply with no usable harness gets the choices: "+reply, func(t *testing.T) {
			s, wa, _, stopper, p, launched := notifiedRig(t)
			s.answerClaimedGroup(p, reply)
			if len(stopper.wants) != 0 || len(*launched) != 0 {
				t.Fatalf("stops %+v launched %+v", stopper.wants, *launched)
			}
			if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "*Harness*") {
				t.Fatalf("sent %q", wa.sent)
			}
		})
	}

	t.Run("a harness that is not installed is neither offered nor launched", func(t *testing.T) {
		s, wa, _, stopper, p, launched := notifiedRig(t)
		useInstalled(t, "codex", "claude")
		for _, reply := range []string{"hello", "pi tmux"} {
			wa.sent = nil
			s.answerClaimedGroup(p, reply)
			if len(stopper.wants) != 0 || len(*launched) != 0 {
				t.Fatalf("%q: stops %+v launched %+v", reply, stopper.wants, *launched)
			}
			if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "*Harness*\n`claude`, `codex`\n") {
				t.Fatalf("%q: the choices are not the installed ones: %q", reply, wa.sent)
			}
		}
	})

	t.Run("an agent that joined while the reply ran is not stopped", func(t *testing.T) {
		s, wa, dir, stopper, p, launched := notifiedRig(t)
		if _, err := workspaces.Update(dir, p.Workspace, func(cur *workspaces.Workspace) {
			i := cur.WorkerIndex(p.Launch)
			cur.Workers[i].Session, cur.Workers[i].Stage = 7, "registered"
		}); err != nil {
			t.Fatal(err)
		}
		s.answerClaimedGroup(p, "claude tmux")
		if len(stopper.wants) != 0 || len(*launched) != 0 {
			t.Fatalf("stops %+v launched %+v", stopper.wants, *launched)
		}
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "The agent is here now") {
			t.Fatalf("sent %q", wa.sent)
		}
	})

	for name, change := range map[string]func(dir string, p chatgroups.PendingGroup){
		"the claim is gone": func(dir string, p chatgroups.PendingGroup) {
			if path, err := chatgroups.PendingGroupPath(dir, p.Group); err == nil {
				os.Remove(path)
			}
		},
		"the claim names another launch": func(dir string, p chatgroups.PendingGroup) {
			p.Launch = "other"
			if err := chatgroups.SavePendingGroup(dir, p); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run("nothing is stopped when "+name, func(t *testing.T) {
			s, wa, dir, stopper, p, launched := notifiedRig(t)
			change(dir, p)
			s.answerClaimedGroup(p, "claude tmux")
			if len(stopper.wants) != 0 || len(*launched) != 0 {
				t.Fatalf("stops %+v launched %+v", stopper.wants, *launched)
			}
			if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "The agent is here now") {
				t.Fatalf("sent %q", wa.sent)
			}
		})
	}

	t.Run("the choices say which part is missing", func(t *testing.T) {
		_, _, dir, _, p, _ := notifiedRig(t)
		w, err := workspaces.LoadIn(dir, p.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		if got := phonestart.UnboundChoices(dir, w, nil, ""); !strings.Contains(got, "No harness is installed here") {
			t.Fatalf("no harness: %q", got)
		}
		old := platform.LookProgram
		platform.LookProgram = func(string) (string, error) { return "", errors.New("not found") }
		t.Cleanup(func() { platform.LookProgram = old })
		if got := phonestart.UnboundChoices(dir, w, []string{"Codex"}, ""); !strings.Contains(got, "No terminal walkie can open is installed here") {
			t.Fatalf("no terminal: %q", got)
		}
	})

	t.Run("a reply before the notice keeps today's answer", func(t *testing.T) {
		s, wa, _, rec, p := unboundRig(t)
		stopper := &unboundStopper{launchRecorder: rec}
		terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return stopper }
		s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "claude tmux"})
		if len(stopper.wants) != 0 || len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "still starting") {
			t.Fatalf("stops %+v sent %q; claim %+v", stopper.wants, wa.sent, p)
		}
	})
}
