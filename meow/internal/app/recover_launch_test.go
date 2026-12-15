package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/watching"
	"walkie/internal/workspaces"
)

const recWorkspace = "ws_a1b2c3d4e5f6a7b8"

// recoverTerm is the caller's terminal in a recovery test. Ensure gives back a recorded container
// unless the test says it is lost; then it makes a new one, as a backend does. onLaunch plays the
// harness that starts in the new terminal.
type recoverTerm struct {
	mu        sync.Mutex
	name      string
	launches  []terminals.LaunchSpec
	places    []workspaces.TerminalPlace
	lost      map[string]bool
	made      int
	launchErr error
	ready     bool
	onLaunch  func(spec terminals.LaunchSpec)
	// container is the container Launch answers with, as a backend does when it opens a new
	// window. Empty means the one the launch was given.
	container string
}

func (f *recoverTerm) Name() string { return f.name }

func (f *recoverTerm) Ensure(_ context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if place.Container == "" || f.lost[place.Container] {
		f.made++
		place.Container = fmt.Sprintf("space-new-%d", f.made)
	}
	place.Backend = f.name
	if place.Socket == "" && f.name == "rex" {
		place.Socket = "unix:///tmp/rex.sock"
	}
	return place, nil
}

func (f *recoverTerm) Launch(_ context.Context, place workspaces.TerminalPlace, spec terminals.LaunchSpec) (terminals.LaunchResult, error) {
	f.mu.Lock()
	f.launches = append(f.launches, spec)
	f.places = append(f.places, place)
	n := len(f.launches)
	f.mu.Unlock()
	answered := place.Container
	if f.container != "" {
		answered = f.container
	}
	if f.launchErr != nil {
		// An uncertain answer can still name the window and tab it made.
		res := terminals.LaunchResult{Container: answered, State: terminals.LaunchUncertain}
		if f.container != "" {
			res.Terminal = fmt.Sprintf("tab-%d", n)
		}
		return res, f.launchErr
	}
	if f.onLaunch != nil {
		f.onLaunch(spec)
	}
	return terminals.LaunchResult{Container: answered, Terminal: fmt.Sprintf("tab-%d", n), State: terminals.LaunchStarted}, nil
}

func (f *recoverTerm) Ready(context.Context, workspaces.TerminalPlace, string) (bool, error) {
	return f.ready, nil
}

func (f *recoverTerm) Stop(context.Context, workspaces.TerminalPlace, string, ownership.Record) (int, error) {
	return 0, terminals.ErrUnsupported
}

func (f *recoverTerm) launched() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.launches)
}

// recLaunchRig is a workspace after a restart: a dispatcher #3 and a worker #4, both Claude Code,
// both dead, with their Announcement, groups and launch records still saved.
type recLaunchRig struct {
	*recoverRig
	term    *recoverTerm
	mu      sync.Mutex
	watched map[int]bool
	// owner is what the owner check answers for every session.
	owner harnessrt.OwnerLive
	// herdr is the Herdr TUI a saved session ran in, when the test has one.
	herdr *recoverHerdr
}

func newRecLaunchRig(t *testing.T, workspaceBackend, callerBackend string) *recLaunchRig {
	t.Helper()
	r := &recLaunchRig{recoverRig: newRecoverRig(t), term: &recoverTerm{name: callerBackend}, watched: map[int]bool{}, owner: harnessrt.OwnerGone}
	ids := map[int]string{3: recClaudeID, 4: "7af87030-1253-440e-bc4c-65e067203c9f"}
	for n, id := range ids {
		d := r.session(t, n, "Claude Code", id)
		statedir.WriteFile(filepath.Join(d, "group"), fmt.Sprintf("group-%d@g.us\n", n))
		r.history(t, ".claude/projects/-work/"+id+".jsonl")
	}
	statedir.WriteFile(filepath.Join(r.c.SessionDir(3), statedir.RoleFile), "dispatcher\n")
	w := workspaces.Workspace{
		ID: recWorkspace, Root: r.project, Name: "work", Kind: "project", Backend: workspaceBackend,
		Dispatcher: "Claude Code", Announcement: "announce@g.us", DispatcherSession: 3,
		DispatcherTerminal: "old-3", DispatcherStage: "registered",
		Workers: []workspaces.WorkerEntry{{Launch: "tok-4", Session: 4, Terminal: "old-4", Stage: "registered", Harness: "Claude Code"}},
	}
	if err := workspaces.SaveIn(r.state, w); err != nil {
		t.Fatal(err)
	}
	// The harness that starts in the new terminal shows its claim through its own hook, then
	// its agent runs walkie resume, which starts the watcher.
	r.term.onLaunch = func(spec terminals.LaunchSpec) { r.comeBack(t, spec, spec.Env[launcher.RecoveryEnv]) }
	return r
}

