package app

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/resumeall"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

const appCore = `{"core":{"id":"core-a1","name":"laptop"},"live":2,"pid":7}`

// hcRun answers the herdr-app and hc calls the backend makes from a small table, keyed by the
// first words of the call, and records each call.
func hcRun(answers map[string]string, fails map[string]error) *cannedRun {
	return &cannedRun{answer: func(argv []string) (string, error) {
		key := strings.Join(argv[:min(3, len(argv))], " ")
		if err, ok := fails[key]; ok {
			return answers[key], err
		}
		if out, ok := answers[key]; ok {
			return out, nil
		}
		return "", errors.New("unexpected call " + strings.Join(argv, " "))
	}}
}

func appBackend(t *testing.T, run *cannedRun) terminals.Backend {
	t.Helper()
	b, err := terminals.BackendFor("herdr-app", run.run)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func calledWith(run *cannedRun, prefix string) []string {
	for _, call := range run.calls {
		if strings.HasPrefix(strings.Join(call, " "), prefix) {
			return call
		}
	}
	return nil
}

// The native app is its own backend; herdr keeps the TUI one.
func TestHerdrAppBackendIsSeparateFromTheTUI(t *testing.T) {
	if b, _ := terminals.BackendFor("herdr", nil); b.Name() != "herdr" {
		t.Fatalf("herdr is %q", b.Name())
	}
	if b, err := terminals.BackendFor("herdr-app", nil); err != nil || b.Name() != "herdr-app" {
		t.Fatalf("herdr-app: %v", err)
	}
}

// A space is reused only while the recorded core still lists terminals in it, replaced when the
// core answers that it holds none, and never touched on another core.
func TestHerdrAppBackendEnsure(t *testing.T) {
	place := workspaces.TerminalPlace{Workspace: "ws_a1b2c3d4e5f6a7b8", Root: "/tmp/project", Backend: "herdr-app"}
	created := `{"space":"s9","tab":"b1","terminal":"t1"}`
	t.Run("new space", func(t *testing.T) {
		run := hcRun(map[string]string{"hc server status": appCore, "herdr-app do space.new": created}, nil)
		got, err := appBackend(t, run).Ensure(context.Background(), place)
		if err != nil || got.Container != "s9" || got.Socket != "core-a1" {
			t.Fatalf("got %+v, %v", got, err)
		}
		call := calledWith(run, "herdr-app do space.new")
		if !hasArg(call, "/tmp/project") || !hasArg(call, "walkie-a1b2c3d4e5f6a7b8") {
			t.Fatalf("space.new %q", call)
		}
	})
	t.Run("recorded space still there", func(t *testing.T) {
		recorded := place
		recorded.Container, recorded.Socket = "s3", "core-a1"
		run := hcRun(map[string]string{"hc server status": appCore, "hc ls --json": `{"terminals":[{"address":"t4","labels":{"herdr.space":"s3"}}]}`}, nil)
		got, err := appBackend(t, run).Ensure(context.Background(), recorded)
		if err != nil || got.Container != "s3" || calledWith(run, "herdr-app do") != nil {
			t.Fatalf("got %+v, %v, calls %q", got, err, run.calls)
		}
	})
	t.Run("recorded space proved lost", func(t *testing.T) {
		recorded := place
		recorded.Container, recorded.Socket = "s3", "core-a1"
		run := hcRun(map[string]string{"hc server status": appCore, "hc ls --json": `{"terminals":[]}`, "herdr-app do space.new": created}, nil)
		got, err := appBackend(t, run).Ensure(context.Background(), recorded)
		if err != nil || got.Container != "s9" {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("another core", func(t *testing.T) {
		recorded := place
		recorded.Container, recorded.Socket = "s3", "core-old"
		run := hcRun(map[string]string{"hc server status": appCore}, nil)
		if _, err := appBackend(t, run).Ensure(context.Background(), recorded); !errors.Is(err, terminals.ErrForeign) {
			t.Fatalf("error %v, want foreign", err)
		}
		if calledWith(run, "herdr-app do") != nil {
			t.Fatalf("made a space on another core: %q", run.calls)
		}
	})
	t.Run("core cannot answer", func(t *testing.T) {
		run := hcRun(nil, map[string]error{"hc server status": errors.New("no core")})
		if _, err := appBackend(t, run).Ensure(context.Background(), place); err == nil || calledWith(run, "herdr-app do") != nil {
			t.Fatalf("error %v, calls %q", err, run.calls)
		}
	})
}

var appPlace = workspaces.TerminalPlace{Workspace: "ws_a1b2c3d4e5f6a7b8", Root: "/tmp/project", Backend: "herdr-app", Container: "s3", Socket: "core-a1"}

// A launch opens one visible shell tab in the space and types the literal harness command once.
// A tab that names no terminal, or a command that may not have arrived, is uncertain.
func TestHerdrAppBackendLaunch(t *testing.T) {
	spec := terminals.LaunchSpec{Dir: "/tmp/project", Argv: []string{"claude", "--resume", "id 1"}, Label: "Claude Code worker"}
	t.Run("started", func(t *testing.T) {
		run := hcRun(map[string]string{"hc server status": appCore, "herdr-app do tab.new": `{"tab":"b2","terminal":"t7"}`, "hc send t7": `{}`,
			"hc get t7": `{"address":"t7","pid":40,"state":"live","foreground":{"pid":41,"name":"claude","argv":["claude","--resume","id 1"]}}`}, nil)
		res, err := appBackend(t, run).Launch(context.Background(), appPlace, spec)
		if err != nil || res.Terminal != "t7" || res.PID != 41 {
			t.Fatalf("result %+v, %v", res, err)
		}
		tab := calledWith(run, "herdr-app do tab.new")
		if !hasArg(tab, "s3") || !hasArg(tab, "/tmp/project") || hasArg(tab, "--argv") {
			t.Fatalf("tab.new %q", tab)
		}
		if send := calledWith(run, "hc send t7"); len(send) != 4 || send[3] != terminals.ShellLine(terminals.LaunchArgv(spec)) {
			t.Fatalf("send %q", send)
		}
	})
	t.Run("no terminal named", func(t *testing.T) {
		run := hcRun(map[string]string{"hc server status": appCore, "herdr-app do tab.new": `{"tab":"b2"}`}, nil)
		if _, err := appBackend(t, run).Launch(context.Background(), appPlace, spec); !errors.Is(err, terminals.ErrUncertain) || calledWith(run, "hc send") != nil {
			t.Fatalf("error %v, calls %q", err, run.calls)
		}
	})
	t.Run("command may not have arrived", func(t *testing.T) {
		run := hcRun(map[string]string{"hc server status": appCore, "herdr-app do tab.new": `{"tab":"b2","terminal":"t7"}`}, map[string]error{"hc send t7": errors.New("timed out")})
		res, err := appBackend(t, run).Launch(context.Background(), appPlace, spec)
		if !errors.Is(err, terminals.ErrUncertain) || res.Terminal != "t7" {
			t.Fatalf("result %+v, %v", res, err)
		}
	})
	t.Run("refused tab", func(t *testing.T) {
		run := hcRun(map[string]string{"hc server status": appCore, "herdr-app do tab.new": `{"error":"no such space"}`}, map[string]error{"herdr-app do tab.new": errors.New("exit 1")})
		if _, err := appBackend(t, run).Launch(context.Background(), appPlace, spec); err == nil || errors.Is(err, terminals.ErrUncertain) {
			t.Fatalf("error %v, want a plain refusal", err)
		}
	})
}

// Ready needs a live agent in the terminal on the recorded core; a shell, a finished terminal or
// one the core no longer has is not ready, and anything the core cannot answer is an error.
func TestHerdrAppBackendReady(t *testing.T) {
	for name, tc := range map[string]struct {
		get  string
		err  error
		core string
		want bool
		fail bool
	}{
		"agent":        {`{"address":"t7","state":"live","foreground":{"pid":41,"name":"claude","argv":["claude"]}}`, nil, appCore, true, false},
		"shell":        {`{"address":"t7","state":"live","foreground":{"pid":40,"name":"zsh","argv":["-zsh"]}}`, nil, appCore, false, false},
		"finished":     {`{"address":"t7","state":"finished","foreground":null}`, nil, appCore, false, false},
		"gone":         {``, errors.New(`exit status 3: {"error":{"kind":"not_found","message":"no terminal \"t7\""}}`), appCore, false, false},
		"cannot tell":  {``, errors.New("connection refused"), appCore, false, true},
		"another core": {`{"address":"t7","state":"live"}`, nil, `{"core":{"id":"core-b"}}`, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			fails := map[string]error{}
			if tc.err != nil {
				fails["hc get t7"] = tc.err
			}
			run := hcRun(map[string]string{"hc server status": tc.core, "hc get t7": tc.get}, fails)
			got, err := appBackend(t, run).Ready(context.Background(), appPlace, "t7")
			if got != tc.want || (err != nil) != tc.fail {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

// Stop ends the terminal only while it still runs the launched process.
func TestHerdrAppBackendStop(t *testing.T) {
	at := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{os.Getpid(): {ppid: 1, command: "/tmp/walkie.test", start: lstart(at)}})
	get := `{"address":"t7","pid":9800000,"state":"live","foreground":{"pid":9800001,"name":"claude","argv":["claude"]}}`
	run := hcRun(map[string]string{"hc server status": appCore, "hc get t7": get, "hc kill t7": `{}`}, nil)
	if _, err := appBackend(t, run).Stop(context.Background(), appPlace, "t7", ownership.Record{Pid: 9800099, Start: 1}); err == nil || calledWith(run, "hc kill") != nil {
		t.Fatalf("stopped a terminal that runs something else: %v, %q", err, run.calls)
	}
}

// A start inside the Herdr app records its terminal only once the core proves this process runs
// in it; the variable alone is not enough, and the TUI's pane id is never taken for the app's.
func TestHerdrAppBackendRecordsAVerifiedOrigin(t *testing.T) {
	at := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		termPid string
		want    string
	}{"its own terminal": {"9800000", "herdr-app"}, "someone else's terminal": {"9800050", ""}} {
		t.Run(name, func(t *testing.T) {
			useFakeProcs(t, map[int]fakeProc{
				os.Getpid(): {ppid: 9800001, command: "/tmp/walkie.test", start: lstart(at)},
				9800001:     {ppid: 9800000, command: "claude", start: lstart(at)},
				9800000:     {ppid: 1, command: "-zsh", start: lstart(at)},
			})
			for _, key := range []string{"TMUX_PANE", "HERDR_PANE_ID", "REX_SESSION", "REX_BLOCK"} {
				t.Setenv(key, "")
			}
			t.Setenv("HC_TERMINAL_ID", "t7")
			old := terminals.RealTermRun
			terminals.RealTermRun = hcRun(map[string]string{"hc server status": appCore, "hc get t7": `{"address":"t7","pid":` + tc.termPid + `,"state":"live"}`}, nil).run
			t.Cleanup(func() { terminals.RealTermRun = old })
			d := t.TempDir()
			terminals.RecordPane(d)
			pane, _ := terminals.SessionPane(d)
			if pane.Backend != tc.want || (tc.want != "" && (pane.Pane != "t7" || pane.Socket != "core-a1")) {
				t.Fatalf("pane %+v", pane)
			}
		})
	}
}

// A description picks the Herdr app with herdr-app, and herdr keeps meaning the TUI.
func TestHerdrAppGroupChoice(t *testing.T) {
	terminals := []string{"herdr", "herdr-app", "rex"}
	for text, want := range map[string]phonestart.GroupChoice{
		"codex herdr-app":  {Harness: "Codex", Terminal: "herdr-app"},
		"herdr-app claude": {Harness: "Claude Code", Terminal: "herdr-app"},
		"claude herdr":     {Harness: "Claude Code", Terminal: "herdr"},
	} {
		if got, _, ok := launchWords(text, []string{"Claude Code", "Codex"}, terminals); !ok || got != want {
			t.Fatalf("%q: %+v, %v", text, got, ok)
		}
	}
	if got := phonestart.TerminalChoices(t.TempDir()); slices.Contains(got, "herdr-app") != (lookHas("herdr-app")) {
		t.Fatalf("choices %v", got)
	}
}

func lookHas(program string) bool {
	_, err := platform.LookProgram(program)
	return err == nil
}

// One launch through the Herdr app backend and one lower-layer refusal pass through the phone
// group launch unchanged.
func TestHerdrAppGroupChoiceReachesTheBackend(t *testing.T) {
	for name, fail := range map[string]bool{"launches": false, "refusal": true} {
		t.Run(name, func(t *testing.T) {
			s, wa, _, rec, p := launchRig(t)
			old := terminals.Factories["herdr-app"]
			terminals.Factories["herdr-app"] = func(terminals.TermRun) terminals.Backend { return rec }
			t.Cleanup(func() { terminals.Factories["herdr-app"] = old })
			if fail {
				rec.failAfter = 1
			}
			s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "herdr-app"})
			if fail == (len(wa.sent) == 0) || len(rec.launched) != 1 {
				t.Fatalf("sent %q, launched %d", wa.sent, len(rec.launched))
			}
		})
	}
}

// A session saved in the Herdr app comes back in the Herdr app even when resume all runs in
// Rex: its restored shell is reused there, the TUI is never used, and the workspace default
// stays.
func TestHerdrAppRecovery(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	r.saveRexSpace(t, "space-1")
	app := &recoverHerdr{recoverTerm: &recoverTerm{name: "herdr-app", onLaunch: r.term.onLaunch}, pane: terminals.PaneShell}
	r.herdr = app
	place := workspaces.TerminalPlace{Workspace: recWorkspace, Root: r.project, Backend: "herdr-app", Container: "s3", Socket: "core-a1"}
	if _, err := workspaces.Update(r.state, recWorkspace, func(w *workspaces.Workspace) {
		w.Workers = []workspaces.WorkerEntry{{Launch: "tok-4", Session: 4, Terminal: "t7", Stage: "registered", Harness: "Claude Code", Backend: "herdr-app", Place: place}}
	}); err != nil {
		t.Fatal(err)
	}
	got, moved := r.recover(t, 4)
	if got.State != resumeall.RecoveryRestored || moved != "" || r.term.launched() != 0 || len(app.ranIn) != 1 || app.ranIn[0] != "t7" {
		t.Fatalf("result %+v, moved %q, rex %d, app ran in %v", got, moved, r.term.launched(), app.ranIn)
	}
	// The pane check gets the saved place, core included, or it could not refuse another core.
	if len(app.asked) != 1 || app.asked[0].Socket != "core-a1" || app.asked[0].Container != "s3" {
		t.Fatalf("pane check got %+v", app.asked)
	}
	w := r.workspace(t)
	if e := w.Workers[w.WorkerOf(4)]; w.Backend != "rex" || e.Backend != "herdr-app" || e.Place.Socket != "core-a1" {
		t.Fatalf("workspace %q, worker %+v", w.Backend, e)
	}
}

// An unreachable Herdr app core leaves the session pending, and a missing history fails it,
// both without opening anything.
func TestHerdrAppRecoveryKeepsDoubtPending(t *testing.T) {
	r := newRecLaunchRig(t, "rex", "rex")
	app := &recoverHerdr{recoverTerm: &recoverTerm{name: "herdr-app"}, unreachable: errors.New("herdr-core cannot answer")}
	r.herdr = app
	place := workspaces.TerminalPlace{Workspace: recWorkspace, Root: r.project, Backend: "herdr-app", Container: "s3", Socket: "core-a1"}
	workspaces.Update(r.state, recWorkspace, func(w *workspaces.Workspace) {
		w.Workers = []workspaces.WorkerEntry{{Launch: "tok-4", Session: 4, Terminal: "t7", Backend: "herdr-app", Place: place}}
	})
	if got, _ := r.recover(t, 4); got.State != resumeall.RecoveryPending || app.launched()+len(app.ranIn)+r.term.launched() != 0 {
		t.Fatalf("result %+v", got)
	}
}

// Recovery reads and types into a saved terminal only on the core it was recorded on: another
// core answering is refused before any hc call reaches that terminal.
func TestHerdrAppBackendPaneReuseStaysOnItsCore(t *testing.T) {
	other := `{"core":{"id":"core-b2"}}`
	run := hcRun(map[string]string{"hc server status": other, "hc get t7": `{"address":"t7","state":"live","foreground":{"pid":40,"name":"zsh","argv":["-zsh"]}}`, "hc send t7": `{}`}, nil)
	app := &terminals.HerdrAppTerm{Run: run.run}
	if _, err := app.IdlePane(context.Background(), appPlace, "t7"); !errors.Is(err, terminals.ErrForeign) {
		t.Fatalf("IdlePane error %v, want foreign", err)
	}
	if _, err := app.RunIn(context.Background(), appPlace, "t7", terminals.LaunchSpec{Dir: "/tmp/project", Argv: []string{"claude"}}); !errors.Is(err, terminals.ErrForeign) {
		t.Fatalf("RunIn error %v, want foreign", err)
	}
	if calledWith(run, "hc get") != nil || calledWith(run, "hc send") != nil {
		t.Fatalf("touched a terminal on another core: %q", run.calls)
	}
}

// A terminal hc answers it no longer has, with its answer on stderr as the real hc writes it,
// reads as lost, so recovery can replace it.
func TestHerdrAppBackendReadsHCNotFound(t *testing.T) {
	run := hcRun(map[string]string{"hc server status": appCore}, map[string]error{"hc get t7": errors.New(`exit status 3: {"error":{"kind":"not_found","message":"no terminal \"t7\""}}`)})
	got, err := (&terminals.HerdrAppTerm{Run: run.run}).IdlePane(context.Background(), appPlace, "t7")
	if err != nil || got != terminals.PaneLost {
		t.Fatalf("got %v, %v; want lost", got, err)
	}
}

// The pane's processes, for the owner checks that guard typing into it, come from hc.
func TestHerdrAppBackendPanePIDs(t *testing.T) {
	run := hcRun(map[string]string{"hc get t7": `{"address":"t7","pid":40,"state":"live","foreground":{"pid":41,"name":"claude","argv":["claude"]}}`}, nil)
	if got := terminals.PanePIDs(context.Background(), run.run, terminals.PaneRecord{Backend: "herdr-app", Pane: "t7"}); !slices.Equal(got, []int{40, 41}) {
		t.Fatalf("pids %v", got)
	}
}

// cannedRun answers herdr CLI calls from a table and records what it was asked, so a test can
// prove the exact arguments a backend passes and that nothing is retried.
type cannedRun struct {
	calls  [][]string
	answer func(argv []string) (string, error)
}

func (c *cannedRun) run(_ context.Context, argv []string, _ string) (string, error) {
	c.calls = append(c.calls, argv)
	return c.answer(argv)
}

// hasArg says whether argv holds this exact argument.
func hasArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}
