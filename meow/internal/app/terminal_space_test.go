package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

const (
	spaceSock    = "unix:///fake/rex.sock"
	spaceProgram = "/fake/rex"
	spaceA       = "session:space-a"
	spaceB       = "session:space-b"
)

// fakeRex answers the rex calls a launch makes. It counts every tab opened per session and
// every new session, so a test can prove a launch reused a space instead of making one.
type fakeRex struct {
	mu sync.Mutex
	// gone sessions answer "not found"; broken ones answer an error that proves nothing.
	gone, broken map[string]bool
	// pids is the process each block runs, as rex block call process reports it.
	pids map[string]int
	runs map[string]int
	news int
	made int
}

func newFakeRex() *fakeRex {
	return &fakeRex{gone: map[string]bool{}, broken: map[string]bool{}, pids: map[string]int{}, runs: map[string]int{}}
}

func (f *fakeRex) run(_ context.Context, argv []string, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(argv) < 5 || argv[0] != spaceProgram {
		return "", fmt.Errorf("unexpected command %q", strings.Join(argv, " "))
	}
	rest := argv[4:]
	switch {
	case rest[0] == "block" && rest[1] == "ls":
		s := rest[3]
		if f.gone[s] {
			return "", fmt.Errorf("session target %q not found", s)
		}
		if f.broken[s] {
			return "", errors.New("rex timed out")
		}
		return "[]", nil
	case rest[0] == "block" && rest[1] == "call":
		return fmt.Sprintf(`{"child":{"pid":%d}}`, f.pids[rest[len(rest)-1]]), nil
	case rest[0] == "new":
		f.news++
		return `{"session_id":"session:made-` + strconv.Itoa(f.news) + `"}`, nil
	case rest[0] == "run":
		f.runs[rest[2]]++
		f.made++
		block := "block:run-" + strconv.Itoa(f.made)
		f.pids[block] = 4242
		return `{"block_ids":["` + block + `"]}`, nil
	}
	return "", fmt.Errorf("unexpected rex call %q", strings.Join(rest, " "))
}

func (f *fakeRex) counts() (map[string]int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs := map[string]int{}
	for k, v := range f.runs {
		runs[k] = v
	}
	return runs, f.news
}

// spaceRig is one workspace with a fake Rex and a fake process table.
type spaceRig struct {
	dir   string
	w     workspaces.Workspace
	rex   *fakeRex
	procs map[int]fakeProc
	at    time.Time
}

func newSpaceRig(t *testing.T, dir string, w workspaces.Workspace) *spaceRig {
	t.Helper()
	r := &spaceRig{dir: dir, w: w, rex: newFakeRex(), procs: map[int]fakeProc{}, at: time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)}
	r.procs[4242] = fakeProc{ppid: 1, command: "codex", start: lstart(r.at)}
	useFakeProcs(t, r.procs)
	old := terminals.RealTermRun
	terminals.RealTermRun = r.rex.run
	t.Cleanup(func() { terminals.RealTermRun = old })
	if err := terminals.SaveRexServer(dir, terminals.RexServer{Socket: spaceSock, Program: spaceProgram}); err != nil {
		t.Fatal(err)
	}
	return r
}

