package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// allRig drives walkie resume all through the CLI with every outside fact faked: the caller's
// terminal, who owns each session, which ones are watched, and the per-session restore below.
type allRig struct {
	*recoverRig
	mu        sync.Mutex
	owners    map[int]harnessrt.OwnerLive
	watched   map[int]bool
	callerErr error
	restored  []int
	resumed   []int
	results   map[int]resumeall.RecoveryResult
	resumeErr error
	moved     string
}

func newAllRig(t *testing.T) *allRig {
	t.Helper()
	a := &allRig{recoverRig: newRecoverRig(t), owners: map[int]harnessrt.OwnerLive{}, watched: map[int]bool{}, results: map[int]resumeall.RecoveryResult{}}
	w := workspaces.Workspace{ID: recWorkspace, Root: a.project, Name: "work", Kind: "project", Backend: "rex", Dispatcher: "Claude Code", Announcement: "announce@g.us", DispatcherSession: 3}
	if err := workspaces.SaveIn(a.state, w); err != nil {
		t.Fatal(err)
	}
	old := resumeall.NewRecoverAll
	t.Cleanup(func() { resumeall.NewRecoverAll = old })
	resumeall.NewRecoverAll = func(c *clienv.Env) *resumeall.RecoverAll {
		return &resumeall.RecoverAll{
			C: c,
			Caller: func(context.Context) (terminals.Backend, error) {
				if a.callerErr != nil {
					return nil, a.callerErr
				}
				return &recoverTerm{name: "rex"}, nil
			},
			Owner:   func(n int) harnessrt.OwnerLive { return a.owners[n] },
			Watched: func(n int) bool { return a.watched[n] },
			ResumeLive: func(_ context.Context, n int) error {
				a.mu.Lock()
				defer a.mu.Unlock()
				a.resumed = append(a.resumed, n)
				return a.resumeErr
			},
			Restore: func(_ context.Context, _ terminals.Backend, claimed resumeall.RecoveryResult, release func()) (resumeall.RecoveryResult, string) {
				defer release()
				a.mu.Lock()
				defer a.mu.Unlock()
				n := claimed.Session
				a.restored = append(a.restored, n)
				if res, ok := a.results[n]; ok {
					res.Session = n
					return res, a.moved
				}
				return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryRestored}, a.moved
			},
		}
	}
	return a
}

// worker adds session n to the workspace as a dead Claude Code worker.
func (a *allRig) worker(t *testing.T, n int, role string) string {
	t.Helper()
	d := a.session(t, n, "Claude Code", fmt.Sprintf("5c3281c0-1b0b-4ca0-a290-%012d", n))
	statedir.WriteFile(filepath.Join(d, statedir.RoleFile), role+"\n")
	a.owners[n] = harnessrt.OwnerGone
	return d
}

func (a *allRig) run(t *testing.T) (int, []string) {
	t.Helper()
	code, out, errOut := runTestCLI(t, a.state, "resume", "all")
	return code, strings.Split(strings.TrimSpace(out+errOut), "\n")
}

func TestRecoverAllNothingToResume(t *testing.T) {
	a := newAllRig(t)
	code, lines := a.run(t)
	if code != 0 || len(lines) != 1 || !strings.Contains(lines[0], "nothing to resume") {
		t.Fatalf("exit %d, output %q", code, lines)
	}
}

