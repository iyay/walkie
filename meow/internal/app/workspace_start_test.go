package app

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/installer"
	"walkie/internal/lifecycle"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// A session a workspace launch started registers through its workspace, so a user message in
// its channel always reaches it. The test drives the real CLI start against a test daemon.
func TestStartRegistersWorkspaceChannelEndToEnd(t *testing.T) {
	const wsID = "ws_ab12cd34ef56ab78"
	rig := func(t *testing.T) (string, string) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		enterTestRepo(t, "shop-api")
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
		if !c.OK {
			t.Fatalf("community %+v", c)
		}
		ann := makeGroup(t, s, "Announcement")
		w := workspaces.Workspace{ID: wsID, Root: "/tmp/p", Name: "shop-api", Kind: "git", Community: c.ID, Announcement: ann, Stage: wsops.StageAnnouncement, Dispatcher: "Claude Code"}
		if err := workspaces.SaveIn(dir, w); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WALKIE_WORKSPACE", wsID)
		return dir, ann
	}
	reaches := func(t *testing.T, dir, chat string, n int) {
		t.Helper()
		got := delivery.Route(delivery.ReadSessions(dir, time.Now()), wire.InMsg{Kind: "message", Chat: chat, ID: "M1", Text: "go"})
		if len(got) != 1 || got[0].N != n {
			t.Fatalf("a user message in %s routed to %+v, want session #%d", chat, got, n)
		}
	}

	t.Run("worker", func(t *testing.T) {
		dir, ann := rig(t)
		t.Setenv("WALKIE_ROLE", "worker")
		// A real worker launch hands the agent its launch token and records it first.
		t.Setenv("WALKIE_LAUNCH", "k1")
		if _, err := workspaces.Update(dir, wsID, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{{Launch: "k1", Stage: "started", Harness: "Claude Code"}}
		}); err != nil {
			t.Fatal(err)
		}
		if n := startSession(t, dir, "work"); n != "1" {
			t.Fatalf("start printed %q", n)
		}
		group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
		if group == "" || group == ann {
			t.Fatalf("worker group %q", group)
		}
		reaches(t, dir, group, 1)
	})

	// A worker started inside the Claude app registers that app as this workspace's Claude
	// app, from its own process tree, so a later phone group can launch there.
	t.Run("worker in a native app", func(t *testing.T) {
		dir, _ := rig(t)
		t.Setenv("WALKIE_ROLE", "worker")
		t.Setenv("WALKIE_LAUNCH", "k1")
		t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-app-1")
		if _, err := workspaces.Update(dir, wsID, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{{Launch: "k1", Stage: "started", Harness: "Claude Code"}}
		}); err != nil {
			t.Fatal(err)
		}
		fakeBundles(t, map[string]string{claudeApp: "com.anthropic.claudefordesktop"})
		underApp(t, claudeApp+"/Contents/MacOS/Claude", "claude")
		if n := startSession(t, dir, "work"); n != "1" {
			t.Fatalf("start printed %q", n)
		}
		reg, err := harnessrt.LoadNativeRegistration(dir, wsID, "Claude Code")
		if err != nil || reg.App.Path != claudeApp || reg.Session != 1 || reg.HarnessID != "claude-app-1" {
			t.Fatalf("registration %+v, %v", reg, err)
		}
	})

	t.Run("dispatcher", func(t *testing.T) {
		dir, ann := rig(t)
		t.Setenv("WALKIE_ROLE", "dispatcher")
		if n := startSession(t, dir, "work"); n != "1" {
			t.Fatalf("start printed %q", n)
		}
		if group := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); group != ann {
			t.Fatalf("dispatcher group %q, want the Announcement %q", group, ann)
		}
		reaches(t, dir, ann, 1)
		// Binding a dispatcher pins nothing: the Announcement is the workspace's, not this session's.
		if strings.TrimSpace(readSessionFile(t, dir, 1, "status-id")) != "" {
			t.Fatal("a dispatcher start pinned a message")
		}
	})
}

