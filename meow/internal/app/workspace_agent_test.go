package app

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/daemonapi"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// agentRig is a workspace with a recorded container, a launch command, and one dispatcher
// session plus a plain worker session.
func agentRig(t *testing.T) (*server, *launchRecorder, string, workspaces.Workspace) {
	t.Helper()
	s, _, dir := newTestServer(t)
	const wsID = "ws_ab12cd34ef56ab78"
	ws := workspaces.Workspace{ID: wsID, Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux", Stage: wsops.StageAnnouncement, DispatcherSession: 1}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if err := terminals.SavePlaceIn(dir, workspaces.TerminalPlace{Workspace: wsID, Root: ws.Root, Backend: "tmux", Container: "walkie-ab12"}); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteFile(launcher.LaunchConfigPath(dir), `{"Codex": ["codex", "$walkie start"]}`); err != nil {
		t.Fatal(err)
	}
	for n, role := range map[int]string{1: "dispatcher", 2: "worker"} {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "workspace"), wsID+"\n")
		statedir.WriteFile(filepath.Join(d, "role"), role+"\n")
		statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	}
	rec := &launchRecorder{}
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return rec }
	t.Cleanup(func() { terminals.Factories["tmux"] = old })
	return s, rec, dir, ws
}

func TestWorkspaceAgentDelegation(t *testing.T) {
	t.Run("a dispatcher starts one worker in its workspace", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}})
		if !r.OK || r.ID == "" {
			t.Fatalf("delegate: %+v", r)
		}
		if len(rec.launched) != 1 || rec.launched[0].Env["WALKIE_ROLE"] != "worker" || rec.launched[0].Dir != ws.Root {
			t.Fatalf("launches %+v", rec.launched)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(saved.Workers) != 1 || saved.Workers[0].Terminal != r.ID || saved.Workers[0].Stage != "started" {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})

	t.Run("a workspace being removed starts no worker", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) { cur.Removing = true }); err != nil {
			t.Fatal(err)
		}
		r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}})
		if r.OK || !strings.Contains(r.Error, "workspace "+ws.ID+" is being removed") {
			t.Fatalf("delegate: %+v", r)
		}
		if len(rec.launched) != 0 {
			t.Fatalf("launches %+v", rec.launched)
		}
		if saved, _ := workspaces.LoadIn(dir, ws.ID); len(saved.Workers) != 0 {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})

	t.Run("only a dispatcher delegates", func(t *testing.T) {
		s, rec, _, _ := agentRig(t)
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "2"}}); r.OK {
			t.Fatalf("a worker delegated: %+v", r)
		}
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "9"}}); r.OK {
			t.Fatalf("an unknown session delegated: %+v", r)
		}
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "../1"}}); r.OK {
			t.Fatalf("a path delegated: %+v", r)
		}
		if len(rec.launched) != 0 {
			t.Fatalf("refused requests launched %d", len(rec.launched))
		}
	})

	t.Run("an uncertain launch is recorded and a stop never calls it gone", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		rec.uncertain = true
		var launch string
		rec.onLaunch = func(spec terminals.LaunchSpec) { launch = spec.Env["WALKIE_LAUNCH"] }
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}}); r.OK {
			t.Fatalf("uncertain launch accepted: %+v", r)
		}
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if len(saved.Workers) != 1 || saved.Workers[0].Stage != "uncertain" {
			t.Fatalf("workers %+v", saved.Workers)
		}
		// The worker that launch may have started registers itself after the launch gave up.
		five := filepath.Join(dir, "sessions", "5")
		if err := os.MkdirAll(five, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(five, "workspace"), ws.ID+"\n")
		statedir.WriteFile(filepath.Join(five, "role"), "worker\n")
		if err := wsops.RecordWorker(dir, ws.ID, launch, 5); err != nil {
			t.Fatal(err)
		}
		saved, _ = workspaces.LoadIn(dir, ws.ID)
		if saved.Workers[0].Stage != "uncertain" || saved.Workers[0].Session != 5 {
			t.Fatalf("the registration cleared the guard: %+v", saved.Workers)
		}
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "5"}}); r.OK {
			t.Fatalf("an uncertain worker was called stopped: %+v", r)
		}
	})

	t.Run("an uncertain launch records the window it names", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		rec.uncertain, rec.container = true, "win-new"
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}}); r.OK {
			t.Fatalf("uncertain launch accepted: %+v", r)
		}
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if len(saved.Workers) != 1 || saved.Workers[0].Stage != "uncertain" ||
			saved.Workers[0].Place.Container != "win-new" || saved.Workers[0].Terminal != "" {
			t.Fatalf("workers %+v", saved.Workers)
		}
		// With no tab on record, a person who checked the window can still forget the launch.
		if r := wsops.ForgetLaunch(dir, ws.ID, saved.Workers[0].Launch); !r.OK {
			t.Fatalf("forget refused: %+v", r)
		}
	})

	t.Run("a launch that surely started nothing leaves no worker", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		rec.failAfter = 1
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}}); r.OK {
			t.Fatalf("a failed launch was accepted: %+v", r)
		}
		if saved, _ := workspaces.LoadIn(dir, ws.ID); len(saved.Workers) != 0 {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})

	t.Run("a stop ends only the worker it names", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		for _, n := range []int{5, 6} {
			n := n
			d := filepath.Join(dir, "sessions", strconv.Itoa(n))
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
			statedir.WriteFile(filepath.Join(d, "role"), "worker\n")
			rec.onLaunch = func(spec terminals.LaunchSpec) {
				if err := wsops.RecordWorker(dir, ws.ID, spec.Env["WALKIE_LAUNCH"], n); err != nil {
					t.Error(err)
				}
			}
			if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}}); !r.OK {
				t.Fatalf("delegate: %+v", r)
			}
		}
		stops := &stopRecorder{launchRecorder: *rec}
		terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return stops }
		if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "5"}}); !r.OK {
			t.Fatalf("stop: %+v", r)
		}
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if len(saved.Workers) != 1 || saved.Workers[0].Session != 6 || len(stops.stopped) != 1 {
			t.Fatalf("workers %+v stopped %v", saved.Workers, stops.stopped)
		}
	})

	t.Run("a session that never finished starting leaves nothing behind", func(t *testing.T) {
		_, _, dir, ws := agentRig(t)
		if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{{Launch: "k1", Session: 4, Stage: "registered"}}
		}); err != nil {
			t.Fatal(err)
		}
		four := filepath.Join(dir, "sessions", "4")
		if err := os.MkdirAll(four, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(four, "workspace"), ws.ID+"\n")
		wsops.ClearWorkerSession(dir, 4)
		if saved, _ := workspaces.LoadIn(dir, ws.ID); saved.Workers[0].Session != 0 {
			t.Fatalf("the cleared worker is still recorded: %+v", saved.Workers)
		}
	})

	t.Run("a harness with no command launches nothing", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		if err := os.Remove(launcher.LaunchConfigPath(dir)); err != nil {
			t.Fatal(err)
		}
		// Every named harness has a built-in command now; Agent has none.
		if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.Dispatcher = "Agent" }); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}}); r.OK {
			t.Fatalf("missing command accepted: %+v", r)
		}
		if len(rec.launched) != 0 {
			t.Fatalf("launched %d", len(rec.launched))
		}
		_ = context.Background()
	})
}