// comeBack plays the reopened Claude Code: its SessionStart hook runs with the env it was given.
func (r *recLaunchRig) comeBack(t *testing.T, spec terminals.LaunchSpec, env string) {
	t.Helper()
	id := resumedID(spec.Argv)
	old, had := os.LookupEnv(launcher.RecoveryEnv)
	os.Setenv(launcher.RecoveryEnv, env)
	defer func() {
		if had {
			os.Setenv(launcher.RecoveryEnv, old)
		} else {
			os.Unsetenv(launcher.RecoveryEnv)
		}
	}()
	c := &cli{Env: clienv.Env{Dir: r.state, Out: io.Discard, Err: io.Discard}}
	watching.ResumeHint(&c.Env, strings.NewReader(`{"session_id":"`+id+`","source":"resume"}`))
	n := 0
	fmt.Sscanf(env, "%d:", &n)
	if claim, err := resumeall.LoadRecoveryClaim(c.SessionDir(n)); err == nil && claim.Registered {
		r.mu.Lock()
		r.watched[n] = true
		r.mu.Unlock()
	}
}

func (r *recLaunchRig) recovery() *cmdline.SessionRecovery {
	rec := cmdline.NewSessionRecovery(r.state, r.term)
	rec.Timeout = 300 * time.Millisecond
	rec.Poll = 5 * time.Millisecond
	if r.herdr != nil {
		rec.BackendFor = func(name string) (terminals.Backend, error) {
			if name == r.herdr.name {
				return r.herdr, nil
			}
			return nil, fmt.Errorf("%w: %s", terminals.ErrUnsupported, name)
		}
	}
	rec.Watched = func(n int) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.watched[n]
	}
	return rec
}

// recover claims session n with its owner gone and restores it.
func (r *recLaunchRig) recover(t *testing.T, n int) (resumeall.RecoveryResult, string) {
	t.Helper()
	checks := resumeall.RecoveryChecks{Owner: func(int) harnessrt.OwnerLive { return r.owner }, Terminal: resumeall.RecoveryTerminal(r.term)}
	claimed, release := resumeall.ClaimSessionRecovery(context.Background(), r.state, n, checks)
	if claimed.State != resumeall.RecoveryLaunchable {
		release()
		return claimed, ""
	}
	return r.recovery().RecoverSession(context.Background(), claimed, release)
}

func (r *recLaunchRig) saveRexSpace(t *testing.T, container string) {
	t.Helper()
	if err := terminals.SaveRexSpace(r.state, terminals.RexSpaceDest{Workspace: recWorkspace, Socket: "unix:///tmp/rex.sock", Session: container}); err != nil {
		t.Fatal(err)
	}
}

