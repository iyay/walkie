package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

func TestInternalStartNeedsProof(t *testing.T) {
	at := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	const launcher = 9830001
	// managed sets the launch env and a record, then runs a start with no dispatcher answer.
	run := func(t *testing.T, role, token string, edit func(w *workspaces.Workspace)) (int, string, string) {
		t.Helper()
		r := newCoordRig(t, true)
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) {
			// A record that names no dispatcher is the one a manual start is still asked about,
			// so only the proof can skip the question here.
			w.Dispatcher = ""
			w.Workers = []workspaces.WorkerEntry{{Launch: "w1", Stage: "started", Harness: "Claude Code"}}
			if edit != nil {
				edit(w)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WALKIE_WORKSPACE", r.w.ID)
		t.Setenv("WALKIE_ROLE", role)
		t.Setenv("WALKIE_LAUNCH", token)
		return runTestCLI(t, r.dir, "start")
	}
	asked := func(t *testing.T, code int, out, errOut string) {
		t.Helper()
		// An unproven start inherits nothing: with no live dispatcher it becomes the dispatcher.
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") || !strings.Contains(errOut, "is the dispatcher") {
			t.Fatalf("an unproven start did not bind itself: exit %d %q %q", code, out, errOut)
		}
	}
	inherited := func(t *testing.T, code int, out, errOut string) {
		t.Helper()
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER") {
			t.Fatalf("a proven start was asked: exit %d %q %q", code, out, errOut)
		}
	}

	t.Run("the workspace variable alone is no proof", func(t *testing.T) {
		code, out, errOut := run(t, "", "", nil)
		asked(t, code, out, errOut)
	})
	t.Run("a worker role with no token is no proof", func(t *testing.T) {
		code, out, errOut := run(t, "worker", "", nil)
		asked(t, code, out, errOut)
	})
	t.Run("a forged worker token is no proof", func(t *testing.T) {
		code, out, errOut := run(t, "worker", "nope", nil)
		asked(t, code, out, errOut)
	})
	t.Run("a worker token on the worker list is proof", func(t *testing.T) {
		code, out, errOut := run(t, "worker", "w1", nil)
		inherited(t, code, out, errOut)
	})
	// walkie writes these tokens on a record itself and never hands them to a launch, so
	// anyone can guess them. One on the list must not count as a launch.
	for _, token := range []string{"session-1", " session-1 ", "old", " old ", "session-"} {
		t.Run("the placeholder token ["+token+"] on the worker list is no proof", func(t *testing.T) {
			code, out, errOut := run(t, "worker", token, func(w *workspaces.Workspace) {
				w.Workers = append(w.Workers, workspaces.WorkerEntry{Launch: strings.TrimSpace(token), Session: 4, Stage: "registered"})
			})
			asked(t, code, out, errOut)
		})
	}
	t.Run("a dispatcher role with no launch record is no proof", func(t *testing.T) {
		code, out, errOut := run(t, "dispatcher", "", nil)
		asked(t, code, out, errOut)
	})
	t.Run("a dispatcher that runs below the recorded launch is proof", func(t *testing.T) {
		useFakeProcs(t, map[int]fakeProc{
			os.Getpid(): {ppid: launcher, command: "walkie", start: lstart(at)},
			launcher:    {ppid: 1, command: "omp", start: lstart(at)},
		})
		start, _ := ownership.StartUnix(lstart(at), time.Local)
		code, out, errOut := run(t, "dispatcher", "", func(w *workspaces.Workspace) {
			w.DispatcherTerminal, w.DispatcherStage = "term-c", "started"
			w.DispatcherPID, w.DispatcherStart = launcher, start
		})
		inherited(t, code, out, errOut)
	})
	t.Run("a dispatcher outside the recorded launch is no proof", func(t *testing.T) {
		useFakeProcs(t, map[int]fakeProc{
			os.Getpid(): {ppid: 1, command: "walkie", start: lstart(at)},
			launcher:    {ppid: 1, command: "omp", start: lstart(at)},
		})
		start, _ := ownership.StartUnix(lstart(at), time.Local)
		code, out, errOut := run(t, "dispatcher", "", func(w *workspaces.Workspace) {
			w.DispatcherTerminal, w.DispatcherStage = "term-c", "started"
			w.DispatcherPID, w.DispatcherStart = launcher, start
		})
		asked(t, code, out, errOut)
	})
	t.Run("a dispatcher below a reused pid is no proof", func(t *testing.T) {
		useFakeProcs(t, map[int]fakeProc{
			os.Getpid(): {ppid: launcher, command: "walkie", start: lstart(at)},
			launcher:    {ppid: 1, command: "omp", start: lstart(at.Add(time.Hour))},
		})
		start, _ := ownership.StartUnix(lstart(at), time.Local)
		code, out, errOut := run(t, "dispatcher", "", func(w *workspaces.Workspace) {
			w.DispatcherTerminal, w.DispatcherStage = "term-c", "started"
			w.DispatcherPID, w.DispatcherStart = launcher, start
		})
		asked(t, code, out, errOut)
	})
	// pending is a launch the backend could not read a pid for. The harness is set here, after
	// the rig set its own, and t.Setenv puts the old value back when the test ends.
	pending := func(t *testing.T, harness string) func(w *workspaces.Workspace) {
		return func(w *workspaces.Workspace) {
			w.Dispatcher, w.DispatcherTerminal, w.DispatcherStage = "OMP", "/dev/ttys005", "started"
			w.DispatcherPID, w.DispatcherStart = 0, 0
			t.Setenv("WALKIE_HARNESS", harness)
		}
	}
	t.Run("a dispatcher of a pending launch with no pid is proof", func(t *testing.T) {
		code, out, errOut := run(t, "dispatcher", "", pending(t, "OMP"))
		inherited(t, code, out, errOut)
	})
	// Without the proof these two are plain starts, and the saved OMP answers them anyway.
	t.Run("another harness than the pending launch is no proof", func(t *testing.T) {
		code, out, errOut := run(t, "dispatcher", "", pending(t, "Codex"))
		inherited(t, code, out, errOut)
	})
	t.Run("a dispatcher with no pid while another session is bound is no proof", func(t *testing.T) {
		code, out, errOut := run(t, "dispatcher", "", func(w *workspaces.Workspace) {
			pending(t, "OMP")(w)
			w.DispatcherSession = 7
		})
		inherited(t, code, out, errOut)
	})
}