// A fresh start in a folder whose workspace is fully made joins it as a worker and makes
// nothing the workspace already has. A half-made record is not joined.
func TestFreshStartJoinsAProvisionedWorkspace(t *testing.T) {
	rig := func(t *testing.T, full bool) (string, workspaces.Workspace, *fakeWA) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		enterTestRepo(t, "shop-api")
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		cwd, _ := os.Getwd()
		w, err := workspaces.For(cwd)
		if err != nil {
			t.Fatal(err)
		}
		w.Dispatcher = "Claude Code"
		if full {
			c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
			w.Community, w.Announcement, w.Stage = c.ID, makeGroup(t, s, "Announcement"), wsops.StageAnnouncement
		}
		if err := workspaces.SaveIn(dir, w); err != nil {
			t.Fatal(err)
		}
		return dir, w, wa
	}
	t.Run("a provisioned workspace is joined", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, "workspace")); got != w.ID {
			t.Fatalf("session workspace %q", got)
		}
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, "role")); got != "worker" {
			t.Fatalf("role %q", got)
		}
		saved, _ := workspaces.LoadIn(dir, w.ID)
		if saved.WorkerIndex("session-1") < 0 || saved.Community != w.Community || saved.Announcement != w.Announcement || saved.DispatcherTerminal != "" {
			t.Fatalf("record %+v", saved)
		}
		if !strings.Contains(errOut, "launch pending") {
			t.Fatalf("the dispatcher launch was not reported: %q", errOut)
		}
	})
	t.Run("a start inside Rex saves the workspace's first Rex space", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		t.Setenv("REX_SESSION", spaceA)
		t.Setenv("REX_BLOCK", "block:mine")
		t.Setenv("REX_SERVER", spaceSock)
		t.Setenv("TERM_PROGRAM", "rex")
		// A Herdr app terminal around the test run would name its own pane first.
		t.Setenv("HC_TERMINAL_ID", "")
		// This test runs below a fake harness, and the Rex pane runs the shell above it, so
		// the pane proves this start's own harness.
		at := lstart(time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC))
		useFakeProcs(t, map[int]fakeProc{
			os.Getpid(): {ppid: 9820001, command: "walkie", start: at},
			9820001:     {ppid: 9820002, command: "claude", start: at},
			9820002:     {ppid: 1, command: "-zsh", start: at},
		})
		old := terminals.RealTermRun
		terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
			if len(argv) > 5 && argv[4] == "block" && argv[5] == "call" {
				return `{"child":{"pid":9820002}}`, nil
			}
			return "", nil
		}
		t.Cleanup(func() { terminals.RealTermRun = old })
		if code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code"); code != 0 {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if dest, err := terminals.LoadRexSpace(dir, w.ID); err != nil || dest.Session != spaceA || dest.Socket != spaceSock {
			t.Fatalf("destination %+v, %v; want %q on %q", dest, err, spaceA, spaceSock)
		}
	})
	t.Run("a repeat start from the same harness session returns its number", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		for i := 0; i < 2; i++ {
			if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Claude Code"); code != 0 || strings.TrimSpace(out) != "1" {
				t.Fatalf("start %d: %d %q %q", i, code, out, errOut)
			}
		}
		if saved, _ := workspaces.LoadIn(dir, w.ID); len(saved.Workers) != 1 {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})
	t.Run("a closed joiner leaves no worker entry", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("close: %d %q %q", code, out, errOut)
		}
		if saved, _ := workspaces.LoadIn(dir, w.ID); len(saved.Workers) != 0 {
			t.Fatalf("workers after close %+v", saved.Workers)
		}
	})
	t.Run("a freed number forgets its worker entries", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) {
			cur.Workers = append(cur.Workers, workspaces.WorkerEntry{Launch: "k1", Session: 1, Terminal: "t1", Stage: "registered"})
		})
		os.Chtimes(filepath.Join(dir, "sessions", "1", "seen"), time.Now().Add(-48*time.Hour), time.Now().Add(-48*time.Hour))
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		saved, _ := workspaces.LoadIn(dir, w.ID)
		if len(saved.Workers) != 1 || saved.Workers[0].Launch != "k1" || saved.Workers[0].Session != 0 || saved.Workers[0].Terminal != "t1" {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})
	t.Run("--workspace on a session already in a workspace says it was ignored", func(t *testing.T) {
		dir, _, _ := rig(t, true)
		runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Claude Code")
		code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--workspace", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" || !strings.Contains(errOut, "--workspace was ignored") {
			t.Fatalf("exit %d %q %q", code, out, errOut)
		}
	})
	t.Run("a broken record is named", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		os.WriteFile(filepath.Join(dir, workspaces.DirName, w.ID+".json"), []byte("{not json"), 0600)
		code, _, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || !strings.Contains(errOut, w.ID) {
			t.Fatalf("exit %d, no warning %q", code, errOut)
		}
		statedir.WriteFile(installer.LayoutPath(dir), installer.LayoutByProject+"\n")
		if code, _, errOut := runTestCLI(t, dir, "start", "--new", "--dispatcher", "Claude Code"); code != 0 || !strings.Contains(errOut, "cannot be read") {
			t.Fatalf("an unreadable record failed the start or went unnamed: %d %q", code, errOut)
		}
		if data, _ := os.ReadFile(filepath.Join(dir, workspaces.DirName, w.ID+".json")); string(data) != "{not json" {
			t.Fatalf("record rewritten: %q", data)
		}
	})
	// A removing workspace takes nobody new, from either door: its folder or a managed launch.
	// The start must fail, not fall back to a legacy session, and leave no session behind.
	t.Run("a workspace being removed refuses a start in its folder", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		if _, err := workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) { cur.Removing = true }); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code == 0 || strings.TrimSpace(out) != "" || !strings.Contains(errOut, "workspace "+w.ID+" is being removed") {
			t.Fatalf("start joined or stayed legacy: exit %d %q %q", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err == nil {
			t.Fatal("a refused start left a session")
		}
		if saved, _ := workspaces.LoadIn(dir, w.ID); len(saved.Workers) != 0 {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})
	t.Run("a workspace being removed refuses a launch that names it", func(t *testing.T) {
		dir, w, _ := rig(t, true)
		if _, err := workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) { cur.Removing = true }); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WALKIE_WORKSPACE", w.ID)
		t.Setenv("WALKIE_ROLE", "worker")
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code == 0 || strings.TrimSpace(out) != "" || !strings.Contains(errOut, "workspace "+w.ID+" is being removed") {
			t.Fatalf("start joined: exit %d %q %q", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err == nil {
			t.Fatal("a refused start left a session")
		}
		if saved, _ := workspaces.LoadIn(dir, w.ID); len(saved.Workers) != 0 {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})
	t.Run("a half-made record stays legacy with a warning", func(t *testing.T) {
		dir, w, _ := rig(t, false)
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, "workspace")); got != "" {
			t.Fatalf("joined a half-made workspace %q", got)
		}
		if !strings.Contains(errOut, w.ID) || !strings.Contains(errOut, "walkie workspace init") || strings.Contains(errOut, "walkie start --workspace") {
			t.Fatalf("no warning: %q", errOut)
		}
	})
}

