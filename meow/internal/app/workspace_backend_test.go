package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// backendRig is a stopped workspace with one worker on tmux, seen from its project folder.
func backendRig(t *testing.T) (*cli, *bytes.Buffer, workspaces.Workspace) {
	t.Helper()
	dir := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	ws, err := workspaces.For(root)
	if err != nil {
		t.Fatal(err)
	}
	ws.Dispatcher, ws.Backend = "Codex", "tmux"
	ws.Workers = []workspaces.WorkerEntry{{Launch: "w1", Terminal: "%2", Stage: "started", Harness: "Codex"}}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if err := terminals.SavePlaceIn(dir, workspaces.TerminalPlace{Workspace: ws.ID, Root: root, Backend: "tmux", Container: "walkie-1"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := newCLI(dir)
	c.Out, c.Err = &out, &out
	t.Setenv("REX_SERVER", "unix:///tmp/rex.sock")
	oldRun, oldLook := terminals.RealTermRun, platform.LookProgram
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) { return "", nil }
	platform.LookProgram = func(string) (string, error) { return "/opt/rex dir/rex", nil }
	t.Cleanup(func() { terminals.RealTermRun, platform.LookProgram = oldRun, oldLook })
	return c, &out, ws
}

func TestWorkspaceBackendMovesTheRecordAndLeavesRunningWorkers(t *testing.T) {
	c, out, ws := backendRig(t)
	if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	saved, err := workspaces.LoadIn(c.Dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Backend != "rex" || saved.Workers[0].Backend != "tmux" {
		t.Fatalf("record %+v", saved)
	}
	if place, err := terminals.LoadPlaceFor(c.Dir, saved, "tmux"); err != nil || place.Container != "walkie-1" {
		t.Fatalf("old place %+v %v", place, err)
	}
	if _, err := terminals.LoadPlaceIn(c.Dir, ws.ID); !os.IsNotExist(err) {
		t.Fatalf("the workspace still has the old place: %v", err)
	}
	server, err := terminals.LoadRexServer(c.Dir)
	if err != nil || server.Socket != "unix:///tmp/rex.sock" || server.Program != "/opt/rex dir/rex" {
		t.Fatalf("rex server %+v %v", server, err)
	}
}

func TestWorkspaceBackendRefusals(t *testing.T) {
	t.Run("a running dispatcher", func(t *testing.T) {
		c, out, ws := backendRig(t)
		workspaces.Update(c.Dir, ws.ID, func(cur *workspaces.Workspace) { cur.DispatcherTerminal, cur.DispatcherStage = "%1", "registered" })
		if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 1 || !strings.Contains(out.String(), "dispatcher") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("outside Rex", func(t *testing.T) {
		c, out, _ := backendRig(t)
		t.Setenv("REX_SERVER", "")
		if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 1 || !strings.Contains(out.String(), "REX_SERVER") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("a dead server", func(t *testing.T) {
		c, out, ws := backendRig(t)
		terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
			return "", errors.New("no Rex server is running")
		}
		if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 1 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if saved, _ := workspaces.LoadIn(c.Dir, ws.ID); saved.Backend != "tmux" {
			t.Fatalf("record changed: %+v", saved)
		}
	})
	t.Run("a folder with no workspace", func(t *testing.T) {
		c, out, _ := backendRig(t)
		root, _ := filepath.EvalSymlinks(t.TempDir())
		t.Chdir(root)
		if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 1 {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("bad arguments", func(t *testing.T) {
		c, out, _ := backendRig(t)
		for _, args := range [][]string{nil, {"nope"}, {"rex", "x"}} {
			if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), args); code != 2 {
				t.Fatalf("%q: exit %d: %s", args, code, out)
			}
		}
	})
}

func TestRexCallsUseThePlaceProgram(t *testing.T) {
	var got []string
	run := func(_ context.Context, argv []string, _ string) (string, error) {
		got = argv
		return `{"child":{"pid":1}}`, nil
	}
	b, err := terminals.BackendFor("rex", run)
	if err != nil {
		t.Fatal(err)
	}
	place := workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Backend: "rex", Socket: "unix:///x", Program: "/opt/rex dir/rex", Container: "session:1"}
	if _, err := b.Ready(context.Background(), place, "block:1"); err != nil {
		t.Fatal(err)
	}
	if got[0] != "/opt/rex dir/rex" {
		t.Fatalf("argv %q", got)
	}
}

func TestLaunchOnRexFillsThePlaceFromTheRecordedServer(t *testing.T) {
	dir := t.TempDir()
	if err := terminals.SaveRexServer(dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
		t.Fatal(err)
	}
	got := terminals.NewPlace(dir, workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: "/r", Backend: "rex"}, "rex")
	if got.Socket != "unix:///x" || got.Program != "/opt/rex" || got.Backend != "rex" {
		t.Fatalf("place %+v", got)
	}
	if got := terminals.NewPlace(dir, workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: "/r", Backend: "tmux"}, "tmux"); got.Socket != "" {
		t.Fatalf("a tmux place took the Rex server: %+v", got)
	}
}

func TestWorkspaceBackendRoundTripKeepsEveryWorkersPlace(t *testing.T) {
	c, out, ws := backendRig(t)
	for _, name := range []string{"rex", "tmux"} {
		if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{name}); code != 0 {
			t.Fatalf("%s: exit %d: %s", name, code, out)
		}
	}
	saved, err := workspaces.LoadIn(c.Dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Backend != "tmux" || saved.Workers[0].Backend != "" {
		t.Fatalf("record %+v", saved)
	}
	place, err := terminals.LoadPlaceIn(c.Dir, ws.ID)
	if err != nil || place.Container != "walkie-1" {
		t.Fatalf("the plain place did not come back: %+v %v", place, err)
	}
	if _, _, err := terminals.WorkerTerminal(c.Dir, saved, saved.Workers[0]); err != nil {
		t.Fatalf("worker place: %v", err)
	}
}

func TestWorkspaceBackendRefreshesTheServerWhenAlreadyOnRex(t *testing.T) {
	c, out, ws := backendRig(t)
	if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	saved, _ := workspaces.LoadIn(c.Dir, ws.ID)
	if err := terminals.SavePlaceFor(c.Dir, workspaces.TerminalPlace{Workspace: ws.ID, Root: ws.Root, Backend: "rex", Socket: "unix:///old", Container: "session:1"}, saved.Backend); err != nil {
		t.Fatal(err)
	}
	// The saved Rex space and the agents already in Rex were made on the old address too.
	oldPlace := workspaces.TerminalPlace{Workspace: ws.ID, Root: ws.Root, Backend: "rex", Socket: "unix:///old", Container: "session:1"}
	tmuxPlace := workspaces.TerminalPlace{Workspace: ws.ID, Root: ws.Root, Backend: "tmux", Container: "walkie-x"}
	if err := terminals.SaveRexSpace(c.Dir, terminals.RexSpaceDest{Workspace: ws.ID, Socket: "unix:///old", Session: "session:1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaces.Update(c.Dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{{Launch: "in-rex", Place: oldPlace}, {Launch: "in-tmux", Backend: "tmux", Place: tmuxPlace}}
		cur.DispatcherStage, cur.DispatcherPlace = "registered", oldPlace
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_SERVER", "unix:///new")
	if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	place, err := terminals.LoadPlaceIn(c.Dir, ws.ID)
	if err != nil || place.Socket != "unix:///new" {
		t.Fatalf("place %+v %v", place, err)
	}
	if dest, err := terminals.LoadRexSpace(c.Dir, ws.ID); err != nil || dest.Socket != "unix:///new" || dest.Session != "session:1" {
		t.Fatalf("saved Rex space %+v %v, want session:1 on the new address", dest, err)
	}
	cur, _ := workspaces.LoadIn(c.Dir, ws.ID)
	if cur.Workers[0].Place.Socket != "unix:///new" || cur.DispatcherPlace.Socket != "unix:///new" {
		t.Fatalf("Rex agents kept the old address: worker %+v, dispatcher %+v", cur.Workers[0].Place, cur.DispatcherPlace)
	}
	if cur.Workers[1].Place != tmuxPlace {
		t.Fatalf("a tmux agent's place changed: %+v", cur.Workers[1].Place)
	}
}

func TestRefusedSwitchWritesNoServerRecord(t *testing.T) {
	c, _, _ := backendRig(t)
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
		return "", errors.New("no Rex server is running")
	}
	wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"})
	if _, err := terminals.LoadRexServer(c.Dir); !os.IsNotExist(err) {
		t.Fatalf("server record: %v", err)
	}
}

func TestSwitchRefusesAnUncertainDispatcher(t *testing.T) {
	c, out, ws := backendRig(t)
	workspaces.Update(c.Dir, ws.ID, func(cur *workspaces.Workspace) { cur.DispatcherStage = "uncertain" })
	if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 1 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestRexErrorsStayApart(t *testing.T) {
	place := workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Backend: "rex", Socket: "unix:///x", Container: "session:1"}
	dead := func(context.Context, []string, string) (string, error) {
		return "", errors.New("no Rex server is running at /x, and autostart is disabled")
	}
	b, _ := terminals.BackendFor("rex", dead)
	if _, err := b.Ensure(context.Background(), place); err == nil || errors.Is(err, terminals.ErrBadRecord) {
		t.Fatalf("a dead server read as a lost session: %v", err)
	}
	called := false
	b, _ = terminals.BackendFor("rex", func(context.Context, []string, string) (string, error) { called = true; return "", nil })
	empty := place
	empty.Socket = ""
	if _, err := b.Ready(context.Background(), empty, "block:1"); !errors.Is(err, terminals.ErrBadRecord) || called {
		t.Fatalf("empty socket: %v called %v", err, called)
	}
}

func TestRexReadyAndStopRunTheProvedCommands(t *testing.T) {
	proc := exec.Command("sleep", "30")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { proc.Wait(); close(done) }()
	t.Cleanup(func() { proc.Process.Kill(); <-done })
	pid := proc.Process.Pid
	start := ownership.LaunchedStart(pid)
	var calls []string
	run := func(_ context.Context, argv []string, _ string) (string, error) {
		call := strings.Join(argv[4:], " ")
		calls = append(calls, call)
		if strings.HasPrefix(call, "block close") {
			proc.Process.Kill()
			<-done
		}
		return `{"child":{"pid":` + strconv.Itoa(pid) + `}}`, nil
	}
	b, _ := terminals.BackendFor("rex", run)
	place := workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Backend: "rex", Socket: "unix:///x", Container: "session:1"}
	if ok, err := b.Ready(context.Background(), place, "block:1"); err != nil || !ok {
		t.Fatalf("ready %v %v", ok, err)
	}
	got, err := b.Stop(context.Background(), place, "block:1", ownership.Record{Pid: pid, Start: start})
	if err != nil || got != pid {
		t.Fatalf("stop %d %v", got, err)
	}
	want := []string{"block call process -s session:1 --block block:1", "block call process -s session:1 --block block:1", "block close -s session:1 block:1"}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls %q", calls)
	}
}

func TestSwitchToRexRestoresAParkedPlaceWithTheProvedAddress(t *testing.T) {
	c, out, ws := backendRig(t)
	if err := terminals.SavePlaceFor(c.Dir, workspaces.TerminalPlace{Workspace: ws.ID, Root: ws.Root, Backend: "rex", Socket: "unix:///old", Program: "/old/rex", Container: "session:1"}, "tmux"); err != nil {
		t.Fatal(err)
	}
	if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	place, err := terminals.LoadPlaceIn(c.Dir, ws.ID)
	if err != nil || place.Socket != "unix:///tmp/rex.sock" || place.Program != "/opt/rex dir/rex" || place.Container != "session:1" {
		t.Fatalf("place %+v %v", place, err)
	}
	path, _ := terminals.PlacePathIn(c.Dir, ws.ID)
	if _, err := os.Stat(strings.TrimSuffix(path, ".json") + ".rex.json"); !os.IsNotExist(err) {
		t.Fatalf("the restored place left a twin: %v", err)
	}
}

func TestFailedParkLeavesTheRecordAlone(t *testing.T) {
	c, out, ws := backendRig(t)
	path, _ := terminals.PlacePathIn(c.Dir, ws.ID)
	// A folder where the file belongs makes the write fail.
	if err := os.MkdirAll(strings.TrimSuffix(path, ".json")+".tmux.json", 0o700); err != nil {
		t.Fatal(err)
	}
	if code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"terminal"}); code != 1 {
		t.Fatalf("exit %d: %s", code, out)
	}
	saved, err := workspaces.LoadIn(c.Dir, ws.ID)
	if err != nil || saved.Backend != "tmux" || saved.Workers[0].Backend != "" {
		t.Fatalf("record %+v %v", saved, err)
	}
	if _, err := terminals.LoadPlaceIn(c.Dir, ws.ID); err != nil {
		t.Fatalf("plain place: %v", err)
	}
}