// Each workspace's dispatcher goes first. A dispatcher that fails or stays pending does not
// stop its workers, each session gets one line, and the count comes once at the end.
func TestRecoverAllRestoresDispatcherFirstAndCounts(t *testing.T) {
	a := newAllRig(t)
	a.worker(t, 2, "worker")
	a.worker(t, 3, "dispatcher")
	d5 := a.worker(t, 5, "worker")
	statedir.WriteFile(filepath.Join(d5, "stop"), "") // a paused session comes back too
	a.results[3] = resumeall.RecoveryResult{State: resumeall.RecoveryPending, Reason: "the harness did not come back within 3m0s in rex terminal tab-1; check it"}
	a.results[2] = resumeall.RecoveryResult{State: resumeall.RecoveryFailed, Reason: "session #2: the launch failed: rex refused"}
	a.moved = "workspace work: backend tmux -> rex"
	code, lines := a.run(t)
	if code == 0 {
		t.Fatalf("exit 0 with a pending and a failed session: %q", lines)
	}
	if !slices.Equal(a.restored, []int{3, 2, 5}) {
		t.Fatalf("restore order %v, want dispatcher 3 first", a.restored)
	}
	want := []string{
		"workspace work: backend tmux -> rex",
		"#3 pending: the harness did not come back within 3m0s in rex terminal tab-1; check it",
		"#2 failed: session #2: the launch failed: rex refused",
		"#5 restored",
		"restored 1, already running 0, pending 1, failed 1",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("output\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestRecoverAllExitsZeroWhenEverySessionIsBack(t *testing.T) {
	a := newAllRig(t)
	a.worker(t, 3, "dispatcher")
	a.worker(t, 4, "worker")
	a.owners[4], a.watched[4] = harnessrt.OwnerAlive, true
	code, lines := a.run(t)
	if code != 0 || lines[len(lines)-1] != "restored 1, already running 1, pending 0, failed 0" {
		t.Fatalf("exit %d, output %q", code, lines)
	}
}

// A session whose records are not whole fails on its own, and nothing is made for it.
func TestRecoverAllFailsBrokenRecordsWithoutProvisioning(t *testing.T) {
	a := newAllRig(t)
	cases := map[int]struct {
		change func(d string)
		want   string
	}{
		2: {func(d string) { os.Remove(filepath.Join(d, "group")) }, "no group"},
		4: {func(d string) { os.Remove(filepath.Join(d, workspaces.File)) }, "no workspace"},
		5: {func(d string) {
			statedir.WriteFile(filepath.Join(d, "start-dir"), filepath.Join(a.project, "gone")+"\n")
		}, "folder"},
		6: {func(d string) { statedir.WriteFile(filepath.Join(d, workspaces.File), "ws_ffffffffffffffff\n") }, "ws_ffffffffffffffff"},
	}
	for n, tc := range cases {
		tc.change(a.worker(t, n, "worker"))
	}
	removing := workspaces.Workspace{ID: "ws_eeeeeeeeeeeeeeee", Root: a.project, Name: "gone", Kind: "project", Removing: true}
	if err := workspaces.SaveIn(a.state, removing); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(a.worker(t, 7, "worker"), workspaces.File), removing.ID+"\n")
	code, lines := a.run(t)
	if code == 0 || len(a.restored) != 0 {
		t.Fatalf("exit %d, restored %v", code, a.restored)
	}
	for n, tc := range cases {
		if !slices.ContainsFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, fmt.Sprintf("#%d failed:", n)) && strings.Contains(l, tc.want)
		}) {
			t.Fatalf("no failure naming %q for #%d in %q", tc.want, n, lines)
		}
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "#7 failed:") && strings.Contains(l, "remov") }) {
		t.Fatalf("no removing refusal for #7 in %q", lines)
	}
	if _, err := os.Stat(filepath.Join(a.state, "workspaces", "ws_ffffffffffffffff.json")); !os.IsNotExist(err) {
		t.Fatalf("a missing workspace was made: %v", err)
	}
}

