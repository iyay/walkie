package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/wire"

	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// stopRecorder is a backend that records a stop and can refuse one.
type stopRecorder struct {
	launchRecorder
	stopped []string
	refuse  bool
	// onStop runs inside Stop, so a test can land another process's write while it is slow.
	onStop func()
	// wants are the launch records each stop was asked to prove.
	wants []ownership.Record
	// readyErr makes Ready fail, as a backend whose session is gone does after a reboot.
	readyErr error
	// readyPlaces and stopPlaces are the containers each Ready and Stop addressed, so a
	// test can prove an old agent is still reached in its own container.
	readyPlaces []workspaces.TerminalPlace
	stopPlaces  []workspaces.TerminalPlace
}

func (s *stopRecorder) Stop(_ context.Context, place workspaces.TerminalPlace, terminal string, want ownership.Record) (int, error) {
	s.wants = append(s.wants, want)
	if s.refuse {
		return 0, errors.New("the backend cannot stop it")
	}
	s.stopped = append(s.stopped, terminal)
	s.stopPlaces = append(s.stopPlaces, place)
	if s.onStop != nil {
		s.onStop()
	}
	return 4242, nil
}

func (s *stopRecorder) Ready(_ context.Context, place workspaces.TerminalPlace, _ string) (bool, error) {
	s.readyPlaces = append(s.readyPlaces, place)
	if s.readyErr != nil {
		return false, s.readyErr
	}
	return !s.notReady, nil
}

func stopRig(t *testing.T) (*server, *stopRecorder, string, workspaces.Workspace) {
	t.Helper()
	s, _, dir := newTestServer(t)
	const wsID = "ws_ab12cd34ef56ab78"
	ws := workspaces.Workspace{ID: wsID, Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux",
		Stage: wsops.StageAnnouncement, DispatcherSession: 1, DispatcherTerminal: "term-c",
		Workers: []workspaces.WorkerEntry{{Launch: "w1", Terminal: "term-w", Session: 2, Stage: "started", Harness: "Codex"}}}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if err := terminals.SavePlaceIn(dir, workspaces.TerminalPlace{Workspace: wsID, Root: ws.Root, Backend: "tmux", Container: "walkie-ab12"}); err != nil {
		t.Fatal(err)
	}
	for n, role := range map[int]string{1: "dispatcher", 2: "worker"} {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		os.MkdirAll(d, 0700)
		statedir.WriteFile(filepath.Join(d, "workspace"), wsID+"\n")
		statedir.WriteFile(filepath.Join(d, "role"), role+"\n")
		statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	}
	rec := &stopRecorder{}
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return rec }
	t.Cleanup(func() { terminals.Factories["tmux"] = old })
	return s, rec, dir, ws
}