// The dispatcher is reported in one of four words, each read from the record.
func TestDispatcherWord(t *testing.T) {
	dir := t.TempDir()
	c := newCLI(dir)
	for n, mark := range map[int]string{1: "", 2: "stop"} {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		os.MkdirAll(d, 0700)
		clienv.TouchSeen(d)
		if mark != "" {
			statedir.WriteFile(filepath.Join(d, mark), "\n")
		}
	}
	for _, tc := range []struct {
		w    workspaces.Workspace
		want string
	}{
		{workspaces.Workspace{DispatcherSession: 1}, "running"},
		{workspaces.Workspace{DispatcherSession: 2}, "paused"},
		{workspaces.Workspace{DispatcherTerminal: "term-c"}, "starting"},
		{workspaces.Workspace{DispatcherStage: "uncertain"}, "starting"},
		{workspaces.Workspace{DispatcherStage: "started"}, "starting"},
		{workspaces.Workspace{DispatcherSession: 9}, "missing"},
		{workspaces.Workspace{DispatcherSession: 9, DispatcherTerminal: "term-c", DispatcherStage: "registered"}, "starting"},
		{workspaces.Workspace{DispatcherSession: 9, DispatcherStage: "registered"}, "missing"},
		{workspaces.Workspace{}, "missing"},
		{workspaces.Workspace{Dispatcher: "none"}, "none"},
		{workspaces.Workspace{Dispatcher: "None"}, "missing"},
	} {
		if got := wsops.DispatcherWord(&c.Env, tc.w); got != tc.want {
			t.Fatalf("%+v: %q, want %q", tc.w, got, tc.want)
		}
	}
}

