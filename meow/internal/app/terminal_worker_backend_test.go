package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"walkie/internal/cmdline"
	"walkie/internal/wire"

	"walkie/internal/chatgroups"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// rexWorkerRig is stopRig with one more worker that started in Rex, while the workspace stays
// on tmux.
func rexWorkerRig(t *testing.T) (*server, *stopRecorder, *stopRecorder, string, workspaces.Workspace) {
	t.Helper()
	s, tmux, dir, ws := stopRig(t)
	if err := terminals.SavePlaceFor(dir, workspaces.TerminalPlace{Workspace: ws.ID, Root: ws.Root, Backend: "rex", Socket: "unix:///x", Container: "session:1"}, ws.Backend); err != nil {
		t.Fatal(err)
	}
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = append(cur.Workers, workspaces.WorkerEntry{Launch: "w2", Terminal: "block:2", Session: 3, Stage: "started", Harness: "Codex", Backend: "rex"})
	})
	if err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir, "sessions", strconv.Itoa(3))
	os.MkdirAll(d, 0700)
	statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
	statedir.WriteFile(filepath.Join(d, "role"), "worker\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	rex := &stopRecorder{}
	old := terminals.Factories["rex"]
	terminals.Factories["rex"] = func(terminals.TermRun) terminals.Backend { return rex }
	t.Cleanup(func() { terminals.Factories["rex"] = old })
	return s, tmux, rex, dir, ws
}

func TestWorkerStopUsesTheBackendItsEntryNames(t *testing.T) {
	s, tmux, rex, _, _ := rexWorkerRig(t)
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "3"}}); !r.OK {
		t.Fatalf("stop rex worker: %+v", r)
	}
	if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}}); !r.OK {
		t.Fatalf("stop tmux worker: %+v", r)
	}
	if !slices.Equal(rex.stopped, []string{"block:2"}) || !slices.Equal(tmux.stopped, []string{"term-w"}) {
		t.Fatalf("rex stopped %v, tmux stopped %v", rex.stopped, tmux.stopped)
	}
}

func TestPruneAsksEachWorkersOwnBackend(t *testing.T) {
	_, _, rex, dir, ws := rexWorkerRig(t)
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	rex.notReady = true
	backend, _ := terminals.BackendFor(ws.Backend, terminals.RealTermRun)
	got, err := wsops.PruneWorkers(context.Background(), dir, ws, backend, place)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 1 || got.Workers[0].Launch != "w1" {
		t.Fatalf("workers %+v, want only the tmux worker left", got.Workers)
	}
}

func TestLaunchRecordsABackendOnlyWhenItIsNotTheWorkspaces(t *testing.T) {
	_, tmux, rex, dir, ws := rexWorkerRig(t)
	cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	ws, plain, err := wsops.LaunchWorker(context.Background(), dir, ws, tmux, place, cfg, "Codex")
	if err != nil || plain.Backend != "" {
		t.Fatalf("workspace backend: %+v %v", plain, err)
	}
	rexPlace, err := terminals.LoadPlaceFor(dir, ws, "rex")
	if err != nil || rexPlace.Socket == "" {
		t.Fatalf("rex place %+v %v", rexPlace, err)
	}
	_, other, err := wsops.LaunchWorker(context.Background(), dir, ws, rex, rexPlace, cfg, "Codex")
	if err != nil || other.Backend != "rex" {
		t.Fatalf("other backend: %+v %v", other, err)
	}
}

func TestPlaceOfABackendNoWorkerUsedYetIsMissing(t *testing.T) {
	_, _, dir, ws := stopRig(t)
	if _, err := terminals.LoadPlaceFor(dir, ws, "rex"); !os.IsNotExist(err) {
		t.Fatalf("no place: %v", err)
	}
	if _, err := terminals.LoadPlaceFor(dir, ws, "nope"); err == nil {
		t.Fatal("an unknown backend got a place")
	}
	got, err := terminals.LoadPlaceFor(dir, ws, "")
	if err != nil || got.Backend != "tmux" {
		t.Fatalf("empty name means the workspace's: %+v %v", got, err)
	}
}