func TestManagedAgentStop(t *testing.T) {
	t.Run("the recorded terminal is stopped once", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}})
		if !r.OK || r.Status != "stopped" || len(rec.stopped) != 1 || rec.stopped[0] != "term-w" {
			t.Fatalf("stop: %+v stopped %v", r, rec.stopped)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(saved.Workers) != 0 || saved.DispatcherTerminal != "term-c" {
			t.Fatalf("record %+v", saved)
		}
	})

	t.Run("only a managed agent of that workspace stops", func(t *testing.T) {
		s, rec, _, _ := stopRig(t)
		for _, c := range []wire.Request{
			{Cmd: "agentstop", Parts: map[string]string{"session": "9"}},
			{Cmd: "agentstop", Parts: map[string]string{"session": "../1"}},
		} {
			if r := s.handle(c); r.OK {
				t.Fatalf("accepted %+v", c)
			}
		}
		if len(rec.stopped) != 0 {
			t.Fatalf("a refused stop stopped %d", len(rec.stopped))
		}
	})

	t.Run("a refused stop is not a stopped agent", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		rec.refuse = true
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}})
		if r.OK || r.Status == "stopped" {
			t.Fatalf("refused stop claimed success: %+v", r)
		}
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if len(saved.Workers) != 1 || saved.Workers[0].Terminal != "term-w" {
			t.Fatalf("a refused stop cleared the record: %+v", saved)
		}
	})

	t.Run("a stale worker session cannot stop the live worker", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		// An older worker session, left behind by a launch whose terminal is long gone.
		stale := filepath.Join(dir, "sessions", "3")
		if err := os.MkdirAll(stale, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(stale, "workspace"), ws.ID+"\n")
		statedir.WriteFile(filepath.Join(stale, "role"), "worker\n")
		statedir.WriteFile(filepath.Join(stale, "harness"), "Codex\n")
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "3"}}); r.OK || len(rec.stopped) != 0 {
			t.Fatalf("a stale worker stopped the live one: %+v stopped %v", r, rec.stopped)
		}
	})

	t.Run("a dispatcher stop clears its binding, so the harness can be replaced", func(t *testing.T) {
		s, _, dir, ws := stopRig(t)
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
			t.Fatalf("stop: %+v", r)
		}
		if _, err := wsops.ReplaceDispatcher(dir, ws.ID, "Claude Code", time.Now()); err != nil {
			t.Fatalf("a stopped dispatcher still blocks its replacement: %v", err)
		}
	})

	t.Run("an already-stopped dispatcher session cannot stop the next one", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
			t.Fatalf("first stop: %+v", r)
		}
		// A later launch records its terminal before any session is bound to it.
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		saved.DispatcherTerminal = "term-1"
		saved.DispatcherStage = "started"
		if err := workspaces.SaveIn(dir, saved); err != nil {
			t.Fatal(err)
		}
		rec.stopped = nil
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); r.OK || len(rec.stopped) != 0 {
			t.Fatalf("the stopped session stopped the new dispatcher: %+v stopped %v", r, rec.stopped)
		}
	})

	t.Run("a detached dispatcher can still be stopped by its session", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		saved.DispatcherSession = 0
		saved.DispatcherStage = "detached"
		if err := workspaces.SaveIn(dir, saved); err != nil {
			t.Fatal(err)
		}
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}})
		if !r.OK || r.Status != "stopped" || len(rec.stopped) != 1 || rec.stopped[0] != "term-c" {
			t.Fatalf("detached stop: %+v stopped %v", r, rec.stopped)
		}
	})

	t.Run("a worker stop keeps a detached dispatcher record clearable", func(t *testing.T) {
		s, _, dir, ws := stopRig(t)
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		saved.DispatcherSession = 0
		saved.DispatcherStage = "detached"
		if err := workspaces.SaveIn(dir, saved); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}}); !r.OK {
			t.Fatalf("worker stop: %+v", r)
		}
		got, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.DispatcherStage != "detached" || got.DispatcherTerminal != "term-c" {
			t.Fatalf("record %+v", got)
		}
	})

	t.Run("a session with no recorded terminal is not running", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		ws.DispatcherTerminal = ""
		workspaces.SaveIn(dir, ws)
		_ = rec
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}})
		if !r.OK || r.Status != "not running" {
			t.Fatalf("no terminal: %+v", r)
		}
	})
}