// answerDaemon answers every request on a state folder's socket with one scripted response, so
// a command's own output can be checked without a real daemon.
func answerDaemon(t *testing.T, dir string, resp daemonapi.Response) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(dir, "meow.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req wire.Request
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				json.NewEncoder(c).Encode(resp)
			}(conn)
		}
	}()
}

// walkie agent start is the call the dispatcher's guidance teaches, so the terminal path is
// checked here too: the launch it reports, and the launch error it passes on unchanged.
func TestAgentStartCommand(t *testing.T) {
	// A unix socket path has a low length limit, so this state folder is short.
	stateDir := func(t *testing.T) string {
		t.Helper()
		dir, err := os.MkdirTemp("/tmp", "wa")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		return dir
	}

	t.Run("a launch is reported", func(t *testing.T) {
		dir := stateDir(t)
		answerDaemon(t, dir, daemonapi.Response{OK: true, Status: "worker started", ID: "term-1"})
		var out, errOut strings.Builder
		c := &cmdline.CLI{Env: clienv.Env{Dir: dir, Out: &out, Err: &errOut}}
		if code := c.Run(context.Background(), []string{"agent", "start", "1"}); code != 0 {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
		if got := strings.TrimSpace(out.String()); got != "worker started term-1" {
			t.Fatalf("printed %q", got)
		}
	})

	t.Run("a launch error is passed on", func(t *testing.T) {
		dir := stateDir(t)
		answerDaemon(t, dir, daemonapi.Response{Error: "session #1 is not a dispatcher"})
		var out, errOut strings.Builder
		c := &cmdline.CLI{Env: clienv.Env{Dir: dir, Out: &out, Err: &errOut}}
		if code := c.Run(context.Background(), []string{"agent", "start", "1"}); code != 1 {
			t.Fatalf("exit %d", code)
		}
		if !strings.Contains(errOut.String(), "walkie agent start: session #1 is not a dispatcher") {
			t.Fatalf("stderr %q", errOut.String())
		}
	})

	t.Run("no session prints the usage of start", func(t *testing.T) {
		var out, errOut strings.Builder
		c := &cmdline.CLI{Env: clienv.Env{Dir: t.TempDir(), Out: &out, Err: &errOut}}
		if code := c.Run(context.Background(), []string{"agent", "start"}); code != 2 {
			t.Fatalf("exit %d, want the usage code 2", code)
		}
		// The whole line, so the longer usage of `walkie agent` does not pass for it.
		if got := errOut.String(); got != "usage: walkie agent start <n> [harness]\n" {
			t.Fatalf("stderr %q", got)
		}
	})
}

// An uncertain worker launch whose guard cannot be saved says so: a caller that hears only
// "uncertain" would retry, and the next start would not see the guard.
func TestWorkerUncertainSaveErrorReturned(t *testing.T) {
	// The guard is written before the launch, so a disk that refuses writes afterwards still
	// leaves it on record, and the caller hears the launch failed.
	s, rec, dir, ws := agentRig(t)
	rec.uncertain = true
	wsDir := filepath.Join(dir, workspaces.DirName)
	rec.onLaunch = func(terminals.LaunchSpec) {
		// The record can no longer be replaced, the way a full disk refuses it.
		os.Chmod(wsDir, 0500)
	}
	t.Cleanup(func() { os.Chmod(wsDir, 0700) })
	if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}}); r.OK {
		t.Fatalf("an uncertain launch was accepted: %+v", r)
	}
	saved, _ := workspaces.LoadIn(dir, ws.ID)
	if len(saved.Workers) != 1 || saved.Workers[0].Stage != "uncertain" {
		t.Fatalf("the guard is not on record: %+v", saved.Workers)
	}
}