// An agent stays in the container its own launch used after a later launch moves the
// workspace's destination. Ready, prune, stop and resume checks address the old container;
// only a new launch consumes the new destination.
func TestLaunchPlaceSurvivesDestinationChange(t *testing.T) {
	// placesMatch says every addressed container is the agent's own, never the destination
	// a later launch moved to.
	placesMatch := func(t *testing.T, got []workspaces.TerminalPlace, want workspaces.TerminalPlace) {
		t.Helper()
		if len(got) == 0 {
			t.Fatalf("nothing addressed, want %+v", want)
		}
		for _, p := range got {
			if p.Backend != want.Backend || p.Socket != want.Socket || p.Container != want.Container {
				t.Fatalf("addressed %+v, want only %+v", got, want)
			}
		}
	}

	t.Run("a registered worker on the workspace backend", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}
		placeA, err := terminals.LoadPlaceIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, entry, err := wsops.LaunchWorker(context.Background(), dir, ws, rec, placeA, cfg, "Codex")
		if err != nil {
			t.Fatal(err)
		}
		if err := wsops.RecordWorker(dir, ws.ID, entry.Launch, 5); err != nil {
			t.Fatal(err)
		}
		d := filepath.Join(dir, "sessions", "5")
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
		statedir.WriteFile(filepath.Join(d, "role"), "worker\n")
		statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
		at := time.Unix(1000, 0)
		useFakeProcs(t, map[int]fakeProc{9800102: {ppid: 1, command: "codex", start: lstart(at)}})
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		mine := saved.Workers[saved.WorkerIndex(entry.Launch)]
		mine.PID, mine.Start = 9800102, at.Unix()
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.Workers = []workspaces.WorkerEntry{mine}
		}); err != nil {
			t.Fatal(err)
		}
		// A later launch moves the workspace's destination.
		placeB := placeA
		placeB.Container = "walkie-zz99"
		if err := terminals.SavePlaceIn(dir, placeB); err != nil {
			t.Fatal(err)
		}
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The snapshot survives a reload: the record on disk names the old container.
		reloaded := ws.Workers[ws.WorkerIndex(entry.Launch)]
		if reloaded.Place.Container != placeA.Container || reloaded.Place.Backend != placeA.Backend || reloaded.Place.Workspace != ws.ID {
			t.Fatalf("reloaded place %+v, want the agent's own container", reloaded.Place)
		}
		kept, err := wsops.PruneWorkers(context.Background(), dir, ws, rec, placeB)
		if err != nil {
			t.Fatal(err)
		}
		if len(kept.Workers) != 1 {
			t.Fatalf("workers %+v, want the old one kept", kept.Workers)
		}
		placesMatch(t, rec.readyPlaces, placeA)
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "5"}}); !r.OK {
			t.Fatalf("stop: %+v", r)
		}
		placesMatch(t, rec.stopPlaces, placeA)
		// Only a new launch consumes the new destination.
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, fresh, err := wsops.LaunchWorker(context.Background(), dir, ws, rec, placeB, cfg, "Codex")
		if err != nil {
			t.Fatal(err)
		}
		if fresh.Place.Container != placeB.Container {
			t.Fatalf("new launch kept %+v, want the new destination", fresh.Place)
		}
	})

	t.Run("an unregistered worker on another backend", func(t *testing.T) {
		s, tmux, rex, dir, ws := rexWorkerRig(t)
		cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}
		placeA, err := terminals.LoadPlaceFor(dir, ws, "rex")
		if err != nil {
			t.Fatal(err)
		}
		_, entry, err := wsops.LaunchWorker(context.Background(), dir, ws, rex, placeA, cfg, "Codex")
		if err != nil || entry.Backend != "rex" {
			t.Fatalf("launch: %+v %v", entry, err)
		}
		// The agent has not registered yet: it has a terminal but no session.
		at := time.Unix(1000, 0)
		useFakeProcs(t, map[int]fakeProc{9800102: {ppid: 1, command: "codex", start: lstart(at)}})
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		mine := saved.Workers[saved.WorkerIndex(entry.Launch)]
		mine.PID, mine.Start = 9800102, at.Unix()
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.Workers = []workspaces.WorkerEntry{mine}
		}); err != nil {
			t.Fatal(err)
		}
		placeB := placeA
		placeB.Socket = "unix:///b"
		placeB.Container = "session:2"
		if err := terminals.SavePlaceFor(dir, placeB, ws.Backend); err != nil {
			t.Fatal(err)
		}
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		tmuxPlace, err := terminals.LoadPlaceIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		backend, err := terminals.BackendFor(ws.Backend, terminals.RealTermRun)
		if err != nil {
			t.Fatal(err)
		}
		kept, err := wsops.PruneWorkers(context.Background(), dir, ws, backend, tmuxPlace)
		if err != nil {
			t.Fatal(err)
		}
		if len(kept.Workers) != 1 {
			t.Fatalf("workers %+v, want the old one kept", kept.Workers)
		}
		placesMatch(t, rex.readyPlaces, placeA)
		if len(tmux.readyPlaces) != 0 {
			t.Fatalf("the workspace backend was asked about another backend's worker: %+v", tmux.readyPlaces)
		}
		if !wsops.LaunchMayLive(s.dir, chatgroups.PendingGroup{Workspace: ws.ID, Launch: entry.Launch}) {
			t.Fatal("a live unregistered launch was called dead")
		}
		placesMatch(t, rex.readyPlaces, placeA)
	})

	t.Run("a registered dispatcher keeps its own container", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}
		placeA, err := terminals.LoadPlaceIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: cfg,
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 1, nil },
		}
		// The rig's dispatcher entry is a stand-in, so it is cleared for a real launch.
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.DispatcherTerminal = ""
			cur.DispatcherSession = 0
			cur.DispatcherStage = ""
		}); err != nil {
			t.Fatal(err)
		}
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := l.Run(context.Background(), ws); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(1000, 0)
		useFakeProcs(t, map[int]fakeProc{9800102: {ppid: 1, command: "codex", start: lstart(at)}})
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.DispatcherPID, cur.DispatcherStart = 9800102, at.Unix()
		}); err != nil {
			t.Fatal(err)
		}
		placeB := placeA
		placeB.Container = "walkie-zz99"
		if err := terminals.SavePlaceIn(dir, placeB); err != nil {
			t.Fatal(err)
		}
		rec.readyPlaces = nil
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if ws.DispatcherPlace.Container != placeA.Container || ws.DispatcherPlace.Backend != placeA.Backend || ws.DispatcherPlace.Workspace != ws.ID {
			t.Fatalf("reloaded place %+v, want the dispatcher's own container", ws.DispatcherPlace)
		}
		kept, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, placeB)
		if err != nil {
			t.Fatal(err)
		}
		if kept.DispatcherTerminal == "" {
			t.Fatal("the dispatcher was cleared while its own container still runs it")
		}
		placesMatch(t, rec.readyPlaces, placeA)
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
			t.Fatalf("stop: %+v", r)
		}
		placesMatch(t, rec.stopPlaces, placeA)
	})

	t.Run("missing snapshots keep the current destination", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		place, err := terminals.LoadPlaceIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Unix(1000, 0)
		useFakeProcs(t, map[int]fakeProc{9800102: {ppid: 1, command: "codex", start: lstart(at)}})
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.DispatcherPID, cur.DispatcherStart = 9800102, at.Unix()
			cur.DispatcherStage = "started"
			cur.Workers[0].PID, cur.Workers[0].Start = 9800102, at.Unix()
		}); err != nil {
			t.Fatal(err)
		}
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The rig wrote no snapshot, so both roles still use the workspace's record.
		kept, err := wsops.PruneWorkers(context.Background(), dir, ws, rec, place)
		if err != nil {
			t.Fatal(err)
		}
		if len(kept.Workers) != 1 {
			t.Fatalf("workers %+v, want the legacy one kept", kept.Workers)
		}
		placesMatch(t, rec.readyPlaces, place)
		keptWS, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
		if err != nil {
			t.Fatal(err)
		}
		if keptWS.DispatcherTerminal == "" {
			t.Fatal("the legacy dispatcher was cleared while its destination still runs it")
		}
		placesMatch(t, rec.readyPlaces, place)
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}}); !r.OK {
			t.Fatalf("stop: %+v", r)
		}
		placesMatch(t, rec.stopPlaces, place)
	})

	t.Run("a foreign or corrupt snapshot is refused", func(t *testing.T) {
		s, rec, dir, ws := stopRig(t)
		place, err := terminals.LoadPlaceIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		for name, saved := range map[string]workspaces.TerminalPlace{
			"foreign": {Workspace: "ws_ffffffffffffffff", Backend: "tmux", Container: "walkie-ab12"},
			"corrupt": {Workspace: ws.ID, Backend: "tmux", Container: "../x"},
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
					cur.Workers[0].Place = saved
				}); err != nil {
					t.Fatal(err)
				}
				cur, err := workspaces.LoadIn(dir, ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := wsops.PruneWorkers(context.Background(), dir, cur, rec, place); err == nil {
					t.Fatal("prune used a snapshot it cannot trust")
				}
				if _, _, err := terminals.WorkerTerminal(dir, cur, cur.Workers[0]); err == nil {
					t.Fatal("a snapshot nobody can trust gave a backend")
				}
				if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "2"}}); r.OK {
					t.Fatalf("stop used a snapshot it cannot trust: %+v", r)
				}
				if len(rec.stopPlaces) != 0 {
					t.Fatalf("a process was addressed in a container nobody owns: %+v", rec.stopPlaces)
				}
			})
		}
	})

	t.Run("an uncertain launch keeps a place a person can check", func(t *testing.T) {
		_, rec, dir, ws := stopRig(t)
		cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}
		place, err := terminals.LoadPlaceIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec.uncertain = true
		_, entry, err := wsops.LaunchWorker(context.Background(), dir, ws, rec, place, cfg, "Codex")
		if !errors.Is(err, terminals.ErrUncertain) {
			t.Fatalf("launch: %+v %v", entry, err)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(saved.Workers) != 2 {
			t.Fatalf("workers %+v, want the guard entry kept", saved.Workers)
		}
		guard := saved.Workers[saved.WorkerIndex(entry.Launch)]
		if guard.Terminal != "" || guard.Stage != "uncertain" {
			t.Fatalf("guard %+v, want no terminal and the guard stage", guard)
		}
		if guard.Place.Container != place.Container || guard.Place.Backend != place.Backend {
			t.Fatalf("guard place %+v, want the container the launch may have used", guard.Place)
		}
		if _, err := wsops.PruneWorkers(context.Background(), dir, saved, rec, place); err != nil {
			t.Fatal(err)
		}
		kept, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if kept.WorkerIndex(entry.Launch) < 0 {
			t.Fatalf("workers %+v, want the guard kept", kept.Workers)
		}
	})

	t.Run("a registered worker on another backend stops in its own container", func(t *testing.T) {
		s, tmux, rex, dir, ws := rexWorkerRig(t)
		cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}
		placeA, err := terminals.LoadPlaceFor(dir, ws, "rex")
		if err != nil {
			t.Fatal(err)
		}
		_, entry, err := wsops.LaunchWorker(context.Background(), dir, ws, rex, placeA, cfg, "Codex")
		if err != nil {
			t.Fatal(err)
		}
		if err := wsops.RecordWorker(dir, ws.ID, entry.Launch, 5); err != nil {
			t.Fatal(err)
		}
		d := filepath.Join(dir, "sessions", "5")
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
		statedir.WriteFile(filepath.Join(d, "role"), "worker\n")
		statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
		placeB := placeA
		placeB.Socket = "unix:///b"
		placeB.Container = "session:2"
		if err := terminals.SavePlaceFor(dir, placeB, ws.Backend); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "5"}}); !r.OK {
			t.Fatalf("stop: %+v", r)
		}
		placesMatch(t, rex.stopPlaces, placeA)
		if len(tmux.stopPlaces) != 0 {
			t.Fatalf("the workspace backend stopped another backend's worker: %+v", tmux.stopPlaces)
		}
	})

	t.Run("a detached dispatcher keeps its container until a rescue launch", func(t *testing.T) {
		_, rec, dir, ws := stopRig(t)
		cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}
		placeA, err := terminals.LoadPlaceIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: cfg,
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 1, nil },
		}
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.DispatcherTerminal = ""
			cur.DispatcherSession = 0
			cur.DispatcherStage = ""
		}); err != nil {
			t.Fatal(err)
		}
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := l.Run(context.Background(), ws); err != nil {
			t.Fatal(err)
		}
		if err := cmdline.DetachDispatcher(dir, 1); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(1000, 0)
		useFakeProcs(t, map[int]fakeProc{9800102: {ppid: 1, command: "codex", start: lstart(at)}})
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.DispatcherPID, cur.DispatcherStart = 9800102, at.Unix()
		}); err != nil {
			t.Fatal(err)
		}
		placeB := placeA
		placeB.Container = "walkie-zz99"
		if err := terminals.SavePlaceIn(dir, placeB); err != nil {
			t.Fatal(err)
		}
		rec.readyPlaces = nil
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		// A start reconciles before it decides: the detached dispatcher still runs in A, so
		// no second launch happens.
		kept, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, placeB)
		if err != nil {
			t.Fatal(err)
		}
		if kept.DispatcherTerminal == "" {
			t.Fatal("the detached dispatcher was cleared while its own container still runs it")
		}
		placesMatch(t, rec.readyPlaces, placeA)
		// The harness ends: the next reconcile clears the old record, and a rescue launch in
		// the new destination saves its own place.
		useFakeProcs(t, nil)
		rec.notReady = true
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		cleared, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, placeB)
		if err != nil {
			t.Fatal(err)
		}
		if cleared.DispatcherTerminal != "" || cleared.DispatcherStage != "" {
			t.Fatalf("dispatcher %+v, want the gone record cleared", cleared)
		}
		if cleared.DispatcherPlace != (workspaces.TerminalPlace{}) {
			t.Fatalf("dispatcher place %+v, want it cleared with the terminal", cleared.DispatcherPlace)
		}
		placesMatch(t, rec.readyPlaces, placeA)
		rec.notReady = false
		rec.readyPlaces = nil
		rescue := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: cfg, NoWait: true,
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 1, nil },
		}
		ws, err = workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := rescue.Run(context.Background(), ws)
		if err != nil {
			t.Fatal(err)
		}
		if got.DispatcherPlace.Container != placeB.Container {
			t.Fatalf("rescue place %+v, want the new destination", got.DispatcherPlace)
		}
	})
}

