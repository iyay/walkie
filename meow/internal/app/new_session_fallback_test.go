package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// fallbackRig is a /new session in a By project workspace whose agent's terminal is not known:
// a tmux pane record with no pane id, a tmux container on record, and a fake tmux that records
// each launch. The old watcher runs as pid 9800010; every stop and launch goes into steps, in
// order.
type fallbackRig struct {
	*newCatch
	rec    *launchRecorder
	steps  []string
	killed []int
}

const fallbackWS = "ws_ab12cd34ef56ab78"

func newFallbackRig(t *testing.T) *fallbackRig {
	t.Helper()
	nc := newCatchFixture(t)
	fr := &fallbackRig{newCatch: nc, rec: &launchRecorder{}}
	d := filepath.Join(nc.dir, "sessions", "1")
	// The agent ran in tmux, but its pane is gone, so walkie cannot type into it.
	statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"tmux"}`+"\n")
	root := t.TempDir()
	if err := workspaces.SaveIn(nc.dir, workspaces.Workspace{ID: fallbackWS, Root: root, Name: "work", Kind: "dir", Dispatcher: "Claude Code", Backend: "tmux", Stage: wsops.StageAnnouncement, Groups: []string{nc.group}}); err != nil {
		t.Fatal(err)
	}
	if err := terminals.SavePlaceIn(nc.dir, workspaces.TerminalPlace{Workspace: fallbackWS, Root: root, Backend: "tmux", Container: "walkie-ab12"}); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, workspaces.File), fallbackWS+"\n")
	statedir.WriteFile(filepath.Join(d, statedir.RoleFile), "worker\n")
	statedir.WriteFile(filepath.Join(d, "watch.pid"), "9800010\n")
	fr.rec.onLaunch = func(terminals.LaunchSpec) { fr.steps = append(fr.steps, "launch") }
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return fr.rec }
	oldKiller := platform.PIDKillerFor
	platform.PIDKillerFor = func() platform.PIDKiller {
		return platform.PIDKiller{
			Command: func(pid int) string {
				if pid == 9800010 {
					return "walkie watch 1"
				}
				return ""
			},
			Kill: func(pid int) error {
				fr.killed = append(fr.killed, pid)
				fr.steps = append(fr.steps, "stop watcher")
				return nil
			},
		}
	}
	t.Cleanup(func() { terminals.Factories["tmux"], platform.PIDKillerFor = old, oldKiller })
	// The launched agent is pid 101 in the fake tmux; give it a start time to record.
	at := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		9800002: {ppid: 9800003, command: "claude", start: lstart(at)},
		9800003: {ppid: 1, command: "-zsh", start: lstart(at)},
		101:     {ppid: 1, command: "claude", start: lstart(at)},
	})
	return fr
}

// With no known terminal in By project, /new first starts a new agent of the same harness
// bound to the session and proves its process. Only then does it stop the old watcher, telling
// it why, and record the new agent as the session's harness process. Only the watcher is ever
// signalled, never the old agent.
func TestNewWithNoPaneInByProjectLaunchesABoundAgent(t *testing.T) {
	fr := newFallbackRig(t)
	d := filepath.Join(fr.dir, "sessions", "1")
	var markAtStop string
	kill := platform.PIDKillerFor().Kill
	oldKiller := platform.PIDKillerFor
	platform.PIDKillerFor = func() platform.PIDKiller {
		k := oldKiller()
		k.Kill = func(pid int) error {
			markAtStop = statedir.SessionFile(d, clienv.MoveMarkName)
			return kill(pid)
		}
		return k
	}
	t.Cleanup(func() { platform.PIDKillerFor = oldKiller })
	fr.send("/new")
	if strings.Join(fr.steps, ", ") != "launch, stop watcher" {
		t.Fatalf("steps %q, want the launch proved before the watcher stops", fr.steps)
	}
	if want := "9800010\nWATCHER STOPPED: /new moved session #1 to a new agent\n"; markAtStop != want {
		t.Fatalf("mark at the stop %q, want %q", markAtStop, want)
	}
	if len(fr.rec.launched) != 1 {
		t.Fatalf("launches %d, want 1", len(fr.rec.launched))
	}
	env := fr.rec.launched[0].Env
	if env["WALKIE_SESSION"] != "1" || env["WALKIE_WORKSPACE"] != fallbackWS || env["WALKIE_ROLE"] != "worker" || env["WALKIE_HARNESS"] != "Claude Code" {
		t.Fatalf("launch env %v", env)
	}
	rec, ok := ownership.SessionHarnessPID(filepath.Join(fr.dir, "sessions", "1"))
	if !ok || rec.Pid != 101 {
		t.Fatalf("harness-pid %+v, %v; want the launched agent 101", rec, ok)
	}
	if len(fr.killed) != 1 || fr.killed[0] != 9800010 {
		t.Fatalf("signalled %v, want only the watcher", fr.killed)
	}
}

// unprovedTmux is a tmux whose launch answers with a fixed result, so a test can make a launch
// that fails, or that opens a pane walkie cannot prove.
type unprovedTmux struct {
	*launchRecorder
	res terminals.LaunchResult
	err error
}

func (u *unprovedTmux) Launch(ctx context.Context, place workspaces.TerminalPlace, spec terminals.LaunchSpec) (terminals.LaunchResult, error) {
	u.launchRecorder.Launch(ctx, place, spec)
	return u.res, u.err
}

// No /new stops the watcher or moves the session before the new agent's process is proved. A
// launch that made a pane it cannot prove names that pane, so the user can close it.
func TestNewFallbackStopsNothingUntilTheAgentIsProved(t *testing.T) {
	for _, c := range []struct {
		name  string
		res   terminals.LaunchResult
		err   error
		named string
	}{
		{"the launch fails and makes nothing", terminals.LaunchResult{}, errors.New("harness refused to start"), ""},
		{"the launch is uncertain", terminals.LaunchResult{Container: "walkie-ab12", Terminal: "%7", State: terminals.LaunchUncertain}, terminals.ErrUncertain, "%7"},
		{"the pane has no pid", terminals.LaunchResult{Container: "walkie-ab12", Terminal: "%7", State: terminals.LaunchStarted}, nil, "%7"},
		{"the pid has no start time", terminals.LaunchResult{Container: "walkie-ab12", Terminal: "%7", PID: 9800077, State: terminals.LaunchStarted}, nil, "%7"},
		// A Ghostty terminal id is 36 letters long. The reply is cut to fit a chat line, and the cut must not land in the id.
		{"a long id and no pid", terminals.LaunchResult{Container: "tab-group-1a", Terminal: ghosttyTabID, State: terminals.LaunchStarted}, nil, ghosttyTabID},
		{"a long id after a long cause", terminals.LaunchResult{Container: "tab-group-1a", Terminal: ghosttyTabID, State: terminals.LaunchUncertain},
			fmt.Errorf("%w: %s", terminals.ErrUncertain, strings.Repeat("the app gave no answer in time; ", 8)), ghosttyTabID},
		// A Rex block id is the longest id a backend gives.
		{"a Rex block id and no pid", terminals.LaunchResult{Terminal: "block:0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", State: terminals.LaunchStarted}, nil, "block:0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fr := newFallbackRig(t)
			u := &unprovedTmux{launchRecorder: fr.rec, res: c.res, err: c.err}
			terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return u }
			d := filepath.Join(fr.dir, "sessions", "1")
			before := statedir.SessionFile(d, "harness-pid")
			fr.send("/new")
			if len(fr.rec.launched) != 1 {
				t.Fatalf("launches %d, want 1", len(fr.rec.launched))
			}
			if len(fr.killed) != 0 {
				t.Fatalf("signalled %v, want the old watcher left running", fr.killed)
			}
			if got := statedir.SessionFile(d, "harness-pid"); got != before {
				t.Fatalf("harness-pid %q, want it unchanged %q", got, before)
			}
			if statedir.FileExists(filepath.Join(d, clienv.MoveMarkName)) {
				t.Fatal("a stop mark was left for a watcher that was never stopped")
			}
			r := fr.replies()
			want := 1
			if c.named != "" {
				want = 2
			}
			if len(r) != want || !strings.Contains(r[0], "could not start a new agent") {
				t.Fatalf("replies %q, want a failure reply and, for a pane left behind, a line that names it", r)
			}
			// The pane has a line of its own, whole, with no cut anywhere in it.
			if c.named != "" && (!strings.Contains(r[1], "Close "+c.named+" if a new agent runs there.") || strings.Contains(r[1], "…")) {
				t.Fatalf("reply %q does not name the whole pane %s", r[1], c.named)
			}
		})
	}
}

// placeRecorder is a terminal that notes the place of each launch. It answers with its real
// backend name, since the place chooser treats Rex by name.
type placeRecorder struct {
	*launchRecorder
	name   string
	places []workspaces.TerminalPlace
	// late is a terminal whose launch answers before the agent runs, as a Ghostty tab does. Its
	// launch gives no pid; front is the pid it finds in front of the new tab afterwards, and
	// asked are the programs it was told to wait for.
	late  bool
	front int
	asked [][]string
}

func (p *placeRecorder) Name() string { return p.name }

func (p *placeRecorder) Launch(ctx context.Context, place workspaces.TerminalPlace, spec terminals.LaunchSpec) (terminals.LaunchResult, error) {
	p.places = append(p.places, place)
	res, err := p.launchRecorder.Launch(ctx, place, spec)
	if p.late {
		res.PID = 0
	}
	return res, err
}

func (p *placeRecorder) LaunchedPID(_ context.Context, _ terminals.LaunchResult, programs []string) int {
	p.asked = append(p.asked, programs)
	return p.front
}

// ownGhosttyPane gives the session a Ghostty tab that still shows its agent in front, so walkie
// can prove the pane. It works on macOS only: Ghostty cannot be asked anywhere else.
func ownGhosttyPane(t *testing.T, fr *fallbackRig) {
	t.Helper()
	d := filepath.Join(fr.dir, "sessions", "1")
	agent, err := ownership.Of(9800002)
	if err != nil {
		t.Fatal(err)
	}
	record, _ := json.Marshal(agent)
	statedir.WriteFile(filepath.Join(d, "harness-pid"), string(record)+"\n")
	statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"ghostty","pane":"`+ghosttyTabID+`","window":"tab-group-1a","term_program":"ghostty"}`+"\n")
	base := terminals.RealTermRun
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		if argv[0] == "osascript" && strings.Contains(argv[len(argv)-1], "pid of terminal id") {
			return "9800002\n", nil
		}
		return base(ctx, argv, dir)
	}
	t.Cleanup(func() { terminals.RealTermRun = base })
}