func (r *recLaunchRig) workspace(t *testing.T) workspaces.Workspace {
	t.Helper()
	w, err := workspaces.LoadIn(r.state, recWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// A dead dispatcher and a dead worker come back in tabs of the workspace's recorded Rex space,
// each on its own conversation, folder and channel; the workspace records where they run now.
func TestRecoverLaunchRestoresIntoTheRecordedRexSpace(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	r.saveRexSpace(t, "space-1")
	for _, n := range []int{3, 4} {
		if got, _ := r.recover(t, n); got.State != resumeall.RecoveryRestored {
			t.Fatalf("session %d: %+v", n, got)
		}
		noClaimFile(t, r.recoverRig, n)
	}
	for i, place := range r.term.places {
		if place.Container != "space-1" {
			t.Fatalf("launch %d in %q, want the recorded space-1", i, place.Container)
		}
		if spec := r.term.launches[i]; spec.Dir != r.project || !slices.Contains(spec.Argv, "--resume") {
			t.Fatalf("launch %d: %+v", i, spec)
		}
	}
	w := r.workspace(t)
	if w.DispatcherSession != 3 || w.Announcement != "announce@g.us" || w.DispatcherTerminal != "tab-1" || w.DispatcherPlace.Container != "space-1" {
		t.Fatalf("dispatcher record %+v", w)
	}
	if e := w.Workers[w.WorkerOf(4)]; e.Terminal != "tab-2" || e.Place.Container != "space-1" || e.Launch != "tok-4" {
		t.Fatalf("worker entry %+v", e)
	}
	for n, group := range map[int]string{3: "group-3@g.us", 4: "group-4@g.us"} {
		if got := strings.TrimSpace(statedir.SessionFile(r.c.SessionDir(n), "group")); got != group {
			t.Fatalf("session %d group %q, want %q", n, got, group)
		}
	}
}

// A restored agent that the backend started in another container, as a new window, is recorded
// there, so its checks look where it runs. The workspace's recorded space stays as it was.
func TestRecoverLaunchRecordsTheContainerTheBackendAnswers(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	r.saveRexSpace(t, "space-1")
	r.term.container = "space-window-9"
	for _, n := range []int{3, 4} {
		if got, _ := r.recover(t, n); got.State != resumeall.RecoveryRestored {
			t.Fatalf("session %d: %+v", n, got)
		}
	}
	w := r.workspace(t)
	if w.DispatcherPlace.Container != "space-window-9" || w.DispatcherPlace.Backend != "rex" || w.DispatcherPlace.Socket == "" {
		t.Fatalf("dispatcher place %+v, want the answered container with its other fields kept", w.DispatcherPlace)
	}
	if e := w.Workers[w.WorkerOf(4)]; e.Place.Container != "space-window-9" || e.Place.Backend != "rex" || e.Place.Socket == "" {
		t.Fatalf("worker place %+v, want the answered container with its other fields kept", e.Place)
	}
	if dest, err := terminals.LoadRexSpace(r.state, recWorkspace); err != nil || dest.Session != "space-1" {
		t.Fatalf("recorded space %+v, %v; want space-1", dest, err)
	}
}

// A recorded space Rex proves lost, or no recorded space at all, gets one new space, and that
// space becomes the workspace's record.
func TestRecoverLaunchReplacesALostOrMissingRexSpace(t *testing.T) {
	for name, saved := range map[string]bool{"lost": true, "missing": false} {
		t.Run(name, func(t *testing.T) {
			r := newRecLaunchRig(t, "rex", "rex")
			if saved {
				r.saveRexSpace(t, "space-1")
				r.term.lost = map[string]bool{"space-1": true}
			}
			for _, n := range []int{3, 4} {
				if got, _ := r.recover(t, n); got.State != resumeall.RecoveryRestored {
					t.Fatalf("session %d: %+v", n, got)
				}
			}
			dest, err := terminals.LoadRexSpace(r.state, recWorkspace)
			if err != nil || dest.Session != "space-new-1" {
				t.Fatalf("rex space %+v, %v; want space-new-1", dest, err)
			}
			if r.term.made != 1 {
				t.Fatalf("made %d spaces, want 1", r.term.made)
			}
		})
	}
}

// Recovering from another terminal moves the workspace to it and says so, while a live worker
// on the old backend keeps its own place so it stays manageable there.
func TestRecoverLaunchSwitchesTheWorkspaceBackend(t *testing.T) {
	r := newRecLaunchRig(t, "tmux", "rex")
	old := workspaces.TerminalPlace{Workspace: recWorkspace, Root: r.project, Backend: "tmux", Container: "walkie-old", Socket: "/tmp/tmux-501/default"}
	if err := terminals.SavePlaceIn(r.state, old); err != nil {
		t.Fatal(err)
	}
	got, transition := r.recover(t, 3)
	if got.State != resumeall.RecoveryRestored {
		t.Fatalf("result %+v", got)
	}
	if !strings.Contains(transition, "tmux") || !strings.Contains(transition, "rex") {
		t.Fatalf("transition %q names no old and new backend", transition)
	}
	w := r.workspace(t)
	if w.Backend != "rex" || w.DispatcherPlace.Backend != "rex" {
		t.Fatalf("workspace %+v", w)
	}
	e := w.Workers[w.WorkerOf(4)]
	if e.Backend != "tmux" || e.Place.Container != "walkie-old" || e.Terminal != "old-4" {
		t.Fatalf("live worker entry %+v; want it kept on tmux", e)
	}
}

// Only the claim's own harness can finish the binding. A harness that shows another claim never
// binds; the recovery stays pending with its terminal recorded, and a second run waits for that
// terminal instead of launching again.
func TestRecoverLaunchWaitsForTheVerifiedRegistration(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	r.saveRexSpace(t, "space-1")
	r.term.onLaunch = func(spec terminals.LaunchSpec) { r.comeBack(t, spec, "3:ffffffffffffffffffffffffffffffff") }
	got, _ := r.recover(t, 3)
	if got.State != resumeall.RecoveryPending || !strings.Contains(got.Reason, "tab-1") {
		t.Fatalf("result %+v, want pending naming tab-1", got)
	}
	claim := claimFile(t, r.recoverRig, 3)
	if claim.Registered || claim.Stage != resumeall.RecoveryLaunched || claim.Terminal != "tab-1" || claim.Place.Container != "space-1" {
		t.Fatalf("claim %+v", claim)
	}
	if w := r.workspace(t); w.DispatcherTerminal != "old-3" {
		t.Fatalf("dispatcher rebound to %q before it registered", w.DispatcherTerminal)
	}
	r.term.ready = true
	if again, _ := r.recover(t, 3); again.State != resumeall.RecoveryPending {
		t.Fatalf("second run %+v, want pending", again)
	}
	if r.term.launched() != 1 {
		t.Fatalf("launched %d times, want 1", r.term.launched())
	}
	// The registration comes late, and its harness runs: the next run reports it without a launch.
	r.comeBack(t, r.term.launches[0], claim.EnvValue())
	r.owner = harnessrt.OwnerAlive
	if late, _ := r.recover(t, 3); late.State != resumeall.RecoveryRunning || !late.Claim.Registered {
		t.Fatalf("late run %+v, want already running", late)
	}
	if r.term.launched() != 1 {
		t.Fatalf("launched %d times, want 1", r.term.launched())
	}
}

// The real registration wait is the managed launch's own 3 minutes.
func TestRecoverLaunchWaitsTheLaunchTimeout(t *testing.T) {
	if got := cmdline.NewSessionRecovery(t.TempDir(), &recoverTerm{name: "rex"}).Timeout; got != launcher.LaunchTimeout {
		t.Fatalf("timeout %s, want %s", got, launcher.LaunchTimeout)
	}
}

// A launch that may have started stays pending and is never tried again at once; one that
// surely started nothing fails and gives its claim back.
func TestRecoverLaunchFailures(t *testing.T) {
	t.Run("uncertain", func(t *testing.T) {
		r := newRecLaunchRig(t, "rex", "rex")
		r.saveRexSpace(t, "space-1")
		r.term.launchErr = fmt.Errorf("%w: no answer", terminals.ErrUncertain)
		if got, _ := r.recover(t, 3); got.State != resumeall.RecoveryPending {
			t.Fatalf("result %+v", got)
		}
		if claim := claimFile(t, r.recoverRig, 3); claim.Stage != resumeall.RecoveryLaunching {
			t.Fatalf("claim %+v", claim)
		}
		if again, _ := r.recover(t, 3); again.State != resumeall.RecoveryPending || r.term.launched() != 1 {
			t.Fatalf("second run %+v after %d launches", again, r.term.launched())
		}
	})
	t.Run("uncertain in a new window", func(t *testing.T) {
		r := newRecLaunchRig(t, "rex", "rex")
		r.saveRexSpace(t, "space-1")
		r.term.launchErr = fmt.Errorf("%w: no answer", terminals.ErrUncertain)
		r.term.container = "space-other"
		got, _ := r.recover(t, 3)
		if got.State != resumeall.RecoveryPending || !strings.Contains(got.Reason, "space-other") || strings.Contains(got.Reason, "space-1") {
			t.Fatalf("result %+v", got)
		}
		if claim := claimFile(t, r.recoverRig, 3); claim.Stage != resumeall.RecoveryLaunching || claim.Place.Container != "space-other" || claim.Terminal != "" {
			t.Fatalf("claim %+v", claim)
		}
	})
	t.Run("nothing started", func(t *testing.T) {
		r := newRecLaunchRig(t, "rex", "rex")
		r.saveRexSpace(t, "space-1")
		r.term.launchErr = errors.New("rex refused")
		if got, _ := r.recover(t, 3); got.State != resumeall.RecoveryFailed || !strings.Contains(got.Reason, "rex refused") {
			t.Fatalf("result %+v", got)
		}
		noClaimFile(t, r.recoverRig, 3)
	})
}

// A container record walkie cannot trust is refused before anything opens, and no binding moves.
func TestRecoverLaunchRefusesAForeignContainer(t *testing.T) {
	r := newRecLaunchRig(t, "tmux", "tmux")
	path, _ := terminals.PlacePathIn(r.state, recWorkspace)
	os.MkdirAll(filepath.Dir(path), 0o700)
	statedir.WriteFile(path, `{"workspace":"ws_ffffffffffffffff","backend":"tmux","container":"other"}`+"\n")
	before := r.workspace(t)
	got, _ := r.recover(t, 3)
	if got.State != resumeall.RecoveryFailed || r.term.launched() != 0 {
		t.Fatalf("result %+v after %d launches", got, r.term.launched())
	}
	if after := r.workspace(t); after.DispatcherTerminal != before.DispatcherTerminal || after.Backend != before.Backend {
		t.Fatalf("workspace changed: %+v", after)
	}
	noClaimFile(t, r.recoverRig, 3)
}

// Codex has no hook: its thread's writer lock proves the harness came back, then walkie resumes
// the session itself, which starts the detached watcher.
func TestRecoverLaunchHandsCodexToTheDetachedWatcher(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	r.saveRexSpace(t, "space-1")
	d := r.session(t, 6, "Codex", recCodexID)
	codexHome := filepath.Join(r.home, "codex-home")
	statedir.WriteFile(filepath.Join(d, "codex-home"), codexHome+"\n")
	r.history(t, "codex-home/sessions/2026/11/04/rollout-x-"+recCodexID+".jsonl")
	r.term.onLaunch = nil
	rec := r.recovery()
	rec.CodexAlive = func(home, thread string) (bool, error) {
		return home == codexHome && thread == recCodexID && r.term.launched() == 1, nil
	}
	var handed []int
	rec.Handoff = func(_ context.Context, n int, harness, id string) error {
		handed = append(handed, n)
		r.mu.Lock()
		r.watched[n] = harness == "Codex" && id == recCodexID
		r.mu.Unlock()
		return nil
	}
	checks := resumeall.RecoveryChecks{Owner: func(int) harnessrt.OwnerLive { return harnessrt.OwnerGone }, Terminal: resumeall.RecoveryTerminal(r.term)}
	claimed, release := resumeall.ClaimSessionRecovery(context.Background(), r.state, 6, checks)
	got, _ := rec.RecoverSession(context.Background(), claimed, release)
	if got.State != resumeall.RecoveryRestored || !slices.Equal(handed, []int{6}) {
		t.Fatalf("result %+v, handed %v", got, handed)
	}
	if env := r.term.launches[0].Env["CODEX_HOME"]; env != codexHome {
		t.Fatalf("CODEX_HOME %q", env)
	}
}

// OpenCode opens on its saved session, then walkie sends the plugin the claim as the launch
// command, the same way a managed launch starts it; no session is created.
func TestRecoverLaunchSendsOpencodeItsClaim(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	r.saveRexSpace(t, "space-1")
	r.session(t, 6, "OpenCode", recOcID)
	r.term.onLaunch = nil
	calls := fakeOpencodeAPI(t, map[string]string{
		"GET /api/session/" + recOcID:               `{"data":{"id":"` + recOcID + `"}}`,
		"POST /api/session/" + recOcID + "/command": `{}`,
	})
	rec := r.recovery()
	rec.Timeout = 50 * time.Millisecond
	checks := resumeall.RecoveryChecks{Owner: func(int) harnessrt.OwnerLive { return harnessrt.OwnerGone }, Terminal: resumeall.RecoveryTerminal(r.term)}
	claimed, release := resumeall.ClaimSessionRecovery(context.Background(), r.state, 6, checks)
	rec.RecoverSession(context.Background(), claimed, release)
	if !slices.Contains(*calls, "POST /api/session/"+recOcID+"/command") || slices.Contains(*calls, "POST /api/session") {
		t.Fatalf("opencode calls %q", *calls)
	}
}

// resume all runs inside some harness, here a Codex. A resume it runs for a recovered Codex
// session acts on that session's behalf, so it must not write its own process, pane or PATH
// onto the session: later stop and liveness checks would find the caller instead.
func TestRecoverLaunchResumeOnBehalfKeepsTheSessionRecords(t *testing.T) {
	dir := codexTestSession(t)
	d := filepath.Join(dir, "sessions", "1")
	saved := map[string]string{"harness-pid": `{"pid":9999990,"start":1}` + "\n", "path": "/saved/bin\n"}
	for name, data := range saved {
		statedir.WriteFile(filepath.Join(d, name), data)
	}
	os.Remove(filepath.Join(d, "pane"))
	at := time.Date(2026, 11, 5, 9, 30, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9600000, command: "/tmp/walkie.test", start: lstart(at)},
		9600000:     {ppid: 1, command: "codex --yolo", start: lstart(at)},
	})
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })
	if err := cmdline.ResumeAs(dir)(context.Background(), 1, "Codex", "thread-1"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	for name, data := range saved {
		if got := statedir.SessionFile(d, name); got != data {
			t.Fatalf("%s is %q, want it kept as %q", name, got, data)
		}
	}
	if _, err := os.Stat(filepath.Join(d, "pane")); !os.IsNotExist(err) {
		t.Fatalf("a pane was recorded for the caller: %v", err)
	}
}