// A fresh start makes its repository's workspace only on a machine set to By project, and only
// when the caller is a named harness, the saved dispatcher has a launch command and tmux is on
// PATH. A guard refusal fails the start; any other refusal only warns.
func TestFreshStartFollowsTheLayout(t *testing.T) {
	// bin is a PATH with git, and tmux when asked, so the machine's own tmux never decides a test.
	bin := func(t *testing.T, tmux bool) string {
		d := t.TempDir()
		if git, err := exec.LookPath("git"); err == nil {
			os.Symlink(git, filepath.Join(d, "git"))
		}
		if tmux {
			os.WriteFile(filepath.Join(d, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0700)
		}
		return d
	}
	type rigged struct {
		dir string
		wa  *fakeWA
		rec *launchRecorder
	}
	rig := func(t *testing.T, layout, dispatcher string, git, tmux bool) rigged {
		_, wa, dir := workspaceCLI(t)
		describeAnnouncement(wa)
		// The fake launch never runs a dispatcher, so a stand-in binds when the worker waits.
		bindDispatcherOnWait(t, dir)
		if git {
			enterTestRepo(t, "shop-api")
		} else {
			t.Chdir(t.TempDir())
		}
		if layout != "" {
			statedir.WriteFile(installer.LayoutPath(dir), layout+"\n")
		}
		if dispatcher != "" {
			statedir.WriteFile(workspaces.DispatcherPath(dir), dispatcher+"\n")
		}
		t.Setenv("PATH", bin(t, tmux))
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		t.Setenv("HERDR_ENV", "")
		// osascript is always on a Mac, so the fake terminal backend does not need it on PATH.
		oldLook := platform.LookProgram
		platform.LookProgram = func(prog string) (string, error) {
			if prog == "osascript" {
				return prog, nil
			}
			return exec.LookPath(prog)
		}
		t.Cleanup(func() { platform.LookProgram = oldLook })
		rec := &launchRecorder{}
		for _, name := range []string{"tmux", "terminal"} {
			old := terminals.Factories[name]
			terminals.Factories[name] = func(terminals.TermRun) terminals.Backend { return rec }
			t.Cleanup(func() { terminals.Factories[name] = old })
		}
		return rigged{dir, wa, rec}
	}
	record := func(t *testing.T, dir string) (workspaces.Workspace, error) {
		cwd, _ := os.Getwd()
		found, _ := workspaces.For(cwd)
		return workspaces.LoadIn(dir, found.ID)
	}
	legacy := func(t *testing.T, r rigged, warning string) {
		t.Helper()
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" || len(r.rec.launched) != 0 {
			t.Fatalf("exit %d %q %q launched %d", code, out, errOut, len(r.rec.launched))
		}
		if warning != "" && !strings.Contains(errOut, warning) {
			t.Fatalf("no %q in %q", warning, errOut)
		}
		if _, err := record(t, r.dir); err == nil {
			t.Fatal("a workspace was made")
		}
	}

	for _, layout := range []string{"", installer.LayoutSimple} {
		t.Run("layout "+brief.OrUnknown(layout)+" never provisions", func(t *testing.T) {
			legacy(t, rig(t, layout, "Claude Code", true, true), "")
		})
		t.Run("layout "+brief.OrUnknown(layout)+" still joins a recorded workspace", func(t *testing.T) {
			r := rig(t, layout, "", true, true)
			if code, _, errOut := runTestCLI(t, r.dir, "workspace", "init", "--dispatcher", "Agent", "--backend", "terminal"); code != 0 {
				t.Fatalf("init: %d %q", code, errOut)
			}
			w, _ := record(t, r.dir)
			if code, _, errOut := runTestCLI(t, r.dir, "start", "--new", "--dispatcher", "Agent"); code != 0 || strings.TrimSpace(readSessionFile(t, r.dir, 1, "workspace")) != w.ID {
				t.Fatalf("not joined: %d %q", code, errOut)
			}
		})
	}
	for _, flag := range []string{"", "--workspace"} {
		t.Run("By project provisions with the saved dispatcher and tmux "+flag, func(t *testing.T) {
			r := rig(t, installer.LayoutByProject, "Codex", true, true)
			args := []string{"start", "--dispatcher", "Codex"}
			if flag != "" {
				args = append(args, flag)
			}
			code, out, errOut := runTestCLI(t, r.dir, args...)
			if code != 0 || strings.TrimSpace(out) != "1" {
				t.Fatalf("start: exit %d %q %q", code, out, errOut)
			}
			w, err := record(t, r.dir)
			if err != nil || w.Stage != wsops.StageAnnouncement || w.Dispatcher != "Codex" || w.Backend != "tmux" || w.DispatcherStage != "started" {
				t.Fatalf("record %+v %v", w, err)
			}
			if len(r.rec.launched) != 1 || r.rec.launched[0].Env["WALKIE_ROLE"] != "dispatcher" || r.rec.launched[0].Env["WALKIE_HARNESS"] != "Codex" {
				t.Fatalf("launched %+v", r.rec.launched)
			}
			if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "workspace")); got != w.ID || w.WorkerIndex("session-1") < 0 {
				t.Fatalf("not joined: %q %+v", got, w.Workers)
			}
		})
	}
	t.Run("By project outside Git makes a workspace named after the folder", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Codex", false, true)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		w, err := record(t, r.dir)
		cwd, _ := os.Getwd()
		if err != nil || w.Kind == "git" || w.Name != workspaces.CleanProject(filepath.Base(cwd)) || w.Stage != wsops.StageAnnouncement {
			t.Fatalf("record %+v %v", w, err)
		}
		if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "workspace")); got != w.ID {
			t.Fatalf("not joined: %q", got)
		}
	})
	// selfBound checks a plain start that made its own session the dispatcher of a new
	// workspace: nothing is asked and nothing is launched.
	selfBound := func(t *testing.T, r rigged, code int, out, errOut string) workspaces.Workspace {
		t.Helper()
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") || len(r.rec.launched) != 0 {
			t.Fatalf("start: exit %d %q %q launched %d", code, out, errOut, len(r.rec.launched))
		}
		w, err := record(t, r.dir)
		if err != nil || w.Dispatcher != "Claude Code" || w.DispatcherSession != 1 || w.Stage != wsops.StageAnnouncement {
			t.Fatalf("record %+v %v", w, err)
		}
		if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "workspace")); got != w.ID {
			t.Fatalf("not joined: %q", got)
		}
		if role := strings.TrimSpace(readSessionFile(t, r.dir, 1, statedir.RoleFile)); role != "dispatcher" {
			t.Fatalf("role %q, want dispatcher", role)
		}
		return w
	}
	t.Run("By project outside Git with no dispatcher flag binds the caller", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Codex", false, true)
		code, out, errOut := runTestCLI(t, r.dir, "start")
		w := selfBound(t, r, code, out, errOut)
		// Outside Git the workspace is still named after the folder.
		cwd, _ := os.Getwd()
		if w.Kind == "git" || w.Name != workspaces.CleanProject(filepath.Base(cwd)) {
			t.Fatalf("record %+v, want a folder workspace", w)
		}
	})
	// fakeHome points HOME and TMPDIR at test folders, so the real ones are never used.
	// The trailing slash on both proves a raw env value still matches the folder.
	fakeHome := func(t *testing.T) (home, tmp string) {
		home, _ = workspaces.CanonicalDir(t.TempDir())
		tmp, _ = workspaces.CanonicalDir(t.TempDir())
		for _, sub := range []string{"Downloads", "Desktop", "proj"} {
			os.MkdirAll(filepath.Join(home, sub), 0700)
		}
		t.Setenv("HOME", home+"/")
		t.Setenv("TMPDIR", tmp+"/")
		return home, tmp
	}
	blocked := map[string]func(t *testing.T, home, tmp string) string{
		"home":            func(_ *testing.T, home, _ string) string { return home },
		"TMPDIR":          func(_ *testing.T, _, tmp string) string { return tmp },
		"/tmp":            func(_ *testing.T, _, _ string) string { return "/tmp" },
		"/private/tmp":    func(_ *testing.T, _, _ string) string { return "/private/tmp" },
		"Downloads":       func(_ *testing.T, home, _ string) string { return filepath.Join(home, "Downloads") },
		"Desktop":         func(_ *testing.T, home, _ string) string { return filepath.Join(home, "Desktop") },
		"home with slash": func(_ *testing.T, home, _ string) string { return home + "/" },
		// A second name for home must not slip past the check.
		"a link to home": func(t *testing.T, home, _ string) string {
			link := filepath.Join(t.TempDir(), "home-link")
			if err := os.Symlink(home, link); err != nil {
				t.Fatal(err)
			}
			return link
		},
	}
	for name, where := range blocked {
		t.Run("By project in the "+name+" folder stays legacy and says why", func(t *testing.T) {
			if _, err := os.Stat("/private/tmp"); name == "/private/tmp" && err != nil {
				t.Skip("no /private/tmp on this machine")
			}
			r := rig(t, installer.LayoutByProject, "Codex", false, true)
			home, tmp := fakeHome(t)
			t.Chdir(where(t, home, tmp))
			cwd, _ := os.Getwd()
			canon, _ := workspaces.CanonicalDir(cwd)
			legacy(t, r, "no workspace in "+canon)
			if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "workspace")); got != "" {
				t.Fatalf("joined workspace %q", got)
			}
		})
		t.Run("By project in the "+name+" folder never asks for a dispatcher", func(t *testing.T) {
			if _, err := os.Stat("/private/tmp"); name == "/private/tmp" && err != nil {
				t.Skip("no /private/tmp on this machine")
			}
			r := rig(t, installer.LayoutByProject, "Codex", false, true)
			home, tmp := fakeHome(t)
			t.Chdir(where(t, home, tmp))
			code, _, errOut := runTestCLI(t, r.dir, "start")
			if code != 0 || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
				t.Fatalf("start: exit %d %q", code, errOut)
			}
			if _, err := record(t, r.dir); err == nil {
				t.Fatal("a workspace was made")
			}
		})
	}
	t.Run("By project in a folder under home makes a workspace", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Codex", false, true)
		home, _ := fakeHome(t)
		t.Chdir(filepath.Join(home, "proj"))
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "no workspace in") {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if w, err := record(t, r.dir); err != nil || w.Name != "proj" || w.Stage != wsops.StageAnnouncement {
			t.Fatalf("record %+v %v", w, err)
		}
	})
	t.Run("By project in a Git repo at the home folder still makes a workspace", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Codex", false, true)
		home, _ := fakeHome(t)
		gitRepo(t, home)
		t.Chdir(home)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "no workspace in") {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if w, err := record(t, r.dir); err != nil || w.Kind != "git" || w.Stage != wsops.StageAnnouncement {
			t.Fatalf("record %+v %v", w, err)
		}
	})
	for _, layout := range []string{"", installer.LayoutSimple} {
		t.Run("layout "+brief.OrUnknown(layout)+" outside Git never provisions", func(t *testing.T) {
			legacy(t, rig(t, layout, "Claude Code", false, true), "")
		})
	}
	t.Run("By project with an Agent caller makes nothing", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		t.Setenv("WALKIE_HARNESS", "Agent")
		legacy(t, r, "stays legacy")
	})
	t.Run("By project with no tmux on PATH makes nothing and says to install it", func(t *testing.T) {
		legacy(t, rig(t, installer.LayoutByProject, "Claude Code", true, false), "install tmux")
	})
	t.Run("By project with a dispatcher that has no launch command makes nothing", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Agent", true, true)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Agent")
		if code != 2 || out != "" || !strings.Contains(errOut, "not a dispatcher walkie can launch") || len(r.rec.launched) != 0 {
			t.Fatalf("exit %d %q %q launched %d", code, out, errOut, len(r.rec.launched))
		}
		if _, err := record(t, r.dir); err == nil {
			t.Fatal("a workspace was made")
		}
	})
	t.Run("By project with no saved dispatcher binds the caller", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "", true, true)
		code, out, errOut := runTestCLI(t, r.dir, "start")
		selfBound(t, r, code, out, errOut)
	})
	t.Run("a refused provisioning starts legacy with the cause", func(t *testing.T) {
		_, _, dir := workspaceCLI(t) // no Announcement described, so provisioning is refused
		enterTestRepo(t, "shop-api")
		statedir.WriteFile(installer.LayoutPath(dir), installer.LayoutByProject+"\n")
		statedir.WriteFile(workspaces.DispatcherPath(dir), "Claude Code\n")
		t.Setenv("PATH", bin(t, true))
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		rec := &launchRecorder{}
		old := terminals.Factories["tmux"]
		terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return rec }
		t.Cleanup(func() { terminals.Factories["tmux"] = old })
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" || !strings.Contains(errOut, "stays legacy") {
			t.Fatalf("exit %d %q %q", code, out, errOut)
		}
		if strings.TrimSpace(readSessionFile(t, dir, 1, "workspace")) != "" {
			t.Fatal("joined a workspace that was refused")
		}
	})
	t.Run("a guard refusal fails the start with the guard's reason", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		r.wa.makeGroup = func() (string, error) { return "", errors.New("rate-overlimit") }
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Claude Code")
		if code == 0 || strings.TrimSpace(out) != "" || strings.Contains(errOut, "stays legacy") {
			t.Fatalf("exit %d %q %q", code, out, errOut)
		}
		if !strings.Contains(errOut, "rate-limited group creation") || !strings.Contains(errOut, "walkie group-create") {
			t.Fatalf("no guard reason: %q", errOut)
		}
	})
	t.Run("a half-made herdr record with no herdr on PATH makes nothing", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		herdr := &launchRecorder{}
		old := terminals.Factories["herdr"]
		terminals.Factories["herdr"] = func(terminals.TermRun) terminals.Backend { return herdr }
		t.Cleanup(func() { terminals.Factories["herdr"] = old })
		cwd, _ := os.Getwd()
		found, _ := workspaces.For(cwd)
		found.Dispatcher, found.Backend = "Claude Code", "herdr"
		if err := workspaces.SaveIn(r.dir, found); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" || !strings.Contains(errOut, "herdr is not on PATH") {
			t.Fatalf("exit %d %q %q", code, out, errOut)
		}
		if w, _ := record(t, r.dir); w.Community != "" || len(herdr.launched) != 0 || r.wa.makeCount != 1 {
			t.Fatalf("made %+v, launched %d, groups %d", w, len(herdr.launched), r.wa.makeCount)
		}
	})
	t.Run("a recorded rex program stands in for PATH", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		herdr := &launchRecorder{}
		old := terminals.Factories["rex"]
		terminals.Factories["rex"] = func(terminals.TermRun) terminals.Backend { return herdr }
		t.Cleanup(func() { terminals.Factories["rex"] = old })
		cwd, _ := os.Getwd()
		found, _ := workspaces.For(cwd)
		found.Dispatcher, found.Backend = "Claude Code", "rex"
		if err := workspaces.SaveIn(r.dir, found); err != nil {
			t.Fatal(err)
		}
		if _, errOut := func() (string, string) {
			_, o, e := runTestCLI(t, r.dir, "start", "--new", "--dispatcher", "Claude Code")
			return o, e
		}(); !strings.Contains(errOut, "rex is not on PATH") {
			t.Fatalf("no record: %q", errOut)
		}
		if err := terminals.SaveRexServer(r.dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
			t.Fatal(err)
		}
		if _, errOut := func() (string, string) {
			_, o, e := runTestCLI(t, r.dir, "start", "--new", "--dispatcher", "Claude Code")
			return o, e
		}(); strings.Contains(errOut, "rex is not on PATH") {
			t.Fatalf("with a record: %q", errOut)
		}
	})
	t.Run("an unreadable layout is named and makes nothing", func(t *testing.T) {
		r := rig(t, "", "Claude Code", true, true)
		if err := os.MkdirAll(installer.LayoutPath(r.dir), 0700); err != nil {
			t.Fatal(err)
		}
		legacy(t, r, "the saved layout cannot be read")
	})
	t.Run("an unreadable layout still joins a provisioned workspace", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		if code, _, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Claude Code"); code != 0 {
			t.Fatalf("first start: %d %q", code, errOut)
		}
		w, err := record(t, r.dir)
		if err != nil || !wsops.Provisioned(w) {
			t.Fatalf("not provisioned: %+v %v", w, err)
		}
		if err := os.Remove(installer.LayoutPath(r.dir)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(installer.LayoutPath(r.dir), 0700); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := runTestCLI(t, r.dir, "start", "--new", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(readSessionFile(t, r.dir, 2, "workspace")) != w.ID {
			t.Fatalf("not joined: %d %q", code, errOut)
		}
	})
	t.Run("a record whose dispatcher already runs needs no backend program", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		cwd, _ := os.Getwd()
		found, _ := workspaces.For(cwd)
		found.Dispatcher, found.Backend, found.DispatcherTerminal = "Claude Code", "herdr", "pane-7"
		if err := workspaces.SaveIn(r.dir, found); err != nil {
			t.Fatal(err)
		}
		_, _, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Claude Code")
		if strings.Contains(errOut, "not on PATH") {
			t.Fatalf("checked a program nothing will launch: %q", errOut)
		}
	})
	t.Run("an unsupported backend keeps its own error", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		cwd, _ := os.Getwd()
		found, _ := workspaces.For(cwd)
		found.Dispatcher, found.Backend = "Claude Code", "kitty"
		if err := workspaces.SaveIn(r.dir, found); err != nil {
			t.Fatal(err)
		}
		_, _, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Claude Code")
		if !strings.Contains(errOut, "no terminal backend kitty") || strings.Contains(errOut, "not on PATH") {
			t.Fatalf("warning %q", errOut)
		}
	})
	t.Run("a half-made record keeps its dispatcher and backend", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		cwd, _ := os.Getwd()
		found, _ := workspaces.For(cwd)
		found.Dispatcher, found.Backend = "Codex", "terminal"
		if err := workspaces.SaveIn(r.dir, found); err != nil {
			t.Fatal(err)
		}
		runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		w, _ := record(t, r.dir)
		if len(r.rec.launched) != 1 || r.rec.launched[0].Env["WALKIE_HARNESS"] != "Codex" || w.Backend != "terminal" {
			t.Fatalf("launched %+v backend %q", r.rec.launched, w.Backend)
		}
	})
	t.Run("workspace init --backend still wins on By project", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		if code, _, errOut := runTestCLI(t, r.dir, "workspace", "init", "--dispatcher", "Agent", "--backend", "terminal"); code != 0 {
			t.Fatalf("init: %d %q", code, errOut)
		}
		if w, _ := record(t, r.dir); w.Backend != "terminal" {
			t.Fatalf("backend %q", w.Backend)
		}
	})
	t.Run("an owned session warns with --new", func(t *testing.T) {
		r := rig(t, installer.LayoutByProject, "Claude Code", true, true)
		runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Claude Code")
		_, _, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--workspace", "--dispatcher", "Claude Code")
		if !strings.Contains(errOut, "run walkie start --new") || strings.Contains(errOut, "--workspace --new") {
			t.Fatalf("warning %q", errOut)
		}
	})
}

