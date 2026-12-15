package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// workspaceCLI starts a daemon with a fake WhatsApp and returns the state folder it serves.
func workspaceCLI(t *testing.T) (*server, *fakeWA, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	serveTest(t, s, dir)
	return s, wa, dir
}

// describeAnnouncement gives the fake community the one default subgroup provisioning wants.
func describeAnnouncement(wa *fakeWA) string {
	community := "120363000000000001@g.us"
	return announceFake(wa, community)
}

func TestWorkspaceCLI(t *testing.T) {
	t.Run("status never calls a workspace pending while an agent is recorded", func(t *testing.T) {
		var out strings.Builder
		c := &cli{Env: clienv.Env{Out: &out}}
		wsops.PrintWorkspace(&c.Env, workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: "/tmp/p", Name: "proj", Kind: "dir",
			Workers: []workspaces.WorkerEntry{{Launch: "w1", Terminal: "term-w"}}})
		if strings.Contains(out.String(), "launch: pending") {
			t.Fatalf("status called a workspace with a worker pending: %q", out.String())
		}
	})

	t.Run("init provisions and reports a pending launch", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, wa, dir := workspaceCLI(t)
		announcement := describeAnnouncement(wa)

		code, out, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex", "--backend", "herdr")
		if code != 0 {
			t.Fatalf("init: exit %d (%q %q)", code, out, errOut)
		}
		for _, want := range []string{"workspace ws_", "shop-api", "community 120363000000000001@g.us", "announcement " + announcement, "dispatcher Codex", "backend herdr", "launch: pending"} {
			if !strings.Contains(out, want) {
				t.Fatalf("init output %q does not hold %q", out, want)
			}
		}
		// This release plans and routes only; it must never claim a ready workspace.
		if strings.Contains(out, "ready") {
			t.Fatalf("init claimed readiness: %q", out)
		}
		ws, err := workspaces.For(".")
		if err != nil {
			t.Fatal(err)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Dispatcher != "Codex" || saved.Backend != "herdr" || saved.Stage != wsops.StageAnnouncement {
			t.Fatalf("record %+v", saved)
		}
		// A second init keeps the recorded choices and creates nothing.
		made := wa.makeCount
		code, out, errOut = runTestCLI(t, dir, "workspace", "init", "--dispatcher", "OMP", "--backend", "tmux")
		if code != 0 {
			t.Fatalf("second init: exit %d (%q %q)", code, out, errOut)
		}
		if !strings.Contains(out, "dispatcher Codex") || !strings.Contains(out, "backend herdr") {
			t.Fatalf("second init changed the recorded choices: %q", out)
		}
		if wa.makeCount != made {
			t.Fatalf("second init created %d groups", wa.makeCount-made)
		}
	})

	t.Run("init with no --backend records the terminal it runs in", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, wa, dir := workspaceCLI(t)
		describeAnnouncement(wa)
		paneEnv(t, map[string]string{"TMUX_PANE": "%3", "TMUX": "/tmp/walkie-test-tmux/default,100,0"})
		code, out, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex")
		if code != 0 {
			t.Fatalf("init: exit %d (%q %q)", code, out, errOut)
		}
		ws, err := workspaces.For(".")
		if err != nil {
			t.Fatal(err)
		}
		if saved, err := workspaces.LoadIn(dir, ws.ID); err != nil || saved.Backend != "tmux" {
			t.Fatalf("record %+v %v, want backend tmux", saved, err)
		}
	})

	t.Run("missing and unsupported choices", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		if code, _, errOut := runTestCLI(t, dir, "workspace", "init"); code == 0 || !strings.Contains(errOut, "Claude Code") {
			t.Fatalf("init without a dispatcher: exit %d (%q)", code, errOut)
		}
		if code, _, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Nope"); code == 0 || !strings.Contains(errOut, "unknown") {
			t.Fatalf("unknown dispatcher: exit %d (%q)", code, errOut)
		}
		if code, _, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex", "--backend", "tty"); code == 0 || !strings.Contains(errOut, "backend") {
			t.Fatalf("unknown backend: exit %d (%q)", code, errOut)
		}
	})

	t.Run("status before init", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		code, out, _ := runTestCLI(t, dir, "workspace", "status")
		if code == 0 || !strings.Contains(out, "no workspace record") {
			t.Fatalf("status without a record: exit %d (%q)", code, out)
		}
	})

	t.Run("provisioning error reaches the caller", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, wa, dir := workspaceCLI(t)
		wa.subErr = errors.New("timed out")
		code, out, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex")
		if code != 1 || !strings.Contains(errOut, "cannot list subgroups") {
			t.Fatalf("init with a broken daemon: exit %d (%q %q)", code, out, errOut)
		}
		if !strings.Contains(out, "community 120363000000000001@g.us") {
			t.Fatalf("init lost the community it made: %q", out)
		}
	})

	t.Run("legacy owner keeps its binding", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, wa, dir := workspaceCLI(t)
		// The harness identity goes after the helper: newTestServer clears the
		// harness env so each test only sees what it sets itself.
		t.Setenv("WALKIE_HARNESS", "Codex")
		t.Setenv("CODEX_THREAD_ID", "thread-legacy-1")
		describeAnnouncement(wa)
		d := filepath.Join(dir, "sessions", "1")
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{
			"harness": "Codex", "harness-id": "thread-legacy-1", "group": firstGroup,
			"group-name": "#1 cx • shop-api", "label": "shop-api", "project": "shop-api",
			"seen": strconv.FormatInt(time.Now().Unix(), 10), "thinking": "on",
		} {
			if err := os.WriteFile(filepath.Join(d, name), []byte(value+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}

		if code, out, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex"); code != 0 {
			t.Fatalf("init: exit %d (%q %q)", code, out, errOut)
		}
		// Initializing the workspace leaves the calling session's own binding alone.
		if got := statedir.SessionFile(d, workspaces.File); got != "" {
			t.Fatalf("init moved the legacy session to workspace %q", got)
		}
		made := wa.makeCount
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start for a legacy owner: exit %d (%q %q)", code, out, errOut)
		}
		if wa.makeCount != made {
			t.Fatalf("start for a legacy owner made %d groups", wa.makeCount-made)
		}
		// A session the user paused on purpose is still this shell's own: start hands the
		// number back instead of making a second group behind the pause.
		if err := os.WriteFile(filepath.Join(d, "stop"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut = runTestCLI(t, dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start for a paused owner: exit %d (%q %q)", code, out, errOut)
		}
		if wa.makeCount != made {
			t.Fatalf("start for a paused owner made %d groups", wa.makeCount-made)
		}
	})

	t.Run("a worktree shares the workspace", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, wa, dir := workspaceCLI(t)
		describeAnnouncement(wa)
		main, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex"); code != 0 {
			t.Fatalf("init in the main checkout: exit %d (%q %q)", code, out, errOut)
		}
		ws, err := workspaces.For(main)
		if err != nil {
			t.Fatal(err)
		}
		worktree := filepath.Join(t.TempDir(), "feature")
		cmd := exec.Command("git", "worktree", "add", "-q", worktree, "-b", "feature")
		cmd.Dir = main
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git worktree add: %v\n%s", err, out)
		}
		t.Chdir(worktree)
		code, out, errOut := runTestCLI(t, dir, "workspace", "status")
		if code != 0 || !strings.Contains(out, ws.ID) {
			t.Fatalf("status in a worktree: exit %d (%q %q)", code, out, errOut)
		}
	})
}