// A live watched session is left alone. A live harness with no watcher resumes through the
// existing path even when the caller's terminal cannot launch, while a dead one fails with the
// terminal's reason and an owner nobody can prove stays pending.
func TestRecoverAllLiveUnknownAndUnreachableTerminal(t *testing.T) {
	a := newAllRig(t)
	for _, n := range []int{3, 4, 5, 6} {
		a.worker(t, n, "worker")
	}
	statedir.WriteFile(filepath.Join(a.c.SessionDir(3), statedir.RoleFile), "dispatcher\n")
	a.owners[3], a.watched[3] = harnessrt.OwnerAlive, true
	a.owners[4] = harnessrt.OwnerAlive
	a.owners[6] = harnessrt.OwnerUnknown
	a.callerErr = errors.New("walkie does not know this terminal")
	code, lines := a.run(t)
	want := []string{
		"#3 already running",
		"#4 already running: its harness runs; its watcher was resumed",
		"#5 failed: walkie does not know this terminal",
		"#6 pending: nobody can tell whether its harness stopped",
		"restored 0, already running 2, pending 1, failed 1",
	}
	if code == 0 || !slices.Equal(lines, want) {
		t.Fatalf("exit %d, output\n%s\nwant\n%s", code, strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(a.resumed, []int{4}) || len(a.restored) != 0 {
		t.Fatalf("resumed %v, restored %v", a.resumed, a.restored)
	}
	noClaimFile(t, a.recoverRig, 5)
}

// A live resume that fails says why, as a failure of that session only.
func TestRecoverAllReportsAFailedLiveResume(t *testing.T) {
	a := newAllRig(t)
	a.worker(t, 4, "worker")
	a.owners[4] = harnessrt.OwnerAlive
	a.resumeErr = errors.New("Session #4 (Claude Code) cannot be reached")
	_, lines := a.run(t)
	if lines[0] != "#4 failed: its harness runs, but its watcher did not resume: Session #4 (Claude Code) cannot be reached" {
		t.Fatalf("output %q", lines)
	}
}

// Only the exact form resume all takes the new path; numbers and other words keep resume's own.
func TestResumeAllIsTheExactForm(t *testing.T) {
	a := newAllRig(t)
	for _, args := range [][]string{{"resume", "all", "3"}, {"resume", "alls"}, {"resume", "all", "--detach"}} {
		if code, _, _ := runTestCLI(t, a.state, args...); code != 2 {
			t.Fatalf("%q: exit %d, want the usage error 2", args, code)
		}
	}
}

// sessionFiles is every file a session keeps, minus the recovery claim and its lock, so a test
// can prove recovery changed nothing else: not the group, the id, nor any delivery record.
func sessionFiles(t *testing.T, d string) map[string]string {
	t.Helper()
	files := map[string]string{}
	filepath.WalkDir(d, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || strings.HasPrefix(e.Name(), "recover.json") {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	return files
}

// After a restart one run brings back a dispatcher and a worker in separate tabs of their
// project's Rex space, and a second project's worker in a space of its own. A harness that
// never proves its claim stays pending even though a watcher runs. A second run opens nothing
// and touches no message record.
func TestRecoverAllRestartScenario(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	r.saveRexSpace(t, "space-1")
	d7 := r.session(t, 7, "Claude Code", "7af87030-1253-440e-bc4c-65e067203c07")
	r.history(t, ".claude/projects/-work/7af87030-1253-440e-bc4c-65e067203c07.jsonl")
	statedir.WriteFile(filepath.Join(d7, "group"), "group-7@g.us\n")
	other := workspaces.Workspace{ID: "ws_b1b2c3d4e5f6a7b8", Root: t.TempDir(), Name: "other", Kind: "project", Backend: "rex", Dispatcher: "Claude Code"}
	if err := workspaces.SaveIn(r.state, other); err != nil {
		t.Fatal(err)
	}
	d6 := r.session(t, 6, "Claude Code", "7af87030-1253-440e-bc4c-65e067203c06")
	r.history(t, ".claude/projects/-other/7af87030-1253-440e-bc4c-65e067203c06.jsonl")
	statedir.WriteFile(filepath.Join(d6, workspaces.File), other.ID+"\n")
	statedir.WriteFile(filepath.Join(d6, "start-dir"), other.Root+"\n")
	statedir.WriteFile(filepath.Join(d6, "group"), "group-6@g.us\n")
	// Messages the user already sent and the agent accepted: recovery must not hand them in again.
	for _, n := range []int{3, 4, 6} {
		if err := os.MkdirAll(filepath.Join(r.c.SessionDir(n), "inbox"), 0o700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(r.c.SessionDir(n), "inbox", "src-1.json"), `{"state":"accepted"}`+"\n")
	}
	back := map[int]bool{}
	r.term.onLaunch = func(spec terminals.LaunchSpec) {
		if strings.HasSuffix(resumedID(spec.Argv), "c07") {
			// This one's harness never shows its claim, but something watches the session.
			r.mu.Lock()
			r.watched[7] = true
			r.mu.Unlock()
			return
		}
		r.comeBack(t, spec, spec.Env[launcher.RecoveryEnv])
		var n int
		fmt.Sscanf(spec.Env[launcher.RecoveryEnv], "%d:", &n)
		r.mu.Lock()
		back[n] = true
		r.mu.Unlock()
	}
	old := resumeall.NewRecoverAll
	t.Cleanup(func() { resumeall.NewRecoverAll = old })
	resumeall.NewRecoverAll = func(c *clienv.Env) *resumeall.RecoverAll {
		a := cmdline.RealRecoverAll(c)
		a.Caller = func(context.Context) (terminals.Backend, error) { return r.term, nil }
		a.Owner = func(n int) harnessrt.OwnerLive {
			r.mu.Lock()
			defer r.mu.Unlock()
			if back[n] {
				return harnessrt.OwnerAlive
			}
			return harnessrt.OwnerGone
		}
		a.Watched = func(n int) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.watched[n]
		}
		a.ResumeLive = func(context.Context, int) error { return errors.New("no live resume expected") }
		a.Restore = func(ctx context.Context, _ terminals.Backend, claimed resumeall.RecoveryResult, release func()) (resumeall.RecoveryResult, string) {
			return r.recovery().RecoverSession(ctx, claimed, release)
		}
		return a
	}
	before := map[int]map[string]string{}
	for _, n := range []int{3, 4, 6} {
		before[n] = sessionFiles(t, r.c.SessionDir(n))
	}

	code, out, _ := runTestCLI(t, r.state, "resume", "all")
	want := "#3 restored\n#4 restored\n#7 pending: the harness did not come back within 300ms in rex terminal tab-3; check it\n#6 restored\nrestored 3, already running 0, pending 1, failed 0\n"
	if code != 1 || out != want {
		t.Fatalf("first run: exit %d, output\n%s\nwant\n%s", code, out, want)
	}
	wantPlaces := []string{"space-1", "space-1", "space-1", "space-new-1"}
	for i, place := range r.term.places {
		if place.Container != wantPlaces[i] {
			t.Fatalf("launch %d in %q, want %q", i, place.Container, wantPlaces[i])
		}
	}
	if dest, err := terminals.LoadRexSpace(r.state, other.ID); err != nil || dest.Session != "space-new-1" {
		t.Fatalf("second project's space %+v, %v", dest, err)
	}
	if w := r.workspace(t); w.DispatcherSession != 3 || w.Announcement != "announce@g.us" || w.DispatcherTerminal != "tab-1" {
		t.Fatalf("dispatcher record %+v", w)
	}

	// The tabs are still open on the second run.
	r.term.ready = true
	code, out, _ = runTestCLI(t, r.state, "resume", "all")
	want = "#3 already running\n#4 already running\n#7 pending: waiting for the harness in rex terminal tab-3; check it\n#6 already running\nrestored 0, already running 3, pending 1, failed 0\n"
	if code != 1 || out != want {
		t.Fatalf("second run: exit %d, output\n%s\nwant\n%s", code, out, want)
	}
	if r.term.launched() != 4 {
		t.Fatalf("launched %d harnesses, want 4", r.term.launched())
	}
	for n, files := range before {
		if after := sessionFiles(t, r.c.SessionDir(n)); !maps.Equal(files, after) {
			t.Fatalf("session %d files changed:\nbefore %v\nafter  %v", n, files, after)
		}
	}
}

// A claim an earlier run left pending is read before the live-owner check. Its harness proved
// the claim and runs now, so the session is restored and the claim goes, whether its watcher
// already runs or comes back through the usual resume.
func TestRecoverAllFinishesARegisteredPendingClaim(t *testing.T) {
	for name, watched := range map[string]bool{"watched": true, "not watched": false} {
		t.Run(name, func(t *testing.T) {
			a := newAllRig(t)
			d := a.worker(t, 3, "dispatcher")
			claim := resumeall.RecoveryClaim{Session: 3, Harness: "Claude Code", HarnessID: strings.TrimSpace(statedir.SessionFile(d, "harness-id")), Token: recoverToken,
				Stage: resumeall.RecoveryLaunched, Registered: true, Terminal: "tab-1", Place: workspaces.TerminalPlace{Workspace: recWorkspace, Backend: "rex", Container: "space-1"}}
			if err := resumeall.SaveRecoveryClaim(d, claim); err != nil {
				t.Fatal(err)
			}
			a.owners[3], a.watched[3] = harnessrt.OwnerAlive, watched
			code, lines := a.run(t)
			if code != 0 || !strings.HasPrefix(lines[0], "#3 restored") {
				t.Fatalf("exit %d, output %q", code, lines)
			}
			noClaimFile(t, a.recoverRig, 3)
			if !watched && !slices.Equal(a.resumed, []int{3}) {
				t.Fatalf("resumed %v, want the watcher resumed once", a.resumed)
			}
		})
	}
}

// A caller terminal walkie cannot use fails only the sessions that need it: a session saved in
// Herdr goes on to its own Herdr.
func TestRecoverAllHerdrSessionIgnoresAnUnreachableCaller(t *testing.T) {
	a := newAllRig(t)
	a.worker(t, 4, "worker")
	a.worker(t, 5, "worker")
	if _, err := workspaces.Update(a.state, recWorkspace, func(w *workspaces.Workspace) {
		w.Workers = []workspaces.WorkerEntry{{Launch: "tok-4", Session: 4, Terminal: "p-4", Backend: "herdr",
			Place: workspaces.TerminalPlace{Workspace: recWorkspace, Root: a.project, Backend: "herdr", Container: "hw-1"}}}
	}); err != nil {
		t.Fatal(err)
	}
	a.callerErr = errors.New("walkie does not know this terminal")
	_, lines := a.run(t)
	want := []string{"#4 restored", "#5 failed: walkie does not know this terminal", "restored 1, already running 0, pending 0, failed 1"}
	if !slices.Equal(lines, want) || !slices.Equal(a.restored, []int{4}) {
		t.Fatalf("output %q, restored %v", lines, a.restored)
	}
}

// A session saved in a desktop app does not need the caller's terminal either.
func TestRecoverAllNativeSessionIgnoresAnUnreachableCaller(t *testing.T) {
	a := newAllRig(t)
	d := a.worker(t, 4, "worker")
	if err := harnessrt.SaveSessionNativeApp(d, harnessrt.NativeApp{BundleID: "com.anthropic.claudefordesktop", Path: claudeApp}); err != nil {
		t.Fatal(err)
	}
	a.callerErr = errors.New("walkie does not know this terminal")
	_, lines := a.run(t)
	if lines[0] != "#4 restored" || !slices.Equal(a.restored, []int{4}) {
		t.Fatalf("output %q, restored %v", lines, a.restored)
	}
}

// A dispatcher from before it saved a start folder still runs in its workspace root, so resume
// all uses that root. A worker could have started in any subfolder, so it is never guessed.
func TestRecoverAllUsesTheRootForADispatcherWithNoStartFolder(t *testing.T) {
	a := newAllRig(t)
	os.Remove(filepath.Join(a.worker(t, 3, "dispatcher"), "start-dir"))
	os.Remove(filepath.Join(a.worker(t, 2, "worker"), "start-dir"))
	code, lines := a.run(t)
	if code == 0 || !slices.Equal(a.restored, []int{3}) {
		t.Fatalf("exit %d, restored %v, output %q", code, a.restored, lines)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "#2 failed:") && strings.Contains(l, "folder") }) {
		t.Fatalf("no folder failure for the worker in %q", lines)
	}
}

// A dispatcher whose workspace root is gone has no folder to come back in.
func TestRecoverAllFailsADispatcherWhoseRootIsGone(t *testing.T) {
	a := newAllRig(t)
	os.Remove(filepath.Join(a.worker(t, 3, "dispatcher"), "start-dir"))
	workspaces.Update(a.state, recWorkspace, func(cur *workspaces.Workspace) { cur.Root = filepath.Join(a.project, "gone") })
	code, lines := a.run(t)
	if code == 0 || len(a.restored) != 0 || !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "#3 failed:") && strings.Contains(l, "folder") }) {
		t.Fatalf("exit %d, restored %v, output %q", code, a.restored, lines)
	}
}