// fakeBackends puts a placeRecorder in for every terminal the fallback may use, so no test
// reaches a real terminal app.
func fakeBackends(t *testing.T) map[string]*placeRecorder {
	t.Helper()
	fakes := map[string]*placeRecorder{}
	for _, name := range []string{"tmux", "rex", "herdr", "herdr-app", "terminal", "ghostty"} {
		p := &placeRecorder{launchRecorder: &launchRecorder{}, name: name}
		fakes[name] = p
		old, had := terminals.Factories[name]
		terminals.Factories[name] = func(terminals.TermRun) terminals.Backend { return p }
		t.Cleanup(func() {
			if had {
				terminals.Factories[name] = old
			} else {
				delete(terminals.Factories, name)
			}
		})
	}
	return fakes
}

// The new agent opens in the same kind of terminal as the old one, at the place the workspace
// saved for it, and a tmux attach tab opens only for tmux.
func TestNewFallbackLaunchesInThePanesKindOfTerminal(t *testing.T) {
	const rexSession = "session:0a1b2c3d-aaaa-7bbb-8ccc-ddddeeeeffff"
	for _, c := range []struct {
		backend, container string
		save               func(t *testing.T, dir, root string)
	}{
		{"tmux", "walkie-ab12", func(*testing.T, string, string) {}},
		{"rex", rexSession, func(t *testing.T, dir, _ string) {
			if err := terminals.SaveRexSpace(dir, terminals.RexSpaceDest{Workspace: fallbackWS, Socket: "unix:///tmp/rex.sock", Program: "/Apps/rex", Session: rexSession}); err != nil {
				t.Fatal(err)
			}
		}},
		{"herdr", "herdr-ws-1", func(t *testing.T, dir, root string) {
			if err := terminals.SavePlaceFor(dir, workspaces.TerminalPlace{Workspace: fallbackWS, Root: root, Backend: "herdr", Container: "herdr-ws-1"}, "tmux"); err != nil {
				t.Fatal(err)
			}
		}},
		{"herdr-app", "space-1", func(t *testing.T, dir, root string) {
			if err := terminals.SavePlaceFor(dir, workspaces.TerminalPlace{Workspace: fallbackWS, Root: root, Backend: "herdr-app", Container: "space-1"}, "tmux"); err != nil {
				t.Fatal(err)
			}
		}},
		{"ghostty", "tab-group-1a", func(t *testing.T, dir, root string) {
			if err := terminals.SavePlaceFor(dir, workspaces.TerminalPlace{Workspace: fallbackWS, Root: root, Backend: "ghostty", Container: "tab-group-1a"}, "tmux"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		// front is the pid a Ghostty tab shows in front once the launch has answered. owned is a
		// session whose own Ghostty tab walkie can still prove.
		type variant struct {
			name  string
			front int
			owned bool
		}
		runs := []variant{{c.backend, 101, false}}
		if c.backend == "ghostty" {
			runs = append(runs, variant{"ghostty, the new tab stays a shell", 0, false})
			if runtime.GOOS == "darwin" {
				runs = append(runs, variant{"ghostty, a pane walkie can prove", 101, true})
			}
		}
		for _, v := range runs {
			t.Run(v.name, func(t *testing.T) {
				fr := newFallbackRig(t)
				fakes := fakeBackends(t)
				fakes["ghostty"].late, fakes["ghostty"].front = true, v.front
				w, err := workspaces.LoadIn(fr.dir, fallbackWS)
				if err != nil {
					t.Fatal(err)
				}
				c.save(t, fr.dir, w.Root)
				// With Rex known, an attach tab is a call walkie makes, so the test can see it.
				if err := terminals.SaveRexServer(fr.dir, terminals.RexServer{Socket: "unix:///tmp/rex.sock", Program: "/Apps/rex"}); err != nil {
					t.Fatal(err)
				}
				d := filepath.Join(fr.dir, "sessions", "1")
				statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"`+c.backend+`","term_program":"rex"}`+"\n")
				if v.owned {
					ownGhosttyPane(t, fr)
				}
				before, _ := ownership.SessionHarnessPID(d)
				fr.send("/new")
				for name, f := range fakes {
					want := 0
					if name == c.backend {
						want = 1
					}
					if len(f.places) != want {
						t.Fatalf("%s launches %d, want %d; replies %q", name, len(f.places), want, fr.replies())
					}
				}
				if got := fakes[c.backend].places[0]; got.Backend != c.backend || got.Container != c.container {
					t.Fatalf("launched at %+v, want %s %s", got, c.backend, c.container)
				}
				attached := false
				for _, argv := range fr.typed {
					if slices.Contains(argv, "attach") {
						attached = true
					}
				}
				if attached != (c.backend == "tmux") {
					t.Fatalf("attach tab opened %v for %s; calls %q", attached, c.backend, fr.typed)
				}
				if c.backend != "ghostty" {
					return
				}
				// Nothing is ever typed into a Ghostty tab, and the launch is asked for the harness's own program.
				if g := fakes["ghostty"]; len(fr.typed) != 0 || len(g.asked) != 1 || !slices.Equal(g.asked[0], []string{"claude"}) {
					t.Fatalf("typed %q, asked for %q; want nothing typed and one ask for claude", fr.typed, g.asked)
				}
				now, _ := ownership.SessionHarnessPID(d)
				if v.front != 0 {
					if now.Pid != 101 || len(fr.killed) != 1 || fr.killed[0] != 9800010 {
						t.Fatalf("harness-pid %+v, signalled %v; want the new agent 101 on record and only the watcher stopped", now, fr.killed)
					}
					return
				}
				// A tab that never shows the agent moves nothing, and the reply names that tab.
				if now != before || len(fr.killed) != 0 {
					t.Fatalf("harness-pid %+v, was %+v, signalled %v; want nothing moved", now, before, fr.killed)
				}
				if r := fr.replies(); len(r) != 2 || !strings.Contains(r[0], "could not start a new agent") || !strings.Contains(r[1], "Close term-1 if a new agent runs there.") {
					t.Fatalf("replies %q, want a failure reply and a line that names the tab term-1", r)
				}
			})
		}
	}
}

// A terminal the fallback cannot start an agent in, or one the workspace has no place saved for,
// gets a refusal: no launch, no new container, and the old watcher keeps running.
func TestNewFallbackRefusesATerminalItCannotUse(t *testing.T) {
	for _, c := range []struct{ name, pane string }{
		{"no pane record", ""},
		{"a pane with no backend, like a desktop app", `{"term_program":"Claude"}`},
		{"herdr with no saved place", `{"backend":"herdr"}`},
		{"herdr-app with no saved place", `{"backend":"herdr-app"}`},
		{"ghostty with no saved place", `{"backend":"ghostty"}`},
		{"rex with no saved Rex space", `{"backend":"rex"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			fr := newFallbackRig(t)
			fakes := fakeBackends(t)
			d := filepath.Join(fr.dir, "sessions", "1")
			os.Remove(filepath.Join(d, "pane"))
			if c.pane != "" {
				statedir.WriteFile(filepath.Join(d, "pane"), c.pane+"\n")
			}
			before := statedir.SessionFile(d, "harness-pid")
			fr.send("/new")
			for name, f := range fakes {
				if len(f.places) != 0 || f.ensured != 0 {
					t.Fatalf("%s: launches %d, ensures %d, want none", name, len(f.places), f.ensured)
				}
			}
			if len(fr.killed) != 0 || statedir.SessionFile(d, "harness-pid") != before {
				t.Fatalf("signalled %v, harness-pid %q; want nothing moved", fr.killed, statedir.SessionFile(d, "harness-pid"))
			}
			if r := fr.replies(); len(r) != 1 || !strings.Contains(r[0], "/new:") {
				t.Fatalf("replies %q, want one refusal", r)
			}
		})
	}
}

// healingTmux is a tmux whose recorded session is gone: Ensure answers with a new container,
// or with an error. It notes which container it was asked about and whether the workspace
// launch lock was held while it ran.
type healingTmux struct {
	*launchRecorder
	dir       string
	next      string
	err       error
	asked     []string
	lockHeld  bool
	lockProbe error
}

func (h *healingTmux) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	h.asked = append(h.asked, place.Container)
	// A second hold on the lock file must be refused while the fallback holds the first.
	if path, err := workspaces.PathIn(h.dir, place.Workspace); err == nil {
		f, err := os.OpenFile(path+".launch.lock", os.O_RDWR, 0600)
		if err == nil {
			defer f.Close()
			h.lockProbe = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			h.lockHeld = h.lockProbe == syscall.EWOULDBLOCK
		}
	}
	if h.err != nil {
		return workspaces.TerminalPlace{}, h.err
	}
	place.Container = h.next
	return place, nil
}

func healingRig(t *testing.T) (*fallbackRig, *healingTmux) {
	t.Helper()
	fr := newFallbackRig(t)
	h := &healingTmux{launchRecorder: fr.rec, dir: fr.dir, next: "walkie-new1"}
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return h }
	return fr, h
}

// When the recorded tmux session is gone, Ensure makes a new one. The fallback must save it
// under the launch lock, so the next /new finds it instead of making yet another session.
func TestNewFallbackSavesTheContainerEnsureReturns(t *testing.T) {
	fr, h := healingRig(t)
	// The second launch is pid 102 in the fake tmux.
	at := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		101: {ppid: 1, command: "claude", start: lstart(at)},
		102: {ppid: 1, command: "claude", start: lstart(at)},
	})
	d := filepath.Join(fr.dir, "sessions", "1")
	if _, _, err := wsops.LaunchFallback(context.Background(), fr.s.dir, 1, d, fallbackWS, "Claude Code"); err != nil {
		t.Fatal(err)
	}
	place, err := terminals.LoadPlaceIn(fr.dir, fallbackWS)
	if err != nil || place.Container != "walkie-new1" {
		t.Fatalf("saved place %+v, %v; want container walkie-new1", place, err)
	}
	if !h.lockHeld {
		t.Fatalf("the workspace launch lock was not held during Ensure (probe %v)", h.lockProbe)
	}
	if _, _, err := wsops.LaunchFallback(context.Background(), fr.s.dir, 1, d, fallbackWS, "Claude Code"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"walkie-ab12", "walkie-new1"}; !slices.Equal(h.asked, want) {
		t.Fatalf("Ensure was asked about %q, want %q", h.asked, want)
	}
	// The lock is let go after the fallback, so the next launch does not hang.
	unlock, err := wsops.LockWorkspaceLaunch(context.Background(), fr.dir, fallbackWS)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

// An Ensure that fails comes back as the error, no agent starts, and the record stays as it was.
func TestNewFallbackKeepsTheRecordWhenEnsureFails(t *testing.T) {
	fr, h := healingRig(t)
	h.err = errors.New("tmux server did not answer")
	d := filepath.Join(fr.dir, "sessions", "1")
	_, _, err := wsops.LaunchFallback(context.Background(), fr.s.dir, 1, d, fallbackWS, "Claude Code")
	if err == nil || !strings.Contains(err.Error(), "tmux server did not answer") {
		t.Fatalf("error %v, want the Ensure error", err)
	}
	place, lerr := terminals.LoadPlaceIn(fr.dir, fallbackWS)
	if lerr != nil || place.Container != "walkie-ab12" {
		t.Fatalf("record %+v, %v; want container walkie-ab12 unchanged", place, lerr)
	}
	if len(fr.rec.launched) != 0 {
		t.Fatalf("launches %d, want none", len(fr.rec.launched))
	}
}

// In Simple there is no workspace to start an agent in: one reply, no launch. A Ghostty tab
// walkie can prove gets the words of every pane it cannot read, and nothing is typed into it.
func TestNewWithNoPaneInSimpleLaunchesNothing(t *testing.T) {
	for _, c := range []struct {
		name, reply string
		ghostty     bool
	}{
		{"no pane walkie can prove", "cannot do it here", false},
		{"a Ghostty tab walkie can prove", "cannot read a ghostty pane", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.ghostty && runtime.GOOS != "darwin" {
				t.Skip("Ghostty can only be asked on macOS")
			}
			fr := newFallbackRig(t)
			fakes := fakeBackends(t)
			// Simple has no workspace: the session names none and no record holds its group.
			os.Remove(filepath.Join(fr.dir, "sessions", "1", workspaces.File))
			if p, err := workspaces.PathIn(fr.dir, fallbackWS); err != nil || os.Remove(p) != nil {
				t.Fatalf("cannot drop the workspace record %q: %v", p, err)
			}
			if c.ghostty {
				ownGhosttyPane(t, fr)
			}
			fr.send("/new")
			launched := len(fr.rec.launched)
			for _, f := range fakes {
				launched += len(f.places)
			}
			if launched != 0 || len(fr.killed) != 0 || len(fr.typed) != 0 {
				t.Fatalf("launched %d, signalled %v, typed %q; want nothing", launched, fr.killed, fr.typed)
			}
			if r := fr.replies(); len(r) != 1 || !strings.Contains(r[0], c.reply) {
				t.Fatalf("replies %q, want one that holds %q", r, c.reply)
			}
		})
	}
}