// recoverHerdr is a Herdr TUI: a terminal backend that can also run a command in a recorded pane
// that holds only a shell. unreachable is a Herdr that does not answer.
type recoverHerdr struct {
	*recoverTerm
	pane        terminals.PaneIdle
	unreachable error
	ranIn       []string
	// asked is the place each pane check got, so a test can prove the saved place reached it.
	asked []workspaces.TerminalPlace
}

func (f *recoverHerdr) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if f.unreachable != nil {
		return workspaces.TerminalPlace{}, f.unreachable
	}
	return f.recoverTerm.Ensure(ctx, place)
}

func (f *recoverHerdr) IdlePane(_ context.Context, place workspaces.TerminalPlace, _ string) (terminals.PaneIdle, error) {
	f.asked = append(f.asked, place)
	if f.unreachable != nil {
		return 0, f.unreachable
	}
	return f.pane, nil
}

func (f *recoverHerdr) RunIn(_ context.Context, place workspaces.TerminalPlace, pane string, spec terminals.LaunchSpec) (terminals.LaunchResult, error) {
	f.ranIn = append(f.ranIn, pane)
	if f.onLaunch != nil {
		f.onLaunch(spec)
	}
	return terminals.LaunchResult{Container: place.Container, Terminal: pane, State: terminals.LaunchStarted}, nil
}