// A stop writes only what it owns, onto the record as it is after its slow backend call, so a
// worker that registered meanwhile is still on record.
func TestManagedStopKeepsConcurrentWorkerRegistration(t *testing.T) {
	s, rec, dir, ws := stopRig(t)
	rec.onStop = func() {
		if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.Workers = append(w.Workers, workspaces.WorkerEntry{Launch: "w2", Session: 7, Stage: "registered", Harness: "Codex"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
		t.Fatalf("stop: %+v", r)
	}
	saved, _ := workspaces.LoadIn(dir, ws.ID)
	if saved.WorkerOf(7) < 0 || saved.DispatcherTerminal != "" {
		t.Fatalf("record %+v", saved)
	}
}

// A stop proves the worker's own launch, and when the launch recorded no pid it falls back to
// the pid the session recorded at its own start.
func TestStopPassesTheRightLaunchRecord(t *testing.T) {
	s, rec, dir, ws := stopRig(t)
	if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
		w.DispatcherPID, w.DispatcherStart = 11, 1
		w.Workers[0].PID, w.Workers[0].Start = 22, 2
	}); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}}); !r.OK || rec.wants[0].Pid != 22 {
		t.Fatalf("worker stop %+v wants %+v", r, rec.wants)
	}
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":33,"start":3}`+"\n")
	if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherPID, w.DispatcherStart = 0, 0 }); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK || rec.wants[1].Pid != 33 {
		t.Fatalf("dispatcher stop %+v wants %+v", r, rec.wants)
	}
}

// A worker with no terminal cannot be stopped by walkie, so its entry may only go once its own
// session is seen gone. A live one, or one nobody can check, stays on record.
func TestAgentStopRefusesALiveWorkerWithNoTerminal(t *testing.T) {
	for _, stage := range []string{"registered", "uncertain"} {
		for _, owner := range []struct {
			name         string
			alive, known bool
			dropped      bool
		}{
			{"alive", true, true, false},
			{"cannot tell", false, false, false},
			{"gone", false, true, true},
		} {
			t.Run(stage+" "+owner.name, func(t *testing.T) {
				old := harnessrt.HarnessOwnerAlive
				harnessrt.HarnessOwnerAlive = func(_, _ string) (bool, bool) { return owner.alive, owner.known }
				t.Cleanup(func() { harnessrt.HarnessOwnerAlive = old })
				s, rec, dir, ws := stopRig(t)
				if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
					w.Workers = []workspaces.WorkerEntry{{Launch: "session-2", Session: 2, Stage: stage}}
				}); err != nil {
					t.Fatal(err)
				}
				r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}})
				saved, _ := workspaces.LoadIn(dir, ws.ID)
				if owner.dropped {
					if !r.OK || r.Status != "not running" || len(saved.Workers) != 0 {
						t.Fatalf("a gone worker: %+v record %+v", r, saved.Workers)
					}
					return
				}
				if r.OK || len(saved.Workers) != 1 || len(rec.stopped) != 0 {
					t.Fatalf("a worker that may run: %+v record %+v", r, saved.Workers)
				}
			})
		}
	}
}

// An uncertain launch that never registered has no session number to name, so the user names
// its launch token. Only that kind of entry can be forgotten this way.
func TestAgentStopLaunchForgetsAnUncertainWorker(t *testing.T) {
	setup := func(t *testing.T) (*server, *stopRecorder, string, workspaces.Workspace) {
		s, rec, dir, ws := stopRig(t)
		if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{
				{Launch: "a1b2c3", Stage: "uncertain"},
				{Launch: "d4e5f6", Session: 2, Stage: "uncertain"},
				{Launch: "0a0b0c", Terminal: "term-w", Stage: "started"},
			}
		}); err != nil {
			t.Fatal(err)
		}
		return s, rec, dir, ws
	}
	t.Run("an uncertain entry with no session is forgotten", func(t *testing.T) {
		s, rec, dir, ws := setup(t)
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"launch": "a1b2c3", "workspace": ws.ID}})
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if !r.OK || r.Status != "forgotten" || len(saved.Workers) != 2 || saved.WorkerIndex("a1b2c3") >= 0 || len(rec.stopped) != 0 {
			t.Fatalf("forget: %+v record %+v", r, saved.Workers)
		}
	})
	t.Run("anything else is refused and nothing changes", func(t *testing.T) {
		for _, token := range []string{"0a0b0c", "ffffff", "", "../x", "A1", strings.Repeat("a", 65)} {
			s, rec, dir, ws := setup(t)
			r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"launch": token, "workspace": ws.ID}})
			saved, _ := workspaces.LoadIn(dir, ws.ID)
			if r.OK || len(saved.Workers) != 3 || len(rec.stopped) != 0 {
				t.Fatalf("token %q: %+v record %+v", token, r, saved.Workers)
			}
		}
	})
	t.Run("the CLI passes the token", func(t *testing.T) {
		s, _, dir, _ := setup(t)
		serveTest(t, s, dir)
		if code, out, errOut := runTestCLI(t, dir, "agent", "stop", "--launch", "ws_ab12cd34ef56ab78", "a1b2c3"); code != 0 || !strings.Contains(out, "forgotten") {
			t.Fatalf("agent stop --launch: exit %d %q %q", code, out, errOut)
		}
		if code, _, _ := runTestCLI(t, dir, "agent", "stop", "--launch"); code != 2 {
			t.Fatalf("a missing token: exit %d", code)
		}
	})
}