// startBound runs walkie start for the new agent with WALKIE_SESSION set, as the launch gives
// it, from a process whose harness is claude at pid.
func startBound(t *testing.T, dir string, pid int, session string) (int, string) {
	t.Helper()
	at := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9500000, command: "/tmp/walkie.test", start: lstart(at)},
		9500000:     {ppid: pid, command: "/bin/zsh -c walkie start", start: lstart(at)},
		pid:         {ppid: 1, command: "claude", start: lstart(at)},
	})
	t.Setenv("WALKIE_SESSION", session)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	code, out, _ := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "fresh")
	return code, strings.TrimSpace(out)
}

// boundSession is session #1 waiting for its fallback agent: its harness process is the
// launched pid 101.
func boundSession(t *testing.T) string {
	t.Helper()
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "work")
	group := makeGroup(t, s, "#1 • work")
	liveSession(t, dir, 1, group)
	d := filepath.Join(dir, "sessions", "1")
	at := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "old\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":101,"start":`+strconv.FormatInt(at.Unix(), 10)+"}\n")
	return dir
}

// The launched agent's own start binds to the session with its new id, when its process is the
// one the launch recorded.
func TestStartWithWalkieSessionBindsTheLaunchedAgent(t *testing.T) {
	dir := boundSession(t)
	code, out := startBound(t, dir, 101, "1")
	if code != 0 || out != "1" {
		t.Fatalf("start exit %d, printed %q; want session 1", code, out)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness-id")); got != "fresh" {
		t.Fatalf("harness-id %q, want fresh", got)
	}
}

// Any other process with WALKIE_SESSION set starts as usual, here with the list of the two
// stopped sessions, and leaves the session alone.
func TestStartWithWalkieSessionFromAnotherProcessStartsAsUsual(t *testing.T) {
	dir := boundSession(t)
	// A second stopped session makes the usual start list both rather than take one back.
	d := filepath.Join(dir, "sessions", "2")
	liveSession(t, dir, 2, "120363000000000077@g.us")
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "older\n")
	// Both sessions started in this folder, so with no workspace both are candidates here.
	cwd, _ := os.Getwd()
	for _, n := range []string{"1", "2"} {
		statedir.WriteFile(filepath.Join(dir, "sessions", n, "start-dir"), cwd+"\n")
	}
	code, out := startBound(t, dir, 202, "1")
	if code != 3 || !strings.HasPrefix(out, "REUSE AVAILABLE") {
		t.Fatalf("start exit %d, printed %q; want the usual reuse offer", code, out)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness-id")); got != "old" {
		t.Fatalf("session 1 moved to %q", got)
	}
}

// attachRun records each command openAttach runs, and fails them all when fail is set.
type attachRun struct {
	calls [][]string
	fail  error
}

func (a *attachRun) run(_ context.Context, argv []string, _ string) (string, error) {
	a.calls = append(a.calls, argv)
	return `{"session_id":"s1"}`, a.fail
}

var attachRex = terminals.RexServer{Socket: "unix:///tmp/rex.sock", Program: "/Apps/Rex Server.app/rex"}

// The recorded terminal app picks how the new agent is shown. Rex and Terminal.app open a tab
// running tmux attach on the agent's pane; the target arrives unchanged, spaces and quotes too.
func TestOpenAttachOpensATabInTheUsersTerminal(t *testing.T) {
	const target = `walkie-ab12:it's "my" agent`
	t.Run("rex", func(t *testing.T) {
		a := &attachRun{}
		cmd, err := openAttach(context.Background(), a.run, "rex", attachRex, "", target)
		want := []string{attachRex.Program, "--autostart=false", "-S", attachRex.Socket, "new", "walkie-attach", "--json", "--", "tmux", "-u", "attach", "-t", target}
		if err != nil || cmd != "" || len(a.calls) != 1 || !slices.Equal(a.calls[0], want) {
			t.Fatalf("cmd %q, err %v, calls %q", cmd, err, a.calls)
		}
	})
	t.Run("Apple_Terminal", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("Terminal.app is only on macOS")
		}
		a := &attachRun{}
		cmd, err := openAttach(context.Background(), a.run, "Apple_Terminal", attachRex, "", target)
		if err != nil || cmd != "" || len(a.calls) != 1 || a.calls[0][0] != "osascript" ||
			!strings.Contains(a.calls[0][2], `do script "'tmux' '-u' 'attach' '-t' 'walkie-ab12:it'\\''s \"my\" agent'"`) {
			t.Fatalf("cmd %q, err %v, calls %q", cmd, err, a.calls)
		}
	})
	t.Run("ghostty", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("Ghostty can only be scripted on macOS")
		}
		a := &attachRun{}
		cmd, err := openAttach(context.Background(), a.run, "ghostty", attachRex, "", target)
		if err != nil || cmd != "" || len(a.calls) != 1 || a.calls[0][0] != "osascript" ||
			!strings.Contains(a.calls[0][2], `tell application "Ghostty"`) || !strings.Contains(a.calls[0][2], "new tab in front window with configuration cfg") ||
			!strings.Contains(a.calls[0][2], `set initial input of cfg to "'tmux' '-u' 'attach' '-t' 'walkie-ab12:it'\\''s \"my\" agent'" & linefeed`) {
			t.Fatalf("cmd %q, err %v, calls %q", cmd, err, a.calls)
		}
	})
}