// A native app child is a workspace launch, so its start never brings a dispatcher up. Its
// claim was checked against the waiting group before this, so the claim alone decides here.
func TestNativeClaimIsAManagedStart(t *testing.T) {
	t.Setenv("WALKIE_WORKSPACE", "")
	c := &cli{Env: clienv.Env{Dir: t.TempDir()}}
	if internal, managed := phonestart.InternalStart(&c.Env, "120363000000000093@g.us/abc", 0); !internal || !managed {
		t.Fatalf("internal %v managed %v, want both", internal, managed)
	}
	if internal, managed := phonestart.InternalStart(&c.Env, "", 0); internal || managed {
		t.Fatalf("no claim: internal %v managed %v", internal, managed)
	}
}

// A placeholder token names an entry walkie made for some other session. A start that carries
// one must not reach that session or its entry: it joins as a worker of its own.
func TestPlaceholderTokenStartJoinsByItself(t *testing.T) {
	// joined makes session 1, a worker that joined by itself, puts token on its entry and
	// hands the same token to the next start.
	joined := func(t *testing.T, token string) coordRig {
		t.Helper()
		r := newCoordRig(t, true)
		// With no dispatcher to take over, every start here stays a worker.
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) { w.Dispatcher = statedir.NoDispatcher }); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("the first start: exit %d %q %q", code, out, errOut)
		}
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) {
			i := w.WorkerOf(1)
			if i < 0 {
				t.Fatalf("session 1 has no worker entry: %+v", w.Workers)
			}
			w.Workers = slices.Clone(w.Workers)
			w.Workers[i].Launch = token
		}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WALKIE_WORKSPACE", r.w.ID)
		t.Setenv("WALKIE_ROLE", "worker")
		t.Setenv("WALKIE_LAUNCH", token)
		return r
	}
	for _, token := range []string{"session-1", "old"} {
		t.Run(token+" does not take the entry of session 1", func(t *testing.T) {
			r := joined(t, token)
			// --new skips the reuse list a start with no proof gets, so this one registers.
			if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h2", "--new"); code != 0 || strings.TrimSpace(out) != "2" {
				t.Fatalf("the second start: exit %d %q %q", code, out, errOut)
			}
			saved, err := workspaces.LoadIn(r.dir, r.w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if i := saved.WorkerIndex(token); i < 0 || saved.Workers[i].Session != 1 {
				t.Errorf("the entry %s no longer names session 1: %+v", token, saved.Workers)
			}
			if i := saved.WorkerOf(2); i < 0 || saved.Workers[i].Launch != "session-2" {
				t.Errorf("session 2 has no entry of its own: %+v", saved.Workers)
			}
			if got, err := os.ReadFile(filepath.Join(statedir.SessionDir(r.dir, 2), workspaces.LaunchFile)); err == nil {
				t.Errorf("session 2 saved the placeholder as its launch token: %q", got)
			}
		})
		t.Run(token+" in a launch file hands no session back", func(t *testing.T) {
			r := joined(t, token)
			// An older build could write the placeholder here. It still proves nothing.
			if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(r.dir, 1), workspaces.LaunchFile), token+"\n"); err != nil {
				t.Fatal(err)
			}
			// With no token to match, the start registers a session of its own.
			code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1")
			if code != 0 || strings.TrimSpace(out) != "2" {
				t.Fatalf("the placeholder got session 1 back: exit %d %q %q", code, out, errOut)
			}
		})
	}
}