func TestInitWithRexOutsideRexSavesNoWorkspace(t *testing.T) {
	_, _, dir := workspaceCLI(t)
	enterTestRepo(t, "shop-api")
	t.Setenv("REX_SERVER", "")
	code, _, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex", "--backend", "rex")
	if code != 1 || !strings.Contains(errOut, "REX_SERVER") {
		t.Fatalf("exit %d: %q", code, errOut)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "workspaces")); len(entries) != 0 {
		t.Fatalf("a workspace was saved: %v", entries)
	}
}

// After a restart the dispatcher's process is gone but its terminal stays on record. A process
// proven gone cannot clash with a new one, so the switch goes on and forgets the old terminal;
// anything that might still run keeps the refusal.
func TestWorkspaceBackendAfterTheDispatcherIsGone(t *testing.T) {
	at := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		procs  map[int]fakeProc
		pid    int
		start  int64
		stage  string
		wantOK bool
	}{
		"a dispatcher process that is gone": {procs: map[int]fakeProc{}, pid: 9800701, start: at.Unix(), stage: "detached", wantOK: true},
		"a pid now held by another process": {procs: map[int]fakeProc{9800701: {ppid: 1, command: "zsh", start: lstart(at.Add(time.Hour))}}, pid: 9800701, start: at.Unix(), stage: "detached", wantOK: true},
		"a dispatcher that still runs":      {procs: map[int]fakeProc{9800701: {ppid: 1, command: "claude", start: lstart(at)}}, pid: 9800701, start: at.Unix(), stage: "started"},
		"no dispatcher pid on record":       {procs: map[int]fakeProc{}, stage: "started"},
		"an uncertain launch":               {procs: map[int]fakeProc{}, pid: 9800701, start: at.Unix(), stage: "uncertain"},
	} {
		t.Run(name, func(t *testing.T) {
			c, out, ws := backendRig(t)
			useFakeProcs(t, tc.procs)
			workspaces.Update(c.Dir, ws.ID, func(cur *workspaces.Workspace) {
				cur.DispatcherTerminal, cur.DispatcherPID, cur.DispatcherStart, cur.DispatcherStage = "%1", tc.pid, tc.start, tc.stage
			})
			code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"})
			saved, err := workspaces.LoadIn(c.Dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantOK {
				if code != 1 || saved.Backend != "tmux" || saved.DispatcherTerminal != "%1" {
					t.Fatalf("exit %d, record %+v: %s", code, saved, out)
				}
				return
			}
			if code != 0 || saved.Backend != "rex" {
				t.Fatalf("exit %d, record %+v: %s", code, saved, out)
			}
			if saved.DispatcherTerminal != "" || saved.DispatcherPID != 0 || saved.DispatcherStart != 0 || saved.DispatcherStage != "" {
				t.Fatalf("the old dispatcher stays on record: %+v", saved)
			}
		})
	}
}

// A start that began a new launch between the check and the clear changes the record first;
// the switch must then keep refusing, even before that launch has a terminal.
func TestWorkspaceBackendRefusesALaunchThatCameInBetween(t *testing.T) {
	at := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	c, out, ws := backendRig(t)
	useFakeProcs(t, map[int]fakeProc{})
	workspaces.Update(c.Dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherTerminal, cur.DispatcherPID, cur.DispatcherStart, cur.DispatcherStage = "%1", 9800701, at.Unix(), "detached"
	})
	// The rex check runs after the gone proof and before the clear, so a launch lands here.
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
		workspaces.Update(c.Dir, ws.ID, func(cur *workspaces.Workspace) {
			cur.DispatcherTerminal, cur.DispatcherPID, cur.DispatcherStart, cur.DispatcherStage = "", 0, 0, "uncertain"
		})
		return "", nil
	}
	code := wsops.WorkspaceBackendStep(&c.Env, context.Background(), []string{"rex"})
	saved, _ := workspaces.LoadIn(c.Dir, ws.ID)
	if code != 1 || saved.Backend != "tmux" || saved.DispatcherStage != "uncertain" {
		t.Fatalf("exit %d, record %+v: %s", code, saved, out)
	}
}
