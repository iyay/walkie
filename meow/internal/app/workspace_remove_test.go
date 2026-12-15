package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/watching"
	"walkie/internal/wire"

	"walkie/internal/chatgroups"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// wholeStateSnapshot reads every regular file under the state folder, so a test can compare the
// folder before and after a command byte for byte.
func wholeStateSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			snap[rel+"/"] = ""
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snap[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// sameSnapshot fails with the names that differ, not the whole folder.
func sameSnapshot(t *testing.T, before, after map[string]string) {
	t.Helper()
	if changed := stateChanges(before, after); len(changed) > 0 {
		t.Fatalf("the state folder changed: %v", changed)
	}
}

// bindSession makes session n's folder with a workspace file naming id.
func bindSession(t *testing.T, dir string, n, id string) {
	t.Helper()
	d := filepath.Join(dir, "sessions", n)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteFile(filepath.Join(d, workspaces.File), id+"\n"); err != nil {
		t.Fatal(err)
	}
}

// removeFixture saves a workspace for the test's current folder with a community, an
// Announcement and two groups, and binds two sessions to it plus one to another workspace.
func removeFixture(t *testing.T, dir string) workspaces.Workspace {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	ws, err := workspaces.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	ws.Community = "120363000000000001@g.us"
	ws.Announcement = "120363000000000002@g.us"
	ws.Groups = []string{"120363000000000003@g.us", "120363000000000004@g.us"}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	bindSession(t, dir, "1", ws.ID)
	bindSession(t, dir, "2", ws.ID)
	bindSession(t, dir, "3", "ws_ffff0000eeee1111")
	// Session 1 has a live watcher: this test process holds the lease.
	c := &cli{Env: clienv.Env{Dir: dir}}
	if err := watching.WriteLease(&c.Env, 1); err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestWorkspaceRemoveListing(t *testing.T) {
	t.Run("this folder's workspace is listed with every bound session and its state", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		ws := removeFixture(t, dir)
		before := wholeStateSnapshot(t, dir)

		code, out, errOut := runTestCLI(t, dir, "workspace", "remove")
		if code != 0 {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		for _, want := range []string{
			"workspace " + ws.ID, "shop-api",
			"community 120363000000000001@g.us",
			"announcement 120363000000000002@g.us",
			"group 120363000000000003@g.us", "group 120363000000000004@g.us",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("listing does not hold %q:\n%s", want, out)
			}
		}
		// Session 1 has a live watcher, but only work on screen counts, and neither has a pane.
		for _, n := range []string{"1", "2"} {
			if got := lineWith(out, "session #"+n+":"); !strings.Contains(got, "idle: no pane record") {
				t.Fatalf("session %s has no pane record, got %q", n, got)
			}
		}
		if got := strings.Count(out, "session #"); got != 2 || strings.Contains(out, "session #3:") {
			t.Fatalf("session 3 is bound to another workspace:\n%s", out)
		}
		sameSnapshot(t, before, wholeStateSnapshot(t, dir))
	})

	t.Run("a session at work is listed as working with the reason", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		removeFixture(t, dir)
		fakePaneWork(t, map[string]bool{"2": true})
		code, out, errOut := runTestCLI(t, dir, "workspace", "remove")
		if code != 0 || !strings.Contains(lineWith(out, "session #2:"), "working: a turn is at work") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
	})

	t.Run("--workspace names a workspace from any folder", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		ws := removeFixture(t, dir)
		before := wholeStateSnapshot(t, dir)
		enterTestRepo(t, "other-project")

		code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--workspace", ws.ID)
		if code != 0 {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		if !strings.Contains(out, "workspace "+ws.ID) || !strings.Contains(out, "session #2:") {
			t.Fatalf("listing:\n%s", out)
		}
		sameSnapshot(t, before, wholeStateSnapshot(t, dir))
	})

	t.Run("a record that cannot be read is reported and nothing changes", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		ws := removeFixture(t, dir)
		path := filepath.Join(dir, workspaces.DirName, ws.ID+".json")
		if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
		before := wholeStateSnapshot(t, dir)
		for _, args := range [][]string{
			{"workspace", "remove"},
			{"workspace", "remove", "--workspace", ws.ID},
		} {
			code, out, errOut := runTestCLI(t, dir, args...)
			if code == 0 || !strings.Contains(errOut, "unreadable") || strings.Contains(out, "session #") {
				t.Fatalf("%v: exit %d (%q %q)", args, code, out, errOut)
			}
		}
		sameSnapshot(t, before, wholeStateSnapshot(t, dir))
	})

	t.Run("a folder with no workspace is reported", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		before := wholeStateSnapshot(t, dir)
		code, out, errOut := runTestCLI(t, dir, "workspace", "remove")
		if code == 0 || !strings.Contains(errOut, "no workspace record") || out != "" {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		sameSnapshot(t, before, wholeStateSnapshot(t, dir))
	})

	t.Run("an unknown id is reported", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		removeFixture(t, dir)
		before := wholeStateSnapshot(t, dir)
		for _, id := range []string{"ws_ffffffffffffffff", "../etc"} {
			code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--workspace", id)
			if code == 0 || !strings.Contains(errOut, id) || out != "" {
				t.Fatalf("id %q: exit %d (%q %q)", id, code, out, errOut)
			}
		}
		sameSnapshot(t, before, wholeStateSnapshot(t, dir))
	})

	t.Run("a bad flag is a usage error", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		for _, args := range [][]string{
			{"workspace", "remove", "--bogus"},
			{"workspace", "remove", "--workspace"},
		} {
			if code, _, errOut := runTestCLI(t, dir, args...); code != 2 || !strings.Contains(errOut, "walkie workspace remove") {
				t.Fatalf("%v: exit %d (%q)", args, code, errOut)
			}
		}
	})
}