// userSession records session n as started by the user inside Rex session space. With live
// set, its pane runs its own harness, which is the proof a source needs.
func (r *spaceRig) userSession(t *testing.T, n int, wsID, space string, live bool) string {
	t.Helper()
	d := statedir.SessionDir(r.dir, n)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	harness, shell := 9810000+2*n, 9810001+2*n
	block := "block:user-" + strconv.Itoa(n)
	if live {
		r.procs[harness] = fakeProc{ppid: shell, command: "claude", start: lstart(r.at)}
		r.procs[shell] = fakeProc{ppid: 1, command: "-zsh", start: lstart(r.at)}
	}
	r.rex.pids[block] = shell
	owner, _ := json.Marshal(ownership.Record{Pid: harness, Start: r.at.Unix()})
	pane, _ := json.Marshal(terminals.PaneRecord{Backend: "rex", Session: space, Pane: block, Socket: spaceSock, Program: spaceProgram})
	files := map[string]string{"harness-pid": string(owner) + "\n", "pane": string(pane) + "\n"}
	if wsID != "" {
		files[workspaces.File] = wsID + "\n"
	}
	for name, data := range files {
		if err := statedir.WriteFile(filepath.Join(d, name), data); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// place is the Rex record a launch loads before it resolves the destination.
func (r *spaceRig) place(t *testing.T) workspaces.TerminalPlace {
	t.Helper()
	place, err := terminals.LoadPlaceFor(r.dir, r.w, "rex")
	if os.IsNotExist(err) {
		return terminals.NewPlace(r.dir, r.w, "rex")
	}
	if err != nil {
		t.Fatal(err)
	}
	return place
}

func (r *spaceRig) resolve(t *testing.T) (workspaces.TerminalPlace, error) {
	t.Helper()
	backend, err := terminals.BackendFor("rex", terminals.RealTermRun)
	if err != nil {
		t.Fatal(err)
	}
	return terminals.RexLaunchPlace(context.Background(), terminals.RealTermRun, r.dir, r.w, backend, r.place(t))
}

func (r *spaceRig) dest(t *testing.T) terminals.RexSpaceDest {
	t.Helper()
	dest, err := terminals.LoadRexSpace(r.dir, r.w.ID)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return dest
}

func spaceWorkspace(t *testing.T, dir string, backend string) workspaces.Workspace {
	t.Helper()
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: backend}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWorkspaceRexSpaceFirstStartWins(t *testing.T) {
	dir := t.TempDir()
	w := spaceWorkspace(t, dir, "rex")
	r := newSpaceRig(t, dir, w)

	r.userSession(t, 1, w.ID, spaceA, true)
	if err := terminals.ClaimRexSpace(context.Background(), terminals.RealTermRun, dir, 1); err != nil {
		t.Fatal(err)
	}
	if got := r.dest(t).Session; got != spaceA {
		t.Fatalf("first start saved %q, want %q", got, spaceA)
	}

	// A later start in another space, and a reused session number, change nothing.
	r.userSession(t, 2, w.ID, spaceB, true)
	r.userSession(t, 1, w.ID, spaceB, true)
	for _, n := range []int{1, 2} {
		if err := terminals.ClaimRexSpace(context.Background(), terminals.RealTermRun, dir, n); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.dest(t).Session; got != spaceA {
		t.Fatalf("a later start moved the destination to %q, want %q", got, spaceA)
	}

	// The source agent exits and the daemon restarts: the destination stays and gets the tab.
	delete(r.procs, 9810002)
	place, err := r.resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	if place.Container != spaceA {
		t.Fatalf("launch after the first agent exited targets %q, want %q", place.Container, spaceA)
	}
	if _, news := r.rex.counts(); news != 0 {
		t.Fatalf("rex new ran %d times for a live destination", news)
	}
}

func TestWorkspaceRexSpaceClaimNeedsProof(t *testing.T) {
	dir := t.TempDir()
	w := spaceWorkspace(t, dir, "rex")
	r := newSpaceRig(t, dir, w)
	// A legacy session with no workspace binding, and a bound one whose pane proves nothing.
	r.userSession(t, 1, "", spaceA, true)
	r.userSession(t, 2, w.ID, spaceB, false)
	for _, n := range []int{1, 2} {
		if err := terminals.ClaimRexSpace(context.Background(), terminals.RealTermRun, dir, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := terminals.LoadRexSpace(dir, w.ID); !os.IsNotExist(err) {
		t.Fatalf("an unproved start saved a destination: %v", err)
	}
}

func TestWorkspaceRexSpaceSourceBeatsManagedPlace(t *testing.T) {
	dir := t.TempDir()
	w := spaceWorkspace(t, dir, "tmux")
	r := newSpaceRig(t, dir, w)
	// An old phone launch made space B and saved it; the user's own session runs in A. Two
	// old workers rely on the record, one never registered.
	managed := workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "rex", Container: spaceB, Socket: spaceSock, Program: spaceProgram}
	if err := terminals.SavePlaceFor(dir, managed, w.Backend); err != nil {
		t.Fatal(err)
	}
	own := workspaces.TerminalPlace{Workspace: w.ID, Backend: "tmux", Container: "walkie-proj"}
	if _, err := workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) {
		cur.Workers = []workspaces.WorkerEntry{
			{Launch: "old-registered", Session: 3, Stage: "registered", Backend: "rex", Terminal: "block:old"},
			{Launch: "old-unregistered", Stage: "uncertain", Backend: "rex"},
			{Launch: "tmux-own", Stage: "registered", Place: own},
		}
	}); err != nil {
		t.Fatal(err)
	}
	r.userSession(t, 1, w.ID, spaceA, true)
	managed = r.place(t)

	place, err := r.resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	if place.Container != spaceA || r.dest(t).Session != spaceA {
		t.Fatalf("launch targets %q with destination %q, want the user's space %q", place.Container, r.dest(t).Session, spaceA)
	}
	cur, _ := workspaces.LoadIn(dir, w.ID)
	for _, e := range cur.Workers[:2] {
		if e.Place != managed {
			t.Fatalf("worker %s lost its old place: %+v", e.Launch, e.Place)
		}
	}
	if cur.Workers[2].Place != own {
		t.Fatalf("a worker with its own place was changed: %+v", cur.Workers[2].Place)
	}
}

func TestWorkspaceRexSpaceKeepsRecordOrMakesOne(t *testing.T) {
	t.Run("no source keeps a valid recorded place", func(t *testing.T) {
		dir := t.TempDir()
		w := spaceWorkspace(t, dir, "rex")
		r := newSpaceRig(t, dir, w)
		if err := terminals.SavePlaceIn(dir, workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "rex", Container: spaceB, Socket: spaceSock, Program: spaceProgram}); err != nil {
			t.Fatal(err)
		}
		place, err := r.resolve(t)
		if err != nil {
			t.Fatal(err)
		}
		if place.Container != spaceB || r.dest(t).Session != spaceB {
			t.Fatalf("got %q with destination %q, want the recorded %q", place.Container, r.dest(t).Session, spaceB)
		}
	})
	t.Run("nothing at all makes the first space", func(t *testing.T) {
		dir := t.TempDir()
		w := spaceWorkspace(t, dir, "rex")
		r := newSpaceRig(t, dir, w)
		place, err := r.resolve(t)
		if err != nil {
			t.Fatal(err)
		}
		if _, news := r.rex.counts(); news != 1 || place.Container != "session:made-1" || r.dest(t).Session != "session:made-1" {
			t.Fatalf("got %q, %d new sessions, destination %q", place.Container, news, r.dest(t).Session)
		}
	})
	t.Run("a definitely closed destination is replaced once", func(t *testing.T) {
		dir := t.TempDir()
		w := spaceWorkspace(t, dir, "rex")
		r := newSpaceRig(t, dir, w)
		if err := terminals.SaveRexSpace(dir, terminals.RexSpaceDest{Workspace: w.ID, Socket: spaceSock, Program: spaceProgram, Session: spaceA}); err != nil {
			t.Fatal(err)
		}
		r.rex.gone[spaceA] = true
		place, err := r.resolve(t)
		if err != nil {
			t.Fatal(err)
		}
		if place.Container != "session:made-1" || r.dest(t).Session != "session:made-1" {
			t.Fatalf("got %q with destination %q after the old space closed", place.Container, r.dest(t).Session)
		}
	})
}

func TestWorkspaceRexSpaceRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, r *spaceRig)
		want  error
		text  string
	}{
		{"two user spaces are ambiguous", func(t *testing.T, r *spaceRig) {
			r.userSession(t, 1, r.w.ID, spaceA, true)
			r.userSession(t, 2, r.w.ID, spaceB, true)
		}, terminals.ErrBadRecord, "#1, #2"},
		{"the same session id on another server is another space", func(t *testing.T, r *spaceRig) {
			r.userSession(t, 1, r.w.ID, spaceA, true)
			d := r.userSession(t, 2, r.w.ID, spaceA, true)
			pane, _ := json.Marshal(terminals.PaneRecord{Backend: "rex", Session: spaceA, Pane: "block:user-2", Socket: "unix:///other.sock", Program: spaceProgram})
			statedir.WriteFile(filepath.Join(d, "pane"), string(pane)+"\n")
		}, terminals.ErrBadRecord, "#1, #2"},
		{"a foreign destination", func(t *testing.T, r *spaceRig) {
			path, _ := terminals.RexSpacePath(r.dir, r.w.ID)
			os.MkdirAll(filepath.Dir(path), 0700)
			data, _ := json.Marshal(terminals.RexSpaceDest{Workspace: "ws_ffffffffffffffff", Socket: spaceSock, Session: spaceA})
			os.WriteFile(path, data, 0600)
		}, terminals.ErrForeign, ""},
		{"a corrupt destination", func(t *testing.T, r *spaceRig) {
			path, _ := terminals.RexSpacePath(r.dir, r.w.ID)
			os.MkdirAll(filepath.Dir(path), 0700)
			os.WriteFile(path, []byte("{not json"), 0600)
		}, terminals.ErrBadRecord, ""},
		{"rex cannot say whether the destination lives", func(t *testing.T, r *spaceRig) {
			terminals.SaveRexSpace(r.dir, terminals.RexSpaceDest{Workspace: r.w.ID, Socket: spaceSock, Program: spaceProgram, Session: spaceA})
			r.rex.broken[spaceA] = true
		}, terminals.ErrBadRecord, "could not check"},
		{"a workspace being removed", func(t *testing.T, r *spaceRig) {
			workspaces.Update(r.dir, r.w.ID, func(cur *workspaces.Workspace) { cur.Removing = true })
		}, nil, "removed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			w := spaceWorkspace(t, dir, "rex")
			r := newSpaceRig(t, dir, w)
			tc.setup(t, r)
			path, _ := terminals.RexSpacePath(dir, w.ID)
			before, _ := os.ReadFile(path)
			_, err := r.resolve(t)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("got %v, want %v containing %q", err, tc.want, tc.text)
			}
			if _, news := r.rex.counts(); news != 0 {
				t.Fatalf("a refused launch ran rex new %d times", news)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Fatalf("a refused launch changed the destination to %q", after)
			}
		})
	}
	t.Run("a cancelled launch touches nothing", func(t *testing.T) {
		dir := t.TempDir()
		w := spaceWorkspace(t, dir, "rex")
		r := newSpaceRig(t, dir, w)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		backend, _ := terminals.BackendFor("rex", terminals.RealTermRun)
		if _, err := terminals.RexLaunchPlace(ctx, terminals.RealTermRun, dir, w, backend, r.place(t)); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
		if _, news := r.rex.counts(); news != 0 || r.dest(t).Session != "" {
			t.Fatal("a cancelled launch made or saved a space")
		}
	})
}