// Any other terminal, no terminal on record, or a tab that does not open gives back the exact
// command to run by hand.
func TestOpenAttachGivesTheCommandWhenNoTabOpens(t *testing.T) {
	const target = `walkie-ab12:it's "my" agent`
	want := `tmux attach -t 'walkie-ab12:it'\''s "my" agent'`
	for _, program := range []string{"iTerm.app", ""} {
		a := &attachRun{}
		cmd, err := openAttach(context.Background(), a.run, program, attachRex, "", target)
		if err == nil || cmd != want || len(a.calls) != 0 {
			t.Fatalf("%q: cmd %q, err %v, calls %q", program, cmd, err, a.calls)
		}
	}
	for program, fail := range map[string]string{"rex": "rex is closed", "ghostty": "Failed to create tab"} {
		a := &attachRun{fail: errors.New(fail)}
		if cmd, err := openAttach(context.Background(), a.run, program, attachRex, "", target); err == nil || cmd != want {
			t.Fatalf("a failed open in %s: cmd %q, err %v", program, cmd, err)
		}
	}
}

// After the fallback launch, a terminal walkie cannot open a tab in gets the attach command in
// the reply, naming the new agent's pane.
func TestNewFallbackRepliesWithTheAttachCommand(t *testing.T) {
	fr := newFallbackRig(t)
	statedir.WriteFile(filepath.Join(fr.dir, "sessions", "1", "pane"), `{"backend":"tmux","term_program":"iTerm.app"}`+"\n")
	fr.send("/new")
	r := fr.replies()
	if len(r) == 0 || !strings.Contains(r[0], "tmux attach -t 'term-1'") {
		t.Fatalf("replies %q, want the attach command for term-1", r)
	}
}