// A terminal that cannot answer is judged by the process walkie recorded: a reboot kills the
// tmux session, so a dead process must end the claim instead of locking the group forever.
func TestLaunchMayLiveFallsBackToTheRecordedProcess(t *testing.T) {
	at := time.Unix(1000, 0)
	for _, tc := range []struct {
		name  string
		pid   int
		start int64
		procs map[int]fakeProc
		want  bool
	}{
		{"the recorded process is gone", 9800301, at.Unix(), nil, false},
		{"the recorded process still runs", 9800302, at.Unix(),
			map[int]fakeProc{9800302: {ppid: 1, command: "codex", start: lstart(at)}}, true},
		{"no process was recorded", 0, 0, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rec, dir, ws := stopRig(t)
			rec.readyErr = errors.New("can't find session: walkie-ab12")
			useFakeProcs(t, tc.procs)
			if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
				cur.Workers[0].PID, cur.Workers[0].Start = tc.pid, tc.start
			}); err != nil {
				t.Fatal(err)
			}
			if got := wsops.LaunchMayLive(s.dir, chatgroups.PendingGroup{Workspace: ws.ID, Launch: "w1"}); got != tc.want {
				t.Fatalf("LaunchMayLive %v, want %v", got, tc.want)
			}
			if len(rec.readyPlaces) == 0 {
				t.Fatal("the backend was never asked")
			}
		})
	}
}