// A worker with no terminal and a session nobody can check, like an OpenCode one, is forgotten
// by its launch token; so is the entry an older build migrated as "old". The stop by number
// names that command when it refuses.
func TestAgentStopLaunchIsTheWayOutForEveryNoTerminalWorker(t *testing.T) {
	old := harnessrt.HarnessOwnerAlive
	alive := false
	harnessrt.HarnessOwnerAlive = func(_, _ string) (bool, bool) { return alive, alive }
	t.Cleanup(func() { harnessrt.HarnessOwnerAlive = old })
	for _, token := range []string{"session-2", "old"} {
		s, _, dir, ws := stopRig(t)
		session := 0
		if token == "session-2" {
			session = 2
		}
		workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{{Launch: token, Session: session, Stage: "uncertain"}}
		})
		if token == "session-2" {
			r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}})
			if r.OK || !strings.Contains(r.Error, "walkie agent stop --launch "+ws.ID+" session-2") {
				t.Fatalf("the refusal names no way out: %+v", r)
			}
		}
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"launch": token, "workspace": ws.ID}})
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if !r.OK || r.Status != "forgotten" || len(saved.Workers) != 0 {
			t.Fatalf("%s: %+v record %+v", token, r, saved.Workers)
		}
	}
	t.Run("a live session is never forgotten", func(t *testing.T) {
		alive = true
		s, _, dir, ws := stopRig(t)
		workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{{Launch: "session-2", Session: 2, Stage: "registered"}}
		})
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"launch": "session-2", "workspace": ws.ID}}); r.OK {
			t.Fatalf("forgot a live worker: %+v", r)
		}
	})
	t.Run("a request naming both is refused", func(t *testing.T) {
		s, _, _, _ := stopRig(t)
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"launch": "w1", "session": "2"}}); r.OK {
			t.Fatalf("accepted %+v", r)
		}
	})
	t.Run("a shared token only touches the named workspace", func(t *testing.T) {
		alive = false
		s, _, dir, ws := stopRig(t)
		other := ws
		other.ID = "ws_cd34ef56ab78cd90"
		other.Workers = []workspaces.WorkerEntry{{Launch: "old", Stage: "uncertain"}}
		if err := workspaces.SaveIn(dir, other); err != nil {
			t.Fatal(err)
		}
		workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{{Launch: "old", Stage: "uncertain"}}
		})
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"launch": "old", "workspace": other.ID}})
		mine, _ := workspaces.LoadIn(dir, ws.ID)
		theirs, _ := workspaces.LoadIn(dir, other.ID)
		if !r.OK || len(theirs.Workers) != 0 || len(mine.Workers) != 1 {
			t.Fatalf("%+v named %+v other %+v", r, theirs.Workers, mine.Workers)
		}
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"launch": "old"}}); r.OK {
			t.Fatalf("a launch with no workspace was accepted: %+v", r)
		}
	})
	t.Run("a bare --launch prints the usage", func(t *testing.T) {
		_, _, dir, _ := stopRig(t)
		if code, _, errOut := runTestCLI(t, dir, "agent", "stop", "--launch"); code != 2 || !strings.Contains(errOut, "usage:") {
			t.Fatalf("exit %d %q", code, errOut)
		}
	})
}