// Status splits what is known about every agent: the process, the harness, the watcher, the
// task and the progress the agent reported. A value nobody recorded says unknown.
func TestWorkspaceStatusSplit(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	statedir.WriteFile(filepath.Join(d, "status-mark"), "✅")
	var out strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, Out: &out}}
	wsops.PrintWorkspace(&c.Env, workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: "/tmp/p", Name: "proj", Kind: "dir",
		Dispatcher: "Codex", DispatcherSession: 1, DispatcherStage: "registered",
		Workers: []workspaces.WorkerEntry{{Launch: "w1", Harness: "OMP", Stage: "started"}}})
	text := out.String()
	coord, worker := lineWith(text, "dispatcher #1"), lineWith(text, "worker OMP")
	for _, line := range []string{coord, worker} {
		for _, label := range []string{"process ", "harness ", "watcher ", "progress "} {
			if !strings.Contains(line, label) {
				t.Fatalf("line %q has no %q in\n%s", line, label, text)
			}
		}
	}
	if !strings.Contains(coord, "progress turn ended") {
		t.Fatalf("dispatcher line %q", coord)
	}
	if !strings.Contains(worker, "progress unknown") {
		t.Fatalf("worker line %q", worker)
	}
}

func lineWith(text, prefix string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// An uncertain worker shows its launch token and the command that forgets it, since it has no
// session number to name.
func TestWorkspaceStatusNamesAnUncertainLaunch(t *testing.T) {
	var out strings.Builder
	c := &cli{Env: clienv.Env{Dir: t.TempDir(), Out: &out}}
	wsops.PrintWorkspace(&c.Env, workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: "/tmp/p", Name: "proj", Kind: "dir",
		Workers: []workspaces.WorkerEntry{{Launch: "a1b2c3", Harness: "OMP", Stage: "uncertain"}, {Launch: "d4e5f6", Harness: "Codex", Stage: "started"},
			{Launch: "session-4", Session: 4, Harness: "OpenCode", Stage: "registered"}}})
	text := out.String()
	if !strings.Contains(lineWith(text, "worker OpenCode"), "walkie agent stop --launch ws_ab12cd34ef56ab78 session-4") {
		t.Fatalf("a no-terminal worker with a session names no forget command:\n%s", text)
	}
	if !strings.Contains(lineWith(text, "worker OMP"), "walkie agent stop --launch ws_ab12cd34ef56ab78 a1b2c3") {
		t.Fatalf("the uncertain worker line names no forget command:\n%s", text)
	}
	if strings.Contains(text, "d4e5f6") {
		t.Fatalf("a started worker shows a forget command:\n%s", text)
	}
}