// A resumed worker keeps its claim: the launch process is gone, but the session's own process
// is alive, which is exactly what a resume leaves behind.
func TestLaunchMayLiveKeepsAResumedWorker(t *testing.T) {
	at := time.Unix(1000, 0)
	s, rec, dir, ws := stopRig(t)
	rec.readyErr = errors.New("can't find session: walkie-ab12")
	useFakeProcs(t, map[int]fakeProc{9800303: {ppid: 1, command: "codex", start: lstart(at)}})
	statedir.WriteFile(filepath.Join(dir, "sessions", "2", "harness-pid"),
		`{"pid":9800303,"start":`+strconv.FormatInt(at.Unix(), 10)+"}\n")
	if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers[0].PID, cur.Workers[0].Start = 9800301, at.Unix()
	}); err != nil {
		t.Fatal(err)
	}
	if !wsops.LaunchMayLive(s.dir, chatgroups.PendingGroup{Workspace: ws.ID, Launch: "w1"}) {
		t.Fatal("a resumed worker's live session was called dead")
	}
}

// A backend that answers keeps its answer, whatever the process table says.
func TestLaunchMayLiveKeepsAReadyAnswer(t *testing.T) {
	at := time.Unix(1000, 0)
	s, rec, dir, ws := stopRig(t)
	rec.notReady = true
	useFakeProcs(t, map[int]fakeProc{9800304: {ppid: 1, command: "codex", start: lstart(at)}})
	if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers[0].PID, cur.Workers[0].Start = 9800304, at.Unix()
	}); err != nil {
		t.Fatal(err)
	}
	if wsops.LaunchMayLive(s.dir, chatgroups.PendingGroup{Workspace: ws.ID, Launch: "w1"}) {
		t.Fatal("a Ready answer of false was overridden by the process table")
	}
}