// The wiring check guards typing only: a session with no known pane still gets its fallback
// agent, which binds through its own walkie start and needs no hook.
func TestNewFallbackNeedsNoHook(t *testing.T) {
	for _, harness := range []string{"Claude Code", "OMP"} {
		t.Run(harness, func(t *testing.T) {
			fr := newFallbackRig(t)
			statedir.WriteFile(filepath.Join(fr.dir, "sessions", "1", "harness"), harness+"\n")
			claudeSettings(t, "resume")
			fr.send("/new")
			if len(fr.rec.launched) != 1 {
				t.Fatalf("launches %d, replies %q; want the fallback agent", len(fr.rec.launched), fr.replies())
			}
		})
	}
}

// /new runs under ten seconds. A workspace init can hold the launch lock for a whole launch, so
// the wait must end with the caller's context instead of outliving it and then running Ensure
// on an expired one.
func TestNewLaunchLockGivesUpWhenItsContextEnds(t *testing.T) {
	fr := newFallbackRig(t)
	hold, err := workspaces.LockFile(fr.dir, fallbackWS, ".launch.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	w, err := workspaces.LoadIn(fr.dir, fallbackWS)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, e := wsops.FallbackPlace(ctx, fr.dir, w, fr.rec, "tmux")
		done <- e
	}()
	select {
	case e := <-done:
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("FallbackPlace: %v, want its context's deadline", e)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("waited %s for a lock its context gave up on", took)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FallbackPlace waited past its context")
	}
}