// A managed agent that runs walkie start again is still the same session: it gets its number
// back and no second group, while a session bound to another workspace is never handed over.
func TestManagedRepeatStartKeepsItsNumber(t *testing.T) {
	const wsID = "ws_ab12cd34ef56ab78"
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
	ann := makeGroup(t, s, "Announcement")
	w := workspaces.Workspace{ID: wsID, Root: "/tmp/p", Name: "shop-api", Kind: "git", Community: c.ID, Announcement: ann, Stage: wsops.StageAnnouncement, Dispatcher: "Claude Code",
		Workers: []workspaces.WorkerEntry{{Launch: "k1", Stage: "started"}}}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WALKIE_WORKSPACE", wsID)
	t.Setenv("WALKIE_ROLE", "worker")
	t.Setenv("WALKIE_LAUNCH", "k1")
	for i := 0; i < 2; i++ {
		if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start %d: %d %q %q", i, code, out, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "2")); err == nil {
		t.Fatal("a repeat start made a second session")
	}
	if saved, _ := workspaces.LoadIn(dir, wsID); len(saved.Workers) != 1 || saved.Workers[0].Session != 1 {
		t.Fatalf("workers %+v", saved.Workers)
	}
}

// A managed worker whose harness id matches the dispatcher's session is a different agent, so
// it registers its own session instead of taking the dispatcher's number.
func TestManagedWorkerNeverTakesTheDispatchersNumber(t *testing.T) {
	const wsID = "ws_ab12cd34ef56ab78"
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
	ann := makeGroup(t, s, "Announcement")
	w := workspaces.Workspace{ID: wsID, Root: "/tmp/p", Name: "shop-api", Kind: "git", Community: c.ID, Announcement: ann, Stage: wsops.StageAnnouncement, Dispatcher: "Claude Code",
		Workers: []workspaces.WorkerEntry{{Launch: "k1", Stage: "started"}}}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WALKIE_WORKSPACE", wsID)
	t.Setenv("WALKIE_ROLE", "dispatcher")
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("dispatcher start: %d %q %q", code, out, errOut)
	}
	t.Setenv("WALKIE_ROLE", "worker")
	t.Setenv("WALKIE_LAUNCH", "k1")
	for i := 0; i < 2; i++ {
		if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "2" {
			t.Fatalf("worker start %d: %d %q %q", i, code, out, errOut)
		}
	}
	// A second worker of the same workspace is a separate agent with its own session.
	workspaces.Update(dir, wsID, func(w *workspaces.Workspace) {
		w.Workers = append(slices.Clone(w.Workers), workspaces.WorkerEntry{Launch: "k2", Stage: "started"})
	})
	t.Setenv("WALKIE_LAUNCH", "k2")
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "3" {
		t.Fatalf("second worker start: %d %q %q", code, out, errOut)
	}
	// Back as the dispatcher, the same harness id finds the dispatcher's own session.
	t.Setenv("WALKIE_ROLE", "dispatcher")
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("dispatcher repeat start: %d %q %q", code, out, errOut)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "sessions")); len(entries) != 3 {
		t.Fatalf("sessions: %d, want 3", len(entries))
	}
}