// A Ready answer of true keeps the claim even when the process table says the worker is gone.
func TestLaunchMayLiveKeepsAReadyTrueAnswer(t *testing.T) {
	at := time.Unix(1000, 0)
	s, _, dir, ws := stopRig(t)
	useFakeProcs(t, nil)
	if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers[0].PID, cur.Workers[0].Start = 9800305, at.Unix()
	}); err != nil {
		t.Fatal(err)
	}
	if !wsops.LaunchMayLive(s.dir, chatgroups.PendingGroup{Workspace: ws.ID, Launch: "w1"}) {
		t.Fatal("a Ready answer of true was overridden by the process table")
	}
}

// A backend can start an agent somewhere other than the container it was given, as Terminal.app
// does when it opens a new window. The agent's own record then names that container, so its
// Ready and Stop checks look where it runs. The workspace's recorded container, where the next
// launch starts from, stays as it was.
func TestStartedLaunchSavesTheContainerTheBackendAnswers(t *testing.T) {
	for _, tc := range []struct{ name, answer, want string }{
		{"a new container", "walkie-new9", "walkie-new9"},
		{"no container", "", "walkie-ab12"},
		{"the same container", "walkie-ab12", "walkie-ab12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, rec, dir, ws := stopRig(t)
			rec.container = tc.answer
			recorded, err := terminals.LoadPlaceIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			// The rig's dispatcher and worker are stand-ins, so they are cleared for a real launch.
			if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
				cur.DispatcherTerminal, cur.DispatcherSession, cur.DispatcherStage = "", 0, ""
				cur.Workers = nil
			}); err != nil {
				t.Fatal(err)
			}
			ws, err = workspaces.LoadIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			l := &wsops.WorkspaceLaunch{State: dir, Backend: rec,
				Cfg:  harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}},
				Bind: func(string, int) error { return nil },
				Wait: func(context.Context, string, string, string) (int, error) { return 1, nil },
			}
			if _, _, err := l.Run(context.Background(), ws); err != nil {
				t.Fatal(err)
			}
			saved, err := workspaces.LoadIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			// Only the container may differ from the place the launch was given.
			want := recorded
			want.Container = tc.want
			if saved.DispatcherPlace != want {
				t.Fatalf("dispatcher place %+v, want %+v", saved.DispatcherPlace, want)
			}
			if len(saved.Workers) != 1 || saved.Workers[0].Place != want {
				t.Fatalf("worker entries %+v, want one in %+v", saved.Workers, want)
			}
			// Ready and Stop take the place through these two, so they look in the saved one.
			if _, got, err := wsops.DispatcherTerminal(saved, rec, recorded); err != nil || got.Container != tc.want {
				t.Fatalf("the dispatcher is checked in %+v (%v), want container %q", got, err, tc.want)
			}
			if _, got, err := terminals.WorkerTerminal(dir, saved, saved.Workers[0]); err != nil || got.Container != tc.want {
				t.Fatalf("the worker is checked in %+v (%v), want container %q", got, err, tc.want)
			}
			after, err := terminals.LoadPlaceIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Container != recorded.Container {
				t.Fatalf("the workspace's container became %q, want %q", after.Container, recorded.Container)
			}
		})
	}
}