// herdrRig is the launch rig with worker #4 recorded in a Herdr TUI workspace while the user
// now runs resume all from Rex.
func herdrRig(t *testing.T, workspaceBackend string) (*recLaunchRig, *recoverHerdr) {
	t.Helper()
	r := newRecLaunchRig(t, workspaceBackend, "rex")
	herd := &recoverHerdr{recoverTerm: &recoverTerm{name: "herdr", onLaunch: r.term.onLaunch}}
	r.herdr = herd
	place := workspaces.TerminalPlace{Workspace: recWorkspace, Root: r.project, Backend: "herdr", Container: "hw-1"}
	if _, err := workspaces.Update(r.state, recWorkspace, func(w *workspaces.Workspace) {
		w.Workers = []workspaces.WorkerEntry{{Launch: "tok-4", Session: 4, Terminal: "p-4", Stage: "registered", Harness: "Claude Code", Place: place}}
		if workspaceBackend != "herdr" {
			w.Workers[0].Backend = "herdr"
		}
	}); err != nil {
		t.Fatal(err)
	}
	return r, herd
}

// A session that ran in Herdr TUI comes back in that Herdr, not in the caller's Rex: in its own
// pane when that pane only holds a shell, in a new tab of its Herdr workspace when the pane is
// busy or lost, and in a new Herdr workspace when that is gone too.
func TestRecoverLaunchKeepsTheSavedHerdrDestination(t *testing.T) {
	cases := []struct {
		name      string
		pane      terminals.PaneIdle
		lost      bool
		ranIn     int
		tab       string
		container string
	}{
		{"shell pane", terminals.PaneShell, false, 1, "", "hw-1"},
		{"busy pane", terminals.PaneBusy, false, 0, "hw-1", "hw-1"},
		{"lost pane", terminals.PaneLost, false, 0, "hw-1", "hw-1"},
		{"lost workspace", terminals.PaneLost, true, 0, "space-new-1", "space-new-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, herd := herdrRig(t, "herdr")
			herd.pane = tc.pane
			if tc.lost {
				herd.lost = map[string]bool{"hw-1": true}
			}
			got, moved := r.recover(t, 4)
			if got.State != resumeall.RecoveryRestored || moved != "" {
				t.Fatalf("result %+v, moved %q", got, moved)
			}
			if r.term.launched() != 0 || len(herd.ranIn) != tc.ranIn {
				t.Fatalf("rex launched %d, herdr ran in %v", r.term.launched(), herd.ranIn)
			}
			if tc.tab != "" && (herd.launched() != 1 || herd.places[0].Container != tc.tab) {
				t.Fatalf("herdr tabs %d in %+v, want one in %s", herd.launched(), herd.places, tc.tab)
			}
			w := r.workspace(t)
			e := w.Workers[w.WorkerOf(4)]
			if w.Backend != "herdr" || e.Place.Backend != "herdr" || e.Place.Container != tc.container {
				t.Fatalf("workspace backend %q, worker entry %+v", w.Backend, e)
			}
		})
	}
}