// A start and launches that land together settle on one destination and one new space, and a
// start never waits for the launch lock its parent launch holds.
func TestWorkspaceRexSpaceConcurrentChoice(t *testing.T) {
	dir := t.TempDir()
	w := spaceWorkspace(t, dir, "rex")
	r := newSpaceRig(t, dir, w)
	r.userSession(t, 1, w.ID, spaceA, true)

	unlock, err := wsops.LockWorkspaceLaunch(context.Background(), dir, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed := make(chan error, 1)
	go func() { claimed <- terminals.ClaimRexSpace(context.Background(), terminals.RealTermRun, dir, 1) }()
	select {
	case err := <-claimed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a start waited for the launch lock its parent holds")
	}
	unlock()

	backend, _ := terminals.BackendFor("rex", terminals.RealTermRun)
	start := make(chan struct{})
	var wg sync.WaitGroup
	got := make([]string, 4)
	errs := make([]error, 4)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			place, err := terminals.RexLaunchPlace(context.Background(), terminals.RealTermRun, dir, w, backend, terminals.NewPlace(dir, w, "rex"))
			got[i], errs[i] = place.Container, err
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i] != spaceA {
			t.Fatalf("launch %d got %q, %v; want %q", i, got[i], errs[i], spaceA)
		}
	}
	if _, news := r.rex.counts(); news != 0 {
		t.Fatalf("concurrent launches made %d new spaces", news)
	}
}