// A managed worker keeps its session after the workspace record dropped its entry, as a prune
// does when its tab moves to another window: it is still the same agent.
func TestManagedWorkerKeepsItsSessionAfterAPrune(t *testing.T) {
	const wsID = "ws_ab12cd34ef56ab78"
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
	ann := makeGroup(t, s, "Announcement")
	if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: wsID, Root: "/tmp/p", Name: "shop-api", Kind: "git", Community: c.ID, Announcement: ann,
		Stage: wsops.StageAnnouncement, Dispatcher: "Claude Code", Workers: []workspaces.WorkerEntry{{Launch: "k1", Stage: "started"}}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WALKIE_WORKSPACE", wsID)
	t.Setenv("WALKIE_ROLE", "worker")
	t.Setenv("WALKIE_LAUNCH", "k1")
	runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1")
	// A session an older build started has no launch file; the record still names it.
	os.Remove(filepath.Join(dir, "sessions", "1", workspaces.LaunchFile))
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("start after an upgrade: %d %q %q", code, out, errOut)
	}
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", workspaces.LaunchFile), "k1\n")
	workspaces.Update(dir, wsID, func(w *workspaces.Workspace) { w.Workers = nil })
	for i := 0; i < 2; i++ {
		if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start %d after a prune: %d %q %q", i, code, out, errOut)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "sessions")); len(entries) != 1 {
		t.Fatalf("sessions: %d, want 1", len(entries))
	}
}