// A Herdr that does not answer leaves the session pending and opens nothing anywhere.
func TestRecoverLaunchLeavesAnUnreachableHerdrPending(t *testing.T) {
	r, herd := herdrRig(t, "herdr")
	herd.unreachable = errors.New("herdr: connection refused")
	got, _ := r.recover(t, 4)
	if got.State != resumeall.RecoveryPending || !strings.Contains(got.Reason, "Herdr") || r.term.launched()+herd.launched()+len(herd.ranIn) != 0 {
		t.Fatalf("result %+v", got)
	}
}

// Recovering one session in its saved Herdr does not move the workspace's own backend.
func TestRecoverLaunchHerdrKeepsTheWorkspaceDefault(t *testing.T) {
	r, herd := herdrRig(t, "rex")
	r.saveRexSpace(t, "space-1")
	herd.pane = terminals.PaneShell
	got, moved := r.recover(t, 4)
	if got.State != resumeall.RecoveryRestored || moved != "" {
		t.Fatalf("result %+v, moved %q", got, moved)
	}
	w := r.workspace(t)
	if e := w.Workers[w.WorkerOf(4)]; w.Backend != "rex" || e.Backend != "herdr" {
		t.Fatalf("workspace backend %q, worker backend %q", w.Backend, e.Backend)
	}
}