// The dispatcher launch and a dispatcher's worker request both open their tab in the
// workspace's first Rex space, and both stop before any tab when that space is unclear.
func TestWorkspaceRexSpaceLaunchCallers(t *testing.T) {
	rexBackend := func(t *testing.T) terminals.Backend {
		t.Helper()
		b, err := terminals.BackendFor("rex", terminals.RealTermRun)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	dispatcherLaunch := func(t *testing.T, conflict bool) (*spaceRig, error) {
		t.Helper()
		dir := t.TempDir()
		w := spaceWorkspace(t, dir, "rex")
		r := newSpaceRig(t, dir, w)
		r.userSession(t, 2, w.ID, spaceA, true)
		if conflict {
			r.userSession(t, 3, w.ID, spaceB, true)
		}
		l := &wsops.WorkspaceLaunch{State: dir, Backend: rexBackend(t), Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}, NoWait: true,
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 0, nil },
		}
		_, steps, err := l.Run(context.Background(), w)
		if err != nil {
			t.Logf("steps %v", steps)
		}
		return r, err
	}
	t.Run("dispatcher launch opens one tab in the first space", func(t *testing.T) {
		r, err := dispatcherLaunch(t, false)
		if err != nil {
			t.Fatal(err)
		}
		if runs, news := r.rex.counts(); runs[spaceA] != 1 || len(runs) != 1 || news != 0 {
			t.Fatalf("dispatcher launch opened tabs %v and %d spaces, want one tab in %q", runs, news, spaceA)
		}
	})
	t.Run("dispatcher launch refuses an unclear space", func(t *testing.T) {
		r, err := dispatcherLaunch(t, true)
		if err == nil || !strings.Contains(err.Error(), "#2, #3") {
			t.Fatalf("got %v, want the conflicting sessions named", err)
		}
		if runs, news := r.rex.counts(); len(runs) != 0 || news != 0 {
			t.Fatalf("a refused dispatcher launch opened tabs %v and %d spaces", runs, news)
		}
	})

	workerRequest := func(t *testing.T, corrupt bool) (*spaceRig, daemonapi.Response) {
		t.Helper()
		s, _, dir := newTestServer(t)
		w := spaceWorkspace(t, dir, "rex")
		w, _ = workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) { cur.Stage, cur.DispatcherSession = wsops.StageAnnouncement, 1 })
		r := newSpaceRig(t, dir, w)
		if err := terminals.SavePlaceIn(dir, workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "rex", Container: spaceB, Socket: spaceSock, Program: spaceProgram}); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(launcher.LaunchConfigPath(dir), `{"Codex": ["codex", "$walkie start"]}`); err != nil {
			t.Fatal(err)
		}
		d := statedir.SessionDir(dir, 1)
		os.MkdirAll(d, 0700)
		statedir.WriteFile(filepath.Join(d, workspaces.File), w.ID+"\n")
		statedir.WriteFile(filepath.Join(d, statedir.RoleFile), "dispatcher\n")
		r.userSession(t, 3, w.ID, spaceA, true)
		if corrupt {
			path, _ := terminals.RexSpacePath(dir, w.ID)
			os.MkdirAll(filepath.Dir(path), 0700)
			os.WriteFile(path, []byte("{not json"), 0600)
		}
		return r, s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}})
	}
	t.Run("a worker request opens one tab in the first space", func(t *testing.T) {
		r, resp := workerRequest(t, false)
		if !resp.OK {
			t.Fatalf("worker request failed: %s", resp.Error)
		}
		if runs, news := r.rex.counts(); runs[spaceA] != 1 || len(runs) != 1 || news != 0 {
			t.Fatalf("worker request opened tabs %v and %d spaces, want one tab in %q", runs, news, spaceA)
		}
	})
	t.Run("a worker request refuses a broken destination", func(t *testing.T) {
		r, resp := workerRequest(t, true)
		if resp.OK || !strings.Contains(resp.Error, "not usable") {
			t.Fatalf("got %+v, want the broken record refused", resp)
		}
		if runs, news := r.rex.counts(); len(runs) != 0 || news != 0 {
			t.Fatalf("a refused worker request opened tabs %v and %d spaces", runs, news)
		}
	})
}