// ownedSession binds session n to the workspace with an OMP harness record. The owner pid is
// in procs only when the test wants the owner to look alive.
func ownedSession(t *testing.T, dir, n, id, harnessID string, pid int) {
	t.Helper()
	bindSession(t, dir, n, id)
	d := filepath.Join(dir, "sessions", n)
	for name, body := range map[string]string{
		"harness":    "OMP\n",
		"harness-id": harnessID + "\n",
		"owner":      `{"pid":` + strconv.Itoa(pid) + `,"start":1000}` + "\n",
	} {
		if err := statedir.WriteFile(filepath.Join(d, name), body); err != nil {
			t.Fatal(err)
		}
	}
	clienv.TouchSeen(d)
}

// removeGuardFixture saves this folder's workspace with no bound session yet.
func removeGuardFixture(t *testing.T, dir string) workspaces.Workspace {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	ws, err := workspaces.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	ws.Community = "120363000000000001@g.us"
	ws.Announcement = "120363000000000002@g.us"
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	return ws
}

// fakePaneWork makes the pane read answer from work, keyed by session number. A session not
// in work is idle.
func fakePaneWork(t *testing.T, work map[string]bool) {
	t.Helper()
	old := terminals.PaneWorkOf
	terminals.PaneWorkOf = func(_ context.Context, d string) (bool, string) {
		if work[filepath.Base(d)] {
			return true, "a turn is at work"
		}
		return false, "no sign of work on screen"
	}
	t.Cleanup(func() { terminals.PaneWorkOf = old })
}