func TestReadyStartBringsUpTheDispatcher(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	cwd, _ := os.Getwd()
	w, err := workspaces.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	w.Dispatcher = "Claude Code"
	w.Backend = "terminal"
	c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
	w.Community, w.Announcement, w.Stage = c.ID, makeGroup(t, s, "Announcement"), wsops.StageAnnouncement
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}

	old := terminals.RealTermRun
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
		return "", errors.New("no real terminal in tests")
	}
	t.Cleanup(func() { terminals.RealTermRun = old })

	code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
	if code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("start: exit %d %q %q", code, out, errOut)
	}
	// Only a start that reaches the launch path prints this line; a workspace with no live
	// dispatcher must always get there, whatever the backend then answers.
	if !strings.Contains(errOut, "launch pending") {
		t.Fatalf("the dispatcher launch was not attempted: %q", errOut)
	}
}

func TestReadyStartLaunchesAfterTheDispatcherReconcile(t *testing.T) {
	rig := func(t *testing.T) (string, workspaces.Workspace) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		// The fake launch never runs a dispatcher, so a stand-in binds when the worker waits.
		bindDispatcherOnWait(t, dir)
		enterTestRepo(t, "shop-api")
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		cwd, _ := os.Getwd()
		w, err := workspaces.For(cwd)
		if err != nil {
			t.Fatal(err)
		}
		w.Dispatcher = "Claude Code"
		c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
		w.Community, w.Announcement, w.Stage = c.ID, makeGroup(t, s, "Announcement"), wsops.StageAnnouncement
		// A stale terminal the reconcile is about to clear.
		w.DispatcherTerminal, w.DispatcherStage = "%1", "started"
		if err := workspaces.SaveIn(dir, w); err != nil {
			t.Fatal(err)
		}
		return dir, w
	}
	old := wsops.StartDispatcher
	t.Cleanup(func() { wsops.StartDispatcher = old })

	t.Run("a cleared dispatcher is launched", func(t *testing.T) {
		dir, w := rig(t)
		wsops.StartDispatcher = func(c *clienv.Env, _ context.Context, cur workspaces.Workspace) (workspaces.Workspace, error) {
			return workspaces.Update(c.Dir, cur.ID, func(got *workspaces.Workspace) {
				got.DispatcherTerminal, got.DispatcherStage = "", ""
			})
		}
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if !strings.Contains(errOut, "launch pending") {
			t.Fatalf("a cleared dispatcher was not launched: %q", errOut)
		}
		if saved, _ := workspaces.LoadIn(dir, w.ID); saved.DispatcherTerminal != "" {
			t.Fatalf("record %+v", saved)
		}
	})
	t.Run("a kept dispatcher is not launched", func(t *testing.T) {
		dir, w := rig(t)
		wsops.StartDispatcher = func(_ *clienv.Env, _ context.Context, cur workspaces.Workspace) (workspaces.Workspace, error) {
			return cur, nil
		}
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if strings.Contains(errOut, "launch pending") {
			t.Fatalf("a live dispatcher was launched again: %q", errOut)
		}
		if saved, _ := workspaces.LoadIn(dir, w.ID); saved.DispatcherTerminal != "%1" {
			t.Fatalf("record %+v", saved)
		}
	})
	t.Run("a live bound dispatcher with no terminal is not launched", func(t *testing.T) {
		dir, w := rig(t)
		at := time.Unix(1000, 0)
		// Session 7 is the dispatcher; its harness runs on in a pane walkie has no record of.
		d := statedir.SessionDir(dir, 7)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9800701,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
		useFakeProcs(t, map[int]fakeProc{9800701: {ppid: 1, command: "claude", start: lstart(at)}})
		wsops.StartDispatcher = func(c *clienv.Env, _ context.Context, cur workspaces.Workspace) (workspaces.Workspace, error) {
			return workspaces.Update(c.Dir, cur.ID, func(got *workspaces.Workspace) {
				got.DispatcherTerminal, got.DispatcherStage, got.DispatcherSession = "", "registered", 7
			})
		}
		code, out, errOut := runTestCLI(t, dir, "start", "--dispatcher", "Claude Code")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if strings.Contains(errOut, "launch pending") {
			t.Fatalf("a live dispatcher was launched again: %q", errOut)
		}
		if saved, _ := workspaces.LoadIn(dir, w.ID); saved.DispatcherSession != 7 {
			t.Fatalf("record %+v", saved)
		}
	})
}