// init never replaces a record it cannot read: it may still name a community and a running
// dispatcher, and a blank one would make a second community.
func TestWorkspaceInitKeepsAnUnreadableRecord(t *testing.T) {
	enterTestRepo(t, "shop-api")
	_, wa, dir := workspaceCLI(t)
	describeAnnouncement(wa)
	cwd, _ := os.Getwd()
	w, _ := workspaces.For(cwd)
	path := filepath.Join(dir, workspaces.DirName, w.ID+".json")
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, []byte("{not json"), 0600)
	if code, _, _ := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex"); code == 0 {
		t.Fatal("init accepted an unreadable record")
	}
	if data, _ := os.ReadFile(path); string(data) != "{not json" {
		t.Fatalf("record rewritten: %q", data)
	}
}

func TestDispatcherCLIAndLegacyAlias(t *testing.T) {
	for _, flag := range []string{"--dispatcher", "--coordinator"} {
		t.Run(flag, func(t *testing.T) {
			enterTestRepo(t, "shop-api")
			_, wa, dir := workspaceCLI(t)
			describeAnnouncement(wa)
			code, out, errOut := runTestCLI(t, dir, "workspace", "init", flag, "Codex", "--backend", "terminal")
			if code != 0 || !strings.Contains(out, "dispatcher Codex") || strings.Contains(out, "\ncoordinator ") {
				t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
			}
		})
	}
	t.Run("conflicting names", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, wa, dir := workspaceCLI(t)
		describeAnnouncement(wa)
		code, _, _ := runTestCLI(t, dir, "workspace", "init", "--dispatcher", "Codex", "--coordinator", "OMP")
		if code == 0 || wa.makeCount != 0 {
			t.Fatalf("conflicting names mutated workspace: code=%d calls=%d", code, wa.makeCount)
		}
	})
}