func TestWorkspaceRemoveGuard(t *testing.T) {
	alive := map[int]fakeProc{9800902: {ppid: 1, command: "omp", start: lstart(time.Unix(1000, 0))}}

	t.Run("a session at work refuses and nothing changes", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		useFakeProcs(t, alive)
		ws := removeGuardFixture(t, dir)
		ownedSession(t, dir, "4", ws.ID, "other-4", 9800902)
		fakePaneWork(t, map[string]bool{"4": true})
		before := wholeStateSnapshot(t, dir)

		code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--yes")
		line := lineWith(errOut, "session #4 is working")
		if code == 0 || !strings.Contains(line, "a turn is at work") || !strings.Contains(errOut, "nothing removed") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		sameSnapshot(t, before, wholeStateSnapshot(t, dir))
	})

	// Each case binds one idle session that used to stop the removal. Now only work on screen
	// refuses, so none of them does.
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir, id string)
	}{
		{"a live watcher", func(t *testing.T, dir, id string) {
			ownedSession(t, dir, "4", id, "other-4", 9800901)
			if err := watching.WriteLease(&clienv.Env{Dir: dir}, 4); err != nil {
				t.Fatal(err)
			}
		}},
		{"a live owner", func(t *testing.T, dir, id string) {
			ownedSession(t, dir, "4", id, "other-4", 9800902)
		}},
		{"an owner walkie cannot check", func(t *testing.T, dir, id string) {
			bindSession(t, dir, "4", id)
		}},
	} {
		t.Run(tc.name+" on an idle screen does not refuse", func(t *testing.T) {
			enterTestRepo(t, "shop-api")
			_, _, dir := workspaceCLI(t)
			useFakeProcs(t, alive)
			ws := removeGuardFixture(t, dir)
			tc.setup(t, dir, ws.ID)
			// The removal runs past the guard here; only the guard is under test.
			code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--yes")
			if strings.Contains(errOut, "is working") || strings.Contains(errOut, "another session still works") {
				t.Fatalf("exit %d (%q %q)", code, out, errOut)
			}
		})
	}

	// The real pane read: a pane it cannot prove, or no pane at all, is never work.
	t.Run("the pane read on an owned pane reads work, a failed capture and an unread harness", func(t *testing.T) {
		dir := t.TempDir()
		at := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
		useFakeProcs(t, map[int]fakeProc{
			9800002: {ppid: 9800003, command: "claude", start: lstart(at)},
			9800003: {ppid: 1, command: "-zsh", start: lstart(at)},
		})
		owner := `{"pid":9800002,"start":` + strconv.FormatInt(at.Unix(), 10) + "}\n"
		capture, captureErr := "", error(nil)
		old := terminals.RealTermRun
		terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
			if len(argv) > 2 && argv[1] == "-u" && argv[2] == "display-message" {
				return "9800003\n", nil
			}
			return capture, captureErr
		}
		t.Cleanup(func() { terminals.RealTermRun = old })
		read := func(harness string) (bool, string) {
			d := filepath.Join(dir, "sessions", "7")
			for name, data := range map[string]string{
				"harness": harness + "\n", "owner": owner, "harness-pid": owner,
				"pane": `{"backend":"tmux","pane":"%5"}` + "\n",
			} {
				if err := statedir.WriteFile(filepath.Join(d, name), data); err != nil {
					t.Fatal(err)
				}
			}
			return terminals.PaneWorkOf(context.Background(), d)
		}
		if err := os.MkdirAll(filepath.Join(dir, "sessions", "7"), 0700); err != nil {
			t.Fatal(err)
		}
		capture = claudeScreen([]string{"✽ Pondering… (4s · ↓ 10 tokens)"}, "❯ "+reset)
		if work, why := read("Claude Code"); !work || why != "a turn is at work" {
			t.Fatalf("a spinner on an owned pane: got %v %q", work, why)
		}
		if work, why := read("Codex"); work || why != "walkie does not read Codex screens" {
			t.Fatalf("a Codex pane: got %v %q", work, why)
		}
		capture, captureErr = "", errors.New("no server running")
		if work, why := read("Claude Code"); work || !strings.HasPrefix(why, "the screen could not be read") {
			t.Fatalf("a failed capture: got %v %q", work, why)
		}
	})

	t.Run("the pane read finds no work without a proven pane", func(t *testing.T) {
		dir := t.TempDir()
		useFakeProcs(t, nil)
		bindSession(t, dir, "5", "ws_0000000000000005")
		bindSession(t, dir, "6", "ws_0000000000000006")
		pane := `{"backend":"tmux","pane":"%1","socket":"/nowhere"}`
		if err := statedir.WriteFile(filepath.Join(dir, "sessions", "6", "pane"), pane+"\n"); err != nil {
			t.Fatal(err)
		}
		for n, want := range map[string]string{"5": "no pane record", "6": "the pane no longer runs the session's agent"} {
			work, why := terminals.PaneWorkOf(context.Background(), filepath.Join(dir, "sessions", n))
			if work || why != want {
				t.Fatalf("session %s: got %v %q, want idle %q", n, work, why, want)
			}
		}
	})

	t.Run("a paused session with a stopped owner and no watcher does not refuse", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		useFakeProcs(t, nil)
		ws := removeGuardFixture(t, dir)
		ownedSession(t, dir, "4", ws.ID, "other-4", 9800903)
		if err := statedir.WriteFile(filepath.Join(dir, "sessions", "4", "stop"), ""); err != nil {
			t.Fatal(err)
		}
		// The removal runs past the guard here; only the guard is under test.
		code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--yes")
		if strings.Contains(errOut, "is working") || strings.Contains(errOut, "another session still works") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
	})

	t.Run("the caller's own live session does not refuse", func(t *testing.T) {
		enterTestRepo(t, "shop-api")
		_, _, dir := workspaceCLI(t)
		useFakeProcs(t, nil)
		t.Setenv("WALKIE_HARNESS", "OMP")
		t.Setenv("PI_SESSION_ID", "mine-4")
		ws := removeGuardFixture(t, dir)
		ownedSession(t, dir, "4", ws.ID, "mine-4", 9800902)
		// Even at work, the caller's own session is skipped: it runs this command.
		fakePaneWork(t, map[string]bool{"4": true})
		if err := watching.WriteLease(&clienv.Env{Dir: dir}, 4); err != nil {
			t.Fatal(err)
		}
		// The removal runs past the guard here; only the guard is under test.
		code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--yes")
		if strings.Contains(errOut, "is working") || strings.Contains(errOut, "another session still works") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
	})
}