// A running worker never blocks another: each start launches one more worker, with its own
// record, in the harness asked for or the dispatcher's.
func TestSecondWorkerLaunches(t *testing.T) {
	s, rec, dir, ws := agentRig(t)
	first := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}})
	second := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1", "harness": "Codex"}})
	if !first.OK || !second.OK || first.ID == second.ID || len(rec.launched) != 2 {
		t.Fatalf("first %+v second %+v launches %d", first, second, len(rec.launched))
	}
	for _, spec := range rec.launched {
		if spec.Env["WALKIE_HARNESS"] != "Codex" || spec.Env["WALKIE_LAUNCH"] == "" {
			t.Fatalf("worker spec %+v", spec.Env)
		}
	}
	saved, _ := workspaces.LoadIn(dir, ws.ID)
	if len(saved.Workers) != 2 || saved.Workers[0].Terminal == saved.Workers[1].Terminal {
		t.Fatalf("workers %+v", saved.Workers)
	}
	if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1", "harness": "Nope"}}); r.OK || len(rec.launched) != 2 {
		t.Fatalf("an unknown harness was launched: %+v", r)
	}
}

// A record an older build wrote with one worker moves into the list once, and the old fields
// are gone from the file after that write.
func TestOldWorkerRecordMovesIntoTheList(t *testing.T) {
	_, _, dir, ws := agentRig(t)
	path, _ := workspaces.PathIn(dir, ws.ID)
	raw, _ := os.ReadFile(path)
	old := strings.Replace(string(raw), `"dispatcher_session":1`, `"dispatcher_session":1,"worker_terminal":"term-w","worker_session":2,"worker_stage":"started"`, 1)
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := workspaces.Update(dir, ws.ID, func(*workspaces.Workspace) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 1 || got.Workers[0].Session != 2 || got.Workers[0].Terminal != "term-w" {
		t.Fatalf("workers %+v", got.Workers)
	}
	after, _ := os.ReadFile(path)
	if strings.Contains(string(after), "worker_terminal") {
		t.Fatalf("old fields stayed: %s", after)
	}
	again, _ := workspaces.LoadIn(dir, ws.ID)
	if len(again.Workers) != 1 {
		t.Fatalf("the move ran twice: %+v", again.Workers)
	}
}

// A healed tmux server starts its pane ids again at %0, so a recorded pane can hold another
// agent now. The recorded process decides: one that is gone makes the worker gone too.
func TestPruneDropsAWorkerWhoseRecordedProcessIsGone(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{
			{Launch: "dead", Terminal: "%1", Stage: "started", PID: 9800101, Start: at.Unix()},
			{Launch: "alive", Terminal: "%2", Stage: "started", PID: 9800102, Start: at.Unix()},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{9800102: {ppid: 1, command: "codex", start: lstart(at)}})
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.PruneWorkers(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 1 || got.Workers[0].Launch != "alive" {
		t.Fatalf("workers %+v, want only the live one", got.Workers)
	}
}

// A launch that could not read its pid leaves the session's own harness process as the record.
func TestPruneDropsARegisteredWorkerWhoseHarnessProcessIsGone(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{{Launch: "w", Terminal: "%1", Session: 2, Stage: "registered"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, nil)
	statedir.WriteFile(filepath.Join(dir, "sessions", "2", "harness-pid"), `{"pid":9800103,"start":1000}`+"\n")
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.PruneWorkers(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 0 {
		t.Fatalf("workers %+v, want none", got.Workers)
	}
}

// A worker that restarted in its pane runs in a new process, so its session decides; the launch
// pid is stale.
func TestPruneKeepsAWorkerWhoseSessionRuns(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{
			{Launch: "restarted", Terminal: "%1", Session: 2, Stage: "registered", PID: 9800303, Start: at.Unix()},
			{Launch: "never-registered", Terminal: "%2", Stage: "started", PID: 9800304, Start: at.Unix()},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{9800305: {ppid: 1, command: "codex", start: lstart(at)}})
	statedir.WriteFile(filepath.Join(dir, "sessions", "2", "harness-pid"), `{"pid":9800305,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.PruneWorkers(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 1 || got.Workers[0].Launch != "restarted" {
		t.Fatalf("workers %+v, want only the restarted one kept", got.Workers)
	}
}

// A role is gone only when both records are gone: a launch process that still runs keeps it.
func TestPruneKeepsAWorkerWhoseLaunchProcessStillRuns(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{{Launch: "w", Terminal: "%1", Session: 2, Stage: "registered", PID: 9800306, Start: at.Unix()}}
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{9800306: {ppid: 1, command: "codex", start: lstart(at)}})
	statedir.WriteFile(filepath.Join(dir, "sessions", "2", "harness-pid"), `{"pid":9800307,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.PruneWorkers(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 1 {
		t.Fatalf("workers %+v, want the entry kept", got.Workers)
	}
}

// Both records readable and dead: the launch pid gone and the session's own process gone too.
func TestPruneDropsAWorkerWhoseLaunchAndSessionAreGone(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{{Launch: "w", Terminal: "%1", Session: 2, Stage: "registered", PID: 9800308, Start: at.Unix()}}
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, nil)
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "2", "harness-pid"), `{"pid":9800309,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n"); err != nil {
		t.Fatal(err)
	}
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.PruneWorkers(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 0 {
		t.Fatalf("workers %+v, want the entry dropped", got.Workers)
	}
}

// A worker that restarted holds its session's process once that session closes, so the next
// prune keeps it.
func TestAClosedWorkerKeepsTheProcessThatRuns(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Announcement = "120363000000000001@g.us"
		cur.Workers = []workspaces.WorkerEntry{{Launch: "w", Terminal: "%1", Session: 2, Stage: "registered", PID: 9800403, Start: at.Unix()}}
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{9800404: {ppid: 1, command: "codex", start: lstart(at)}})
	d := filepath.Join(dir, "sessions", "2")
	for name, body := range map[string]string{
		workspaces.File:   ws.ID + "\n",
		statedir.RoleFile: "worker\n",
		"harness":         "Codex\n",
		"group":           ws.Announcement + "\n",
		"harness-pid":     `{"pid":9800404,"start":` + strconv.FormatInt(at.Unix(), 10) + `}` + "\n",
	} {
		statedir.WriteFile(filepath.Join(d, name), body)
	}
	if code, out, errOut := runTestCLI(t, dir, "close", "2"); code != 0 {
		t.Fatalf("close: exit %d (out %q err %q)", code, out, errOut)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Workers) != 1 || saved.Workers[0].Session != 0 || saved.Workers[0].PID != 9800404 {
		t.Fatalf("workers %+v, want the session cleared and the process kept", saved.Workers)
	}
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := wsops.PruneWorkers(context.Background(), dir, saved, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept.Workers) != 1 {
		t.Fatalf("workers %+v, want the restarted worker kept", kept.Workers)
	}
}

// A number a dead session held can be retaken before its entry is cleared; the new launch
// replaces that stale entry.
func TestRecordWorkerReplacesAnEntryForARetakenNumber(t *testing.T) {
	s, _, dir, ws := agentRig(t)
	_ = s
	if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{{Launch: "old", Session: 1, Stage: "registered"}}
	}); err != nil {
		t.Fatal(err)
	}
	if err := wsops.RecordWorker(dir, ws.ID, "new-launch", 1); err != nil {
		t.Fatal(err)
	}
	got, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 1 || got.Workers[0].Session != 1 || got.Workers[0].Launch == "old" {
		t.Fatalf("workers %+v, want the stale entry replaced", got.Workers)
	}
}