// A user source whose pane Rex cannot check is not "no source": the launch stops with that
// error, so it never saves another space for good. A block Rex says is gone is no source.
func TestWorkspaceRexSpaceUnclearSourceRefuses(t *testing.T) {
	setup := func(t *testing.T) (*spaceRig, string) {
		t.Helper()
		dir := t.TempDir()
		w := spaceWorkspace(t, dir, "rex")
		r := newSpaceRig(t, dir, w)
		if err := terminals.SavePlaceIn(dir, workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "rex", Container: spaceB, Socket: spaceSock, Program: spaceProgram}); err != nil {
			t.Fatal(err)
		}
		r.userSession(t, 1, w.ID, spaceA, true)
		path, _ := terminals.RexSpacePath(dir, w.ID)
		return r, path
	}
	answering := func(r *spaceRig, fail error) {
		old := terminals.RealTermRun
		terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
			if argIs(argv, "call") && argIs(argv, "block:user-1") {
				return "", fail
			}
			return old(ctx, argv, dir)
		}
	}
	t.Run("a pid check that cannot answer refuses", func(t *testing.T) {
		r, path := setup(t)
		saved := terminals.RealTermRun
		t.Cleanup(func() { terminals.RealTermRun = saved })
		answering(r, errors.New("rex timed out"))
		_, err := r.resolve(t)
		if err == nil || !strings.Contains(err.Error(), "#1") || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("got %v, want the unclear session #1 and its error", err)
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatal("an unclear source still saved a destination")
		}
		if runs, news := r.rex.counts(); len(runs) != 0 || news != 0 {
			t.Fatalf("an unclear source opened tabs %v and %d spaces", runs, news)
		}
	})
	t.Run("an owner whose start time cannot be read refuses", func(t *testing.T) {
		r, path := setup(t)
		// This test process runs, but the process table cannot say when it started.
		r.procs[os.Getpid()] = fakeProc{ppid: 1, command: "claude"}
		owner, _ := json.Marshal(ownership.Record{Pid: os.Getpid(), Start: r.at.Unix()})
		if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(r.dir, 1), "harness-pid"), string(owner)+"\n"); err != nil {
			t.Fatal(err)
		}
		_, err := r.resolve(t)
		if err == nil || !strings.Contains(err.Error(), "#1") || !strings.Contains(err.Error(), "cannot tell") {
			t.Fatalf("got %v, want the unclear session #1", err)
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatal("an unclear owner still saved a destination")
		}
	})
	t.Run("a block Rex says is gone is no source", func(t *testing.T) {
		r, _ := setup(t)
		saved := terminals.RealTermRun
		t.Cleanup(func() { terminals.RealTermRun = saved })
		answering(r, errors.New(`block target "block:user-1" not found`))
		place, err := r.resolve(t)
		if err != nil || place.Container != spaceB {
			t.Fatalf("got %q, %v; want the recorded %q", place.Container, err, spaceB)
		}
	})
}

// argIs says whether argv holds this exact word, so a test names the subcommand it expects.
func argIs(argv []string, word string) bool {
	for _, a := range argv {
		if a == word {
			return true
		}
	}
	return false
}