// After a restart the launch process is gone while the session's own process runs the pane, so
// the stop proves that process instead of the stale record.
func TestAgentStopUsesTheSessionsProcessAfterARestart(t *testing.T) {
	s, rec, dir, ws := stopRig(t)
	at := time.Unix(1000, 0)
	if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherPID = 9800501
		cur.DispatcherStart = at.Unix()
	}); err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{9800502: {ppid: 1, command: "codex", start: lstart(at)}})
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9800502,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
		t.Fatalf("stop: %+v", r)
	}
	if len(rec.wants) != 1 || rec.wants[0].Pid != 9800502 {
		t.Fatalf("wants %+v, want the process the session recorded", rec.wants)
	}
}

// A launch process that still runs is the pane's process, so it stays the one to prove.
func TestAgentStopKeepsALiveLaunchProcess(t *testing.T) {
	s, rec, dir, ws := stopRig(t)
	at := time.Unix(1000, 0)
	if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherPID = 9800503
		cur.DispatcherStart = at.Unix()
	}); err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{
		9800503: {ppid: 1, command: "codex", start: lstart(at)},
		9800504: {ppid: 1, command: "codex", start: lstart(at)},
	})
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9800504,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
		t.Fatalf("stop: %+v", r)
	}
	if len(rec.wants) != 1 || rec.wants[0].Pid != 9800503 {
		t.Fatalf("wants %+v, want the live launch process", rec.wants)
	}
}

func TestDispatcherStopPreservesNewerBinding(t *testing.T) {
	s, rec, dir, ws := stopRig(t)
	rec.onStop = func() {
		workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.DispatcherSession = 3
			w.AnnouncementPin = 3
			w.DispatcherTerminal = "new-terminal"
		})
	}
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
		t.Fatalf("stop %+v", r)
	}
	got, _ := workspaces.LoadIn(dir, ws.ID)
	if got.DispatcherSession != 3 || got.AnnouncementPin != 3 || got.DispatcherTerminal != "new-terminal" {
		t.Fatalf("stale stop cleared new owner: %+v", got)
	}
}

func TestAScopedAgentStopStaysInItsWorkspace(t *testing.T) {
	t.Run("a session of another workspace is refused before the daemon", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		code, out, errOut := runTestCLI(t, dir, "agent", "stop", "3")
		if code != 1 || !strings.Contains(errOut, "session #3 is in workspace blog, not acta; nothing done to it.") || strings.Contains(errOut, "managed agent") {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("a session in scope reaches the daemon", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		code, out, errOut := runTestCLI(t, dir, "agent", "stop", "2")
		if strings.Contains(errOut, "nothing done to it") || !strings.Contains(errOut, "managed agent") {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("a launch of another workspace is refused", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		b := scopedWorkspaceNamed(t, dir, "blog")
		code, out, errOut := runTestCLI(t, dir, "agent", "stop", "--launch", b.ID, "token")
		if code != 1 || !strings.Contains(errOut, "walkie agent stop: workspace blog is not acta; nothing stopped.") {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("a launch of its own workspace reaches the daemon", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		_, out, errOut := runTestCLI(t, dir, "agent", "stop", "--launch", a.ID, "token")
		if strings.Contains(errOut, "nothing stopped") {
			t.Fatalf("out %q err %q", out, errOut)
		}
	})
}

// scopedWorkspaceNamed finds the saved workspace with that name.
func scopedWorkspaceNamed(t *testing.T, dir, name string) workspaces.Workspace {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, workspaces.DirName))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			if w, err := workspaces.LoadIn(dir, id); err == nil && w.Name == name {
				return w
			}
		}
	}
	t.Fatalf("no workspace %s", name)
	return workspaces.Workspace{}
}