// removalRig is a workspace with a real community, Announcement and groups in the fake
// WhatsApp. Session 2 is another idle session and session 3 is the caller's own, both bound.
type removalRig struct {
	wa                *fakeWA
	dir               string
	ws                workspaces.Workspace
	ann, other, owned string
	srv               *server
}

func newRemovalRig(t *testing.T, withSessions bool) removalRig {
	t.Helper()
	enterTestRepo(t, "shop-api")
	s, wa, dir := workspaceCLI(t)
	useFakeProcs(t, nil)
	t.Setenv("WALKIE_HARNESS", "OMP")
	t.Setenv("PI_SESSION_ID", "mine-3")
	community := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Claude"})
	if !community.OK {
		t.Fatalf("community %+v", community)
	}
	// Provisioning keeps the Announcement only in the record, never in state/groups.
	rig := removalRig{wa: wa, dir: dir, ann: "120363000000000777@g.us", srv: s}
	ws := removeGuardFixture(t, dir)
	ws.Community, ws.Announcement = community.ID, rig.ann
	// The account is in the Announcement, and WhatsApp names it the community's default group.
	wa.joined[rig.ann] = "Announcement"
	wa.facts[rig.ann] = wsops.GroupFacts{Name: "Announcement", Parent: community.ID, Default: true}
	if withSessions {
		rig.other, rig.owned = makeGroup(t, s, "#2"), makeGroup(t, s, "#3")
		ws.Groups = []string{rig.other, rig.owned}
		for n, g := range map[string]string{"2": rig.other, "3": rig.owned} {
			ownedSession(t, dir, n, ws.ID, map[string]string{"2": "other-2", "3": "mine-3"}[n], 9800910)
			if err := statedir.WriteFile(filepath.Join(dir, "sessions", n, "group"), g+"\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	rig.ws = ws
	return rig
}

// recordFiles lists the record and its lock files that are still on disk.
func (r removalRig) recordFiles(t *testing.T) []string {
	t.Helper()
	path, err := workspaces.PathIn(r.dir, r.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, p := range []string{path, path + ".lock", path + ".launch.lock"} {
		if _, err := os.Stat(p); err == nil {
			left = append(left, filepath.Base(p))
		}
	}
	return left
}

func (r removalRig) sessionGone(n string) bool {
	_, err := os.Stat(filepath.Join(r.dir, "sessions", n))
	return os.IsNotExist(err)
}

func TestWorkspaceRemoveRemoves(t *testing.T) {
	t.Run("other sessions, then the Announcement, then the caller's session, then the record", func(t *testing.T) {
		rig := newRemovalRig(t, true)
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code != 0 {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		if want := []string{rig.other, rig.ann, rig.owned}; !slices.Equal(rig.wa.left, want) {
			t.Fatalf("left %v, want %v", rig.wa.left, want)
		}
		if !rig.sessionGone("2") || !rig.sessionGone("3") {
			t.Fatal("a bound session stayed")
		}
		if left := rig.recordFiles(t); len(left) != 0 {
			t.Fatalf("the record or its locks stayed: %v", left)
		}
	})

	t.Run("an idle session with a live watcher is closed", func(t *testing.T) {
		rig := newRemovalRig(t, true)
		if err := watching.WriteLease(&clienv.Env{Dir: rig.dir}, 2); err != nil {
			t.Fatal(err)
		}
		pidFile := filepath.Join(rig.dir, "sessions", "2", "watch.pid")
		if err := os.WriteFile(pidFile, []byte("9800777"), 0600); err != nil {
			t.Fatal(err)
		}
		old := platform.PIDKillerFor
		platform.PIDKillerFor = func() platform.PIDKiller {
			return platform.PIDKiller{
				Command: func(int) string { return "walkie watch 2" },
				Kill:    func(int) error { return nil },
			}
		}
		t.Cleanup(func() { platform.PIDKillerFor = old })
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code != 0 || !rig.sessionGone("2") || !strings.Contains(out, "session #2: watcher 9800777 stopped") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
	})

	t.Run("a session that starts work after its watcher stops ends the run and keeps the mark", func(t *testing.T) {
		rig := newRemovalRig(t, true)
		// Session 1 is idle and closes first; it must stay closed when session 2 stops the run.
		bindSession(t, rig.dir, "1", rig.ws.ID)
		// Session 2 is idle until its watcher is stopped, then a turn shows on its screen.
		old := terminals.PaneWorkOf
		t.Cleanup(func() { terminals.PaneWorkOf = old })
		terminals.PaneWorkOf = func(_ context.Context, d string) (bool, string) {
			if _, err := os.Stat(filepath.Join(d, "stop")); err == nil && filepath.Base(d) == "2" {
				return true, "a turn is at work"
			}
			return false, "no sign of work on screen"
		}
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code == 0 || !strings.Contains(errOut, "session #2 started work; resume its watcher from that agent, then run this again") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		if !rig.sessionGone("1") {
			t.Fatal("session 1 closed before the stop and must stay closed")
		}
		if len(rig.wa.left) != 0 || rig.sessionGone("2") || rig.sessionGone("3") {
			t.Fatalf("left %v; a later session or group went", rig.wa.left)
		}
		if _, err := os.Stat(filepath.Join(rig.dir, "sessions", "2", "stop")); err != nil {
			t.Fatalf("session 2's watcher was not stopped: %v", err)
		}
		ws, err := workspaces.LoadIn(rig.dir, rig.ws.ID)
		if err != nil || !ws.Removing {
			t.Fatalf("the record lost its mark: %+v %v", ws, err)
		}
	})

	t.Run("a session that will not close stops the run before the Announcement", func(t *testing.T) {
		rig := newRemovalRig(t, true)
		rig.wa.leaveErrFor = map[string]bool{rig.other: true}
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code == 0 || len(rig.wa.left) != 0 || rig.sessionGone("2") || rig.sessionGone("3") {
			t.Fatalf("exit %d left %v (%q %q)", code, rig.wa.left, out, errOut)
		}
		ws, err := workspaces.LoadIn(rig.dir, rig.ws.ID)
		if err != nil || !ws.Removing {
			t.Fatalf("the record lost its mark: %+v %v", ws, err)
		}
	})

	t.Run("a refused Announcement leave keeps the record and its mark and names the phone step", func(t *testing.T) {
		rig := newRemovalRig(t, false)
		rig.wa.leaveErr = true
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code == 0 || !strings.Contains(errOut, "deactivate the community on the phone") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		ws, err := workspaces.LoadIn(rig.dir, rig.ws.ID)
		if err != nil || !ws.Removing {
			t.Fatalf("the record lost its mark: %+v %v", ws, err)
		}
	})

	t.Run("a retry after a failed step finishes and ends no session twice", func(t *testing.T) {
		rig := newRemovalRig(t, true)
		rig.wa.leaveErrFor = map[string]bool{rig.ann: true}
		if code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes"); code == 0 || !rig.sessionGone("2") || rig.sessionGone("3") {
			t.Fatalf("first run: exit %d left %v (%q %q)", code, rig.wa.left, out, errOut)
		}
		rig.wa.leaveErrFor = nil
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code != 0 {
			t.Fatalf("retry: exit %d (%q %q)", code, out, errOut)
		}
		if want := []string{rig.other, rig.ann, rig.owned}; !slices.Equal(rig.wa.left, want) {
			t.Fatalf("left %v, want %v", rig.wa.left, want)
		}
		if left := rig.recordFiles(t); len(left) != 0 {
			t.Fatalf("the record or its locks stayed: %v", left)
		}
	})

	t.Run("a record that cannot be removed is reported and stays", func(t *testing.T) {
		rig := newRemovalRig(t, false)
		rig.ws.Removing, rig.ws.Announcement = true, ""
		if err := workspaces.SaveIn(rig.dir, rig.ws); err != nil {
			t.Fatal(err)
		}
		folder := filepath.Join(rig.dir, workspaces.DirName)
		if err := os.Chmod(folder, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(folder, 0700) })
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code == 0 || !strings.Contains(errOut, "cannot remove the record") {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		if left := rig.recordFiles(t); !slices.Contains(left, rig.ws.ID+".json") {
			t.Fatalf("the record went: %v", left)
		}
	})
}

// The community goes away with the remove, so a free group parked in it would stay on the
// phone with no way back. Remove leaves it first, and a leave that fails stops the remove.
func TestWorkspaceRemoveLeavesItsParkedGroups(t *testing.T) {
	rigWithParked := func(t *testing.T) (removalRig, string) {
		rig := newRemovalRig(t, false)
		p := makeGroup(t, rig.srv, "#4 done")
		if r := rig.srv.handle(wire.Request{Cmd: "park", To: p}); !r.OK || r.Status != "parked" {
			t.Fatalf("park: %+v", r)
		}
		return rig, p
	}
	t.Run("a parked group of its community is left before the Announcement", func(t *testing.T) {
		rig, p := rigWithParked(t)
		if code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes"); code != 0 {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		if want := []string{p, rig.ann}; !slices.Equal(rig.wa.left, want) {
			t.Fatalf("left %v, want %v", rig.wa.left, want)
		}
		if got := parkedIDs(t, rig.dir); len(got) != 0 {
			t.Fatalf("parked list %v, want the left group gone", got)
		}
	})
	t.Run("a failed leave keeps the entry and stops the remove", func(t *testing.T) {
		rig, p := rigWithParked(t)
		rig.wa.leaveErrFor = map[string]bool{p: true}
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code == 0 || !strings.Contains(errOut, p) {
			t.Fatalf("exit %d (%q %q), want the failed leave of %s to stop the run", code, out, errOut, p)
		}
		if slices.Contains(rig.wa.left, rig.ann) || len(rig.recordFiles(t)) == 0 {
			t.Fatalf("the run went on past a failed leave: left %v", rig.wa.left)
		}
		if got := parkedIDs(t, rig.dir); !slices.Equal(got, []string{p}) {
			t.Fatalf("parked list %v, want %s kept", got, p)
		}
	})
}

// Remove leaves every group the workspace lists, also one no session owns, such as a phone
// group still waiting for its agent. An id already left or one the daemon does not know is
// done already and gets no chat delete.
func TestWorkspaceRemoveLeavesEveryListedGroup(t *testing.T) {
	const gone, unknown = "120363000000000881@g.us", "120363000000000882@g.us"
	rigWithStray := func(t *testing.T) (removalRig, string) {
		rig := newRemovalRig(t, true)
		stray := makeGroup(t, rig.srv, "phone group")
		if err := chatgroups.SavePendingGroup(rig.dir, chatgroups.PendingGroup{Group: stray, Workspace: rig.ws.ID}); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(rig.dir, "left-groups"), gone+"\n"); err != nil {
			t.Fatal(err)
		}
		ws, err := workspaces.Update(rig.dir, rig.ws.ID, func(w *workspaces.Workspace) { w.Groups = append(w.Groups, stray, gone, unknown) })
		if err != nil {
			t.Fatal(err)
		}
		rig.ws = ws
		return rig, stray
	}
	t.Run("a live group with no session is left before the Announcement", func(t *testing.T) {
		rig, stray := rigWithStray(t)
		code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes")
		if code != 0 {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		if want := []string{rig.other, stray, rig.ann, rig.owned}; !slices.Equal(rig.wa.left, want) {
			t.Fatalf("left %v, want %v", rig.wa.left, want)
		}
		if _, err := chatgroups.LoadPendingGroup(rig.dir, stray); !os.IsNotExist(err) {
			t.Fatalf("the pending record stayed: %v", err)
		}
		rig.wa.mu.Lock()
		deleted := slices.Clone(rig.wa.deleted)
		rig.wa.mu.Unlock()
		if slices.Contains(deleted, gone) || slices.Contains(deleted, unknown) {
			t.Fatalf("a chat delete went to a group already done: %v", deleted)
		}
		if left := rig.recordFiles(t); len(left) != 0 {
			t.Fatalf("the record or its locks stayed: %v", left)
		}
	})
	t.Run("a failed leave stops the run and the next run goes on", func(t *testing.T) {
		rig, stray := rigWithStray(t)
		rig.wa.leaveErrFor = map[string]bool{stray: true}
		if code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes"); code == 0 {
			t.Fatalf("exit 0 (%q %q), want the failed leave to stop the run", out, errOut)
		}
		if slices.Contains(rig.wa.left, rig.ann) || len(rig.recordFiles(t)) == 0 {
			t.Fatalf("the run went on past a failed leave: left %v", rig.wa.left)
		}
		rig.wa.leaveErrFor = nil
		if code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove", "--yes"); code != 0 {
			t.Fatalf("second run: exit %d (%q %q)", code, out, errOut)
		}
		if !slices.Contains(rig.wa.left, stray) || len(rig.recordFiles(t)) != 0 {
			t.Fatalf("the second run did not finish: left %v", rig.wa.left)
		}
	})
	t.Run("a group adopted after the record was read is still left", func(t *testing.T) {
		rig, stray := rigWithStray(t)
		// The caller read the record before the phone group joined it.
		stale := rig.ws
		stale.Groups = slices.DeleteFunc(slices.Clone(stale.Groups), func(g string) bool { return g == stray })
		var out, errOut strings.Builder
		c := &cli{Env: clienv.Env{Dir: rig.dir, Out: &out, Err: &errOut}}
		if code := wsops.RemoveWorkspace(&c.Env, context.Background(), stale, wsops.BoundSessions(&c.Env, stale.ID), 3); code != 0 {
			t.Fatalf("exit %d (%q %q)", code, out.String(), errOut.String())
		}
		if !slices.Contains(rig.wa.left, stray) {
			t.Fatalf("left %v, want the adopted group %s left too", rig.wa.left, stray)
		}
	})
	t.Run("the listing alone changes nothing", func(t *testing.T) {
		rig, stray := rigWithStray(t)
		if code, out, errOut := runTestCLI(t, rig.dir, "workspace", "remove"); code != 0 {
			t.Fatalf("exit %d (%q %q)", code, out, errOut)
		}
		if len(rig.wa.left) != 0 {
			t.Fatalf("the listing left %v", rig.wa.left)
		}
		if _, err := chatgroups.LoadPendingGroup(rig.dir, stray); err != nil {
			t.Fatalf("the listing touched the pending record: %v", err)
		}
	})
}

func TestAScopedShellRemovesOnlyItsWorkspace(t *testing.T) {
	t.Run("another workspace named by its id", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		b := scopedWorkspaceNamed(t, dir, "blog")
		code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--workspace", b.ID, "--yes")
		if code != 1 || !strings.Contains(errOut, "walkie workspace remove: workspace blog is not acta; nothing removed.") || !workspaceKept(t, dir, b) || !sessionThere(dir, 3) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("another workspace found from the folder", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		b := scopedWorkspaceNamed(t, dir, "blog")
		t.Chdir(b.Root)
		code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--yes")
		if code != 1 || !strings.Contains(errOut, "nothing removed.") || !workspaceKept(t, dir, b) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("its own workspace is listed", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		code, out, errOut := runTestCLI(t, dir, "workspace", "remove", "--workspace", a.ID)
		if code != 0 || strings.Contains(errOut, "nothing removed") || !workspaceKept(t, dir, a) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
}