func TestWorkspaceLaunchShowsPinWarning(t *testing.T) {
	_, wa, dir, ws := fixRig(t, "dispatcher", true)
	wa.sendErr = errors.New("send refused")
	ws.Dispatcher = "Claude Code"
	ws.Backend = "tmux"
	ws.DispatcherSession = 0
	ws.DispatcherStage = "started"
	ws.DispatcherTerminal = "old-terminal"
	ws.Workers = []workspaces.WorkerEntry{{Launch: "w1", Session: 2, Stage: "registered", Harness: "Claude Code"}}
	workspaces.SaveIn(dir, ws)
	terminals.SavePlaceIn(dir, workspaces.TerminalPlace{Workspace: ws.ID, Root: ws.Root, Backend: "tmux", Container: "test"})
	// The dispatcher's harness runs, so the wait takes its session for this launch.
	at := time.Unix(1000, 0)
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9801101,"start":1000}`+"\n")
	useFakeProcs(t, map[int]fakeProc{9801101: {ppid: 1, command: "claude", start: lstart(at)}})
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return &launchRecorder{} }
	t.Cleanup(func() { terminals.Factories["tmux"] = old })
	c := newCLI(dir)
	var warnings, output strings.Builder
	c.Err = &warnings
	c.Out = &output
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := wsops.LaunchWorkspaceAs(&c.Env, ctx, ws, "walkie workspace init", &output, false); err != nil {
		t.Fatalf("pin failure stopped launch: %v", err)
	}
	if !strings.Contains(warnings.String(), "send refused") {
		t.Fatalf("warning missing: %q", warnings.String())
	}
}

// fakeProcesses stands in for the process table: live is a pid that runs since startText,
// unknown one that runs but whose start cannot be read, and every other pid has ended.
func fakeProcesses(t *testing.T, live, unknown int, startText string) {
	t.Helper()
	oldStart, oldAlive := ownership.StartTime, statedir.ProcessAliveFunc
	ownership.StartTime = func(pid int) (string, bool) {
		if pid == live {
			return startText, true
		}
		return "", false
	}
	statedir.ProcessAliveFunc = func(pid int) bool { return pid == live || pid == unknown }
	t.Cleanup(func() { ownership.StartTime, statedir.ProcessAliveFunc = oldStart, oldAlive })
}

func TestWorkspaceStatusForgetsWorkersWhoseProcessIsGone(t *testing.T) {
	dir := t.TempDir()
	ws := savedWorkspace(t, dir, "proj")
	t.Chdir(ws.Root)
	const startText = "Mon Jan 2 15:04:05 2026"
	start, _ := ownership.StartUnix(startText, time.Local)
	fakeProcesses(t, 222, 333, startText)
	ws.Dispatcher, ws.DispatcherSession, ws.DispatcherPID, ws.DispatcherStart = "Codex", 9, 111, start
	ws.Workers = []workspaces.WorkerEntry{
		{Launch: "gone", PID: 111, Start: start},
		{Launch: "live", PID: 222, Start: start},
		{Launch: "no-process"},
		{Launch: "cannot-tell", PID: 333, Start: start},
		{Launch: "has-session", Session: 3, PID: 111, Start: start},
		{Launch: "uncertain-gone", Stage: "uncertain", PID: 111, Start: start},
	}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "workspace", "status"); code != 0 {
		t.Fatalf("status: exit %d (%q %q)", code, out, errOut)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range saved.Workers {
		left = append(left, e.Launch)
	}
	if got, want := strings.Join(left, ","), "live,no-process,cannot-tell,has-session"; got != want {
		t.Fatalf("workers left %s, want %s", got, want)
	}
	if saved.DispatcherSession != 9 || saved.DispatcherPID != 111 {
		t.Fatalf("the dispatcher record changed: %+v", saved)
	}
}

func TestClosingASessionForgetsItsWorkerWhenTheProcessIsGone(t *testing.T) {
	dir := t.TempDir()
	ws := savedWorkspace(t, dir, "proj")
	const startText = "Mon Jan 2 15:04:05 2026"
	start, _ := ownership.StartUnix(startText, time.Local)
	fakeProcesses(t, 222, 333, startText)
	ws.Workers = []workspaces.WorkerEntry{
		{Launch: "managed-gone", Session: 4, Terminal: "%1"},
		{Launch: "managed-live", Session: 5, Terminal: "%2"},
	}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if err := wsops.ForgetSessionEntry(dir, ws.ID, 4, ownership.Record{Pid: 111, Start: start}); err != nil {
		t.Fatal(err)
	}
	if err := wsops.ForgetSessionEntry(dir, ws.ID, 5, ownership.Record{Pid: 222, Start: start}); err != nil {
		t.Fatal(err)
	}
	saved, _ := workspaces.LoadIn(dir, ws.ID)
	if len(saved.Workers) != 1 || saved.Workers[0].Launch != "managed-live" || saved.Workers[0].Session != 0 {
		t.Fatalf("workers %+v, want only the live one kept, with its number cleared", saved.Workers)
	}
}

// A folder joiner's entry holds only its session. Its harness and process live in that
// session's folder, so the status reads them there instead of saying unknown.
func TestWorkspaceStatusReadsAJoinersSession(t *testing.T) {
	dir := t.TempDir()
	const startText = "Mon Jan 2 15:04:05 2026"
	start, _ := ownership.StartUnix(startText, time.Local)
	fakeProcesses(t, 222, 333, startText)
	d := filepath.Join(dir, "sessions", "3")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), fmt.Sprintf(`{"pid":222,"start":%d}`, start)+"\n")
	var out strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, Out: &out}}
	wsops.PrintWorkspace(&c.Env, workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: "/tmp/p", Name: "proj", Kind: "dir",
		Workers: []workspaces.WorkerEntry{
			{Launch: "session-3", Session: 3},
			{Launch: "managed", Session: 3, Harness: "OMP", PID: 111, Start: start},
			{Launch: "session-8", Session: 8},
		}})
	text := out.String()
	joiner := lineWith(text, "worker Codex #3")
	if joiner == "" || !strings.Contains(joiner, "process running") {
		t.Fatalf("joiner line missing or wrong in\n%s", text)
	}
	if managed := lineWith(text, "worker OMP #3"); managed == "" || !strings.Contains(managed, "process gone") {
		t.Fatalf("a managed entry's own values must win, got\n%s", text)
	}
	if gone := lineWith(text, "worker unknown #8"); gone == "" || !strings.Contains(gone, "process unknown") {
		t.Fatalf("a joiner whose folder is gone should stay unknown, got\n%s", text)
	}
}

// A start in the workspace forgets gone workers too, before it checks the dispatcher.
func TestStartForgetsWorkersWhoseProcessIsGone(t *testing.T) {
	dir := t.TempDir()
	ws := savedWorkspace(t, dir, "proj")
	const startText = "Mon Jan 2 15:04:05 2026"
	start, _ := ownership.StartUnix(startText, time.Local)
	fakeProcesses(t, 222, 333, startText)
	ws.Workers = []workspaces.WorkerEntry{{Launch: "gone", PID: 111, Start: start}, {Launch: "live", PID: 222, Start: start}}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	var errOut strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: &errOut}}
	// The dispatcher check after the sweep may fail here; only the sweep is under test.
	_, _ = wsops.ReconcileForStart(&c.Env, context.Background(), ws)
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Workers) != 1 || saved.Workers[0].Launch != "live" {
		t.Fatalf("workers %+v, want only the live one", saved.Workers)
	}
}