func TestRepeatStartEnsuresTheDispatcher(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	cwd, _ := os.Getwd()
	w, err := workspaces.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	w.Dispatcher = "Claude Code"
	c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
	w.Community, w.Announcement, w.Stage = c.ID, makeGroup(t, s, "Announcement"), wsops.StageAnnouncement
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Claude Code"); code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("first start: exit %d %q %q", code, out, errOut)
	}
	// A stale dispatcher record the repeat start must reconcile and replace.
	if _, err := workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherStage, cur.DispatcherTerminal = "started", "%1"
	}); err != nil {
		t.Fatal(err)
	}
	old := wsops.StartDispatcher
	wsops.StartDispatcher = func(c *clienv.Env, _ context.Context, cur workspaces.Workspace) (workspaces.Workspace, error) {
		return workspaces.Update(c.Dir, cur.ID, func(got *workspaces.Workspace) {
			got.DispatcherTerminal, got.DispatcherStage = "", ""
		})
	}
	t.Cleanup(func() { wsops.StartDispatcher = old })

	code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Claude Code")
	if code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("repeat start: exit %d %q %q", code, out, errOut)
	}
	if !strings.Contains(errOut, "launch pending") {
		t.Fatalf("a repeat start launched no dispatcher: %q", errOut)
	}
}

func TestDispatcherStartShowsPinWarning(t *testing.T) {
	_, wa, dir, ws := fixRig(t, "dispatcher", true)
	wa.sendErr = errors.New("send refused")
	c := newCLI(dir)
	var warnings, output strings.Builder
	c.Err = &warnings
	c.Out = &output
	if err := lifecycle.JoinAnnouncement(&c.Env, 1, filepath.Join(dir, "sessions", "1"), ws.ID); err != nil {
		t.Fatalf("pin failure stopped binding: %v", err)
	}
	if !strings.Contains(warnings.String(), "Announcement") || !strings.Contains(warnings.String(), "send refused") {
		t.Fatalf("warning missing: %q", warnings.String())
	}
	if output.Len() != 0 {
		t.Fatalf("pin warning changed stdout: %q", output.String())
	}
}

// A dispatcher takes the Announcement instead of making a group, so it skips the step that saves
// a new group's start folder. It saves its own, or walkie resume all could never bring it back.
func TestDispatcherJoinSavesTheStartFolder(t *testing.T) {
	_, _, dir, ws := fixRig(t, "dispatcher", true)
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir, "sessions", "1")
	os.Remove(filepath.Join(d, "start-dir"))
	c := newCLI(dir)
	c.Err, c.Out = io.Discard, io.Discard
	if err := lifecycle.JoinAnnouncement(&c.Env, 1, d, ws.ID); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(statedir.SessionFile(d, "start-dir")); got != here {
		t.Fatalf("start-dir %q, want %q", got, here)
	}
}