// A destination this build cannot run, like a future native app, fails by name and is never
// moved to the caller's terminal.
func TestRecoverLaunchRefusesAnUnknownSavedBackend(t *testing.T) {
	r, _ := herdrRig(t, "herdr")
	workspaces.Update(r.state, recWorkspace, func(w *workspaces.Workspace) {
		w.Workers[0].Backend, w.Workers[0].Place.Backend = "orca", "orca"
	})
	got, _ := r.recover(t, 4)
	if got.State != resumeall.RecoveryFailed || !strings.Contains(got.Reason, "orca") || r.term.launched() != 0 {
		t.Fatalf("result %+v after %d launches", got, r.term.launched())
	}
}

// resumedID is the conversation id a recovery argv names: the word after --resume, since a
// prompt may follow it.
func resumedID(argv []string) string {
	if i := slices.Index(argv, "--resume"); i >= 0 && i+1 < len(argv) {
		return argv[i+1]
	}
	return argv[len(argv)-1]
}

// claimFile reads the claim saved on session n, failing the test when there is none.
func claimFile(t *testing.T, r *recoverRig, n int) resumeall.RecoveryClaim {
	t.Helper()
	claim, err := resumeall.LoadRecoveryClaim(r.c.SessionDir(n))
	if err != nil {
		t.Fatalf("session #%d claim: %v", n, err)
	}
	return claim
}

func noClaimFile(t *testing.T, r *recoverRig, n int) {
	t.Helper()
	if _, err := os.Stat(resumeall.RecoveryClaimPath(r.c.SessionDir(n))); !os.IsNotExist(err) {
		t.Fatalf("session #%d has a claim file (%v); want none", n, err)
	}
}