// A workspace on a non-default socket gets the attach command for that same server.
func TestOpenAttachNamesTheSocket(t *testing.T) {
	const target = `walkie-ab12:it's "my" agent`
	a := &attachRun{}
	cmd, err := openAttach(context.Background(), a.run, "iTerm.app", attachRex, "/tmp/tmux.sock", target)
	want := `tmux -S '/tmp/tmux.sock' attach -t 'walkie-ab12:it'\''s "my" agent'`
	if err == nil || cmd != want || len(a.calls) != 0 {
		t.Fatalf("cmd %q, err %v, calls %q", cmd, err, a.calls)
	}
	// The tab command carries the same socket, not only the line for the user.
	a = &attachRun{}
	cmd, err = openAttach(context.Background(), a.run, "rex", attachRex, "/tmp/tmux.sock", target)
	if err != nil || cmd != "" || len(a.calls) != 1 {
		t.Fatalf("rex attach: cmd %q, err %v, calls %q", cmd, err, a.calls)
	}
	if !slices.Contains(a.calls[0], "/tmp/tmux.sock") {
		t.Fatalf("rex attach argv %q does not carry the socket", a.calls[0])
	}
	// The tab may open with no locale, and tmux then draws the agent's screen wrong.
	if argv := attachArgv("/tmp/tmux.sock", target); len(argv) < 2 || argv[0] != "tmux" || argv[1] != "-u" {
		t.Fatalf("attach argv %q, want it to start with tmux -u", argv)
	}
}

// A /new for a dispatcher leaves the workspace record exactly as it was. The old agent may
// still run in its pane; the reconcile decides once that pane is gone.
func TestNewFallbackLeavesTheWorkspaceRecordAlone(t *testing.T) {
	fr := newFallbackRig(t)
	d := filepath.Join(fr.dir, "sessions", "1")
	statedir.WriteFile(filepath.Join(d, statedir.RoleFile), "dispatcher\n")
	if _, err := workspaces.Update(fr.dir, fallbackWS, func(w *workspaces.Workspace) {
		w.DispatcherSession, w.DispatcherStage, w.DispatcherTerminal = 1, "registered", "%9"
	}); err != nil {
		t.Fatal(err)
	}
	path, err := workspaces.PathIn(fr.dir, fallbackWS)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fr.send("/new")
	if len(fr.rec.launched) != 1 {
		t.Fatalf("launches %d, want 1", len(fr.rec.launched))
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("record changed:\n%s\nwant:\n%s", after, before)
	}
}
