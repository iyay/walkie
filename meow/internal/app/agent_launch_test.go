package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// launchRecorder is a backend a launch test drives: it records every launch and can fail one.
type launchRecorder struct {
	ensured   int
	launched  []terminals.LaunchSpec
	failAfter int // the launch that fails instead of starting
	uncertain bool
	notReady  bool // a recorded terminal that the backend no longer sees
	// onLaunch runs inside Launch, so a test can land a registration the way a real agent does.
	onLaunch func(spec terminals.LaunchSpec)
	// container is the container Launch answers with, as a backend does when it opens a new
	// window. Empty means the one the launch was given.
	container string
}

func (l *launchRecorder) Name() string { return "fake" }

func (l *launchRecorder) Ensure(_ context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	l.ensured++
	if place.Container == "" {
		place.Container = "fake-1"
	}
	return place, nil
}

func (l *launchRecorder) Launch(_ context.Context, place workspaces.TerminalPlace, spec terminals.LaunchSpec) (terminals.LaunchResult, error) {
	l.launched = append(l.launched, spec)
	if l.onLaunch != nil {
		l.onLaunch(spec)
	}
	answered := place.Container
	if l.container != "" {
		answered = l.container
	}
	if l.uncertain {
		// An uncertain answer can still name the window and tab it made, as the Terminal.app
		// fallback does. With no container set it names only the place it was given.
		res := terminals.LaunchResult{Container: answered, State: terminals.LaunchUncertain}
		if l.container != "" {
			res.Terminal = "term-" + strconv.Itoa(len(l.launched))
		}
		return res, terminals.ErrUncertain
	}
	if l.failAfter > 0 && len(l.launched) == l.failAfter {
		return terminals.LaunchResult{}, errors.New("harness refused to start")
	}
	return terminals.LaunchResult{Container: answered, Terminal: "term-" + strconv.Itoa(len(l.launched)), State: terminals.LaunchStarted, PID: 100 + len(l.launched)}, nil
}

func (l *launchRecorder) Stop(context.Context, workspaces.TerminalPlace, string, ownership.Record) (int, error) {
	return 101, nil
}

func (l *launchRecorder) Ready(context.Context, workspaces.TerminalPlace, string) (bool, error) {
	return !l.notReady, nil
}

func TestManagedLaunchAndWorkspaceStart(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	root := "/tmp/project with spaces"
	cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex", "--model", "gpt"}}}

	t.Run("a missing harness command is reported", func(t *testing.T) {
		if _, err := launcher.AgentSpec(harnesskit.LaunchConfig{}, "Codex", root, workspaceID, "dispatcher", ""); err == nil || !strings.Contains(err.Error(), "launch.json") {
			t.Fatalf("missing command: %v", err)
		}
	})

	t.Run("the configured command runs literally with its identity", func(t *testing.T) {
		spec, err := launcher.AgentSpec(cfg, "Codex", root, workspaceID, "dispatcher", "")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(spec.Argv, []string{"codex", "--disable", "shell_snapshot", "--model", "gpt"}) || spec.Dir != root {
			t.Fatalf("spec %+v", spec)
		}
		if spec.Env["WALKIE_WORKSPACE"] != workspaceID || spec.Env["WALKIE_ROLE"] != "dispatcher" || spec.Env["WALKIE_HARNESS"] != "Codex" {
			t.Fatalf("identity %v", spec.Env)
		}
		// The identity travels as env assignments ahead of the literal command.
		line := terminals.ShellLine(terminals.LaunchArgv(spec))
		for _, want := range []string{"'env'", "'WALKIE_WORKSPACE=" + workspaceID + "'", "'codex'", "'--model'", "'gpt'"} {
			if !strings.Contains(line, want) {
				t.Fatalf("launch line %q does not hold %s", line, want)
			}
		}
	})

	t.Run("registration is the session that names the workspace and role", func(t *testing.T) {
		c := newCLI(t.TempDir())
		for _, n := range []int{2, 5} {
			d := c.SessionDir(n)
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			role := "worker"
			if n == 5 {
				role = "dispatcher"
			}
			statedir.WriteFile(filepath.Join(d, "workspace"), workspaceID+"\n")
			statedir.WriteFile(filepath.Join(d, "role"), role+"\n")
			statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
			statedir.WriteFile(filepath.Join(d, "group"), "120363000000000005@g.us\n")
		}
		// With no launch moment on record, only a session whose harness runs counts.
		at := time.Unix(1000, 0)
		statedir.WriteFile(filepath.Join(c.SessionDir(5), "harness-pid"), `{"pid":9801005,"start":1000}`+"\n")
		useFakeProcs(t, map[int]fakeProc{9801005: {ppid: 1, command: "codex", start: lstart(at)}})
		if n, err := launcher.WaitRegistered(&c.Env, context.Background(), workspaceID, "Codex", "dispatcher", 2*time.Second); err != nil || n != 5 {
			t.Fatalf("registered: %d %v", n, err)
		}
		if _, err := launcher.WaitRegistered(&c.Env, context.Background(), workspaceID, "Codex", "missing", 300*time.Millisecond); err == nil {
			t.Fatal("a role nobody registered was accepted")
		}
	})

	newLaunch := func(t *testing.T) (*wsops.WorkspaceLaunch, *launchRecorder, *workspaces.Workspace, *[]int, *int) {
		t.Helper()
		state := t.TempDir()
		w := workspaces.Workspace{ID: workspaceID, Root: root, Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux", Stage: wsops.StageAnnouncement}
		if err := workspaces.SaveIn(state, w); err != nil {
			t.Fatal(err)
		}
		rec := &launchRecorder{}
		bound := []int{}
		binds := 0
		l := &wsops.WorkspaceLaunch{State: state, Backend: rec, Cfg: cfg,
			Bind: func(_ string, session int) error { bound = append(bound, session); binds++; return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 4, nil },
		}
		return l, rec, &w, &bound, &binds
	}

	t.Run("a launch that does not wait stops after the dispatcher", func(t *testing.T) {
		l, rec, w, bound, _ := newLaunch(t)
		waited := false
		l.Wait = func(context.Context, string, string, string) (int, error) { waited = true; return 4, nil }
		l.NoWait = true
		got, steps, err := l.Run(context.Background(), *w)
		if err != nil || waited || len(*bound) != 0 || len(rec.launched) != 1 || rec.launched[0].Env["WALKIE_ROLE"] != "dispatcher" {
			t.Fatalf("run %v %v: waited %v bound %v launched %d", steps, err, waited, *bound, len(rec.launched))
		}
		if got.DispatcherStage != "started" || got.DispatcherTerminal == "" || len(got.Workers) != 0 {
			t.Fatalf("record %+v", got)
		}
	})

	t.Run("a worker that joined by itself does not stop the managed worker", func(t *testing.T) {
		l, rec, w, _, _ := newLaunch(t)
		w.Workers = []workspaces.WorkerEntry{{Launch: "session-6", Session: 6, Stage: "registered"}}
		workspaces.SaveIn(l.State, *w)
		saved, _ := workspaces.LoadIn(l.State, w.ID)
		if _, steps, err := l.Run(context.Background(), saved); err != nil || len(rec.launched) != 2 {
			t.Fatalf("launched %d (%v, %v), want a dispatcher and a worker", len(rec.launched), steps, err)
		}
	})

	t.Run("a worker with a launch token still counts as running", func(t *testing.T) {
		l, rec, w, _, _ := newLaunch(t)
		w.Workers = []workspaces.WorkerEntry{{Launch: "a1b2c3", Session: 6, Stage: "registered"}}
		workspaces.SaveIn(l.State, *w)
		saved, _ := workspaces.LoadIn(l.State, w.ID)
		if _, steps, err := l.Run(context.Background(), saved); err != nil || len(rec.launched) != 1 {
			t.Fatalf("launched %d (%v, %v), want only the dispatcher", len(rec.launched), steps, err)
		}
	})

	t.Run("a worker terminal the backend no longer sees is cleared and one starts", func(t *testing.T) {
		l, rec, w, _, _ := newLaunch(t)
		rec.notReady = true
		w.Workers = []workspaces.WorkerEntry{{Launch: "old1", Terminal: "term-w", Session: 4, Stage: "started", Harness: "Codex"}}
		if err := workspaces.SaveIn(l.State, *w); err != nil {
			t.Fatal(err)
		}
		saved, err := workspaces.LoadIn(l.State, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, steps, err := l.Run(context.Background(), saved)
		if err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if len(rec.launched) != 2 {
			t.Fatalf("launched %d, want a dispatcher and a worker", len(rec.launched))
		}
		if len(got.Workers) != 1 || got.Workers[0].Terminal == "term-w" || got.Workers[0].Session != 0 {
			t.Fatalf("workers %+v", got.Workers)
		}
	})

	t.Run("a worker that registers while the launch runs keeps its session", func(t *testing.T) {
		l, rec, w, _, _ := newLaunch(t)
		rec.onLaunch = func(spec terminals.LaunchSpec) {
			if spec.Env["WALKIE_ROLE"] != "worker" {
				return
			}
			if err := wsops.RecordWorker(l.State, w.ID, spec.Env["WALKIE_LAUNCH"], 7); err != nil {
				t.Error(err)
			}
		}
		saved, err := workspaces.LoadIn(l.State, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, steps, err := l.Run(context.Background(), saved)
		if err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if len(got.Workers) != 1 || got.Workers[0].Session != 7 || got.Workers[0].Stage != "registered" {
			t.Fatalf("the registration was lost: %+v", got.Workers)
		}
	})

	t.Run("a worker recorded while the dispatcher registers is not launched twice", func(t *testing.T) {
		l, rec, w, _, _ := newLaunch(t)
		l.Wait = func(context.Context, string, string, string) (int, error) {
			// The dispatcher delegated a worker while this launch waited for its registration.
			if _, err := workspaces.Update(l.State, w.ID, func(cur *workspaces.Workspace) {
				cur.Workers = append(cur.Workers, workspaces.WorkerEntry{Launch: "d1", Terminal: "term-delegated", Stage: "started", Harness: "Codex"})
			}); err != nil {
				t.Error(err)
			}
			return 4, nil
		}
		saved, err := workspaces.LoadIn(l.State, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, steps, err := l.Run(context.Background(), saved)
		if err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if len(rec.launched) != 1 {
			t.Fatalf("launched %d, want only the dispatcher", len(rec.launched))
		}
		if len(got.Workers) != 1 || got.Workers[0].Terminal != "term-delegated" {
			t.Fatalf("workers %+v", got.Workers)
		}
	})

	t.Run("a start launches once and records every stage", func(t *testing.T) {
		l, rec, w, bound, binds := newLaunch(t)
		got, steps, err := l.Run(context.Background(), *w)
		if err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if rec.ensured != 1 || len(rec.launched) != 2 {
			t.Fatalf("ensure %d launches %d", rec.ensured, len(rec.launched))
		}
		if *binds != 1 || (*bound)[0] != 4 {
			t.Fatalf("bind %v", *bound)
		}
		if got.DispatcherSession != 4 || got.DispatcherTerminal != "term-1" || len(got.Workers) != 1 || got.Workers[0].Terminal != "term-2" || got.Workers[0].Stage != "started" {
			t.Fatalf("record %+v", got)
		}
		// The dispatcher was launched with its own role, the worker with its own.
		if rec.launched[0].Env["WALKIE_ROLE"] != "dispatcher" || rec.launched[1].Env["WALKIE_ROLE"] != "worker" {
			t.Fatalf("roles %v %v", rec.launched[0].Env, rec.launched[1].Env)
		}
		// A second run starts nothing new.
		again, steps, err := l.Run(context.Background(), got)
		if err != nil {
			t.Fatalf("second run: %v (%v)", err, steps)
		}
		if len(rec.launched) != 2 || rec.ensured != 2 {
			t.Fatalf("a replay launched again: %d %d", len(rec.launched), rec.ensured)
		}
		if len(again.Workers) != 1 || again.Workers[0].Stage != "started" {
			t.Fatalf("replay workers %+v", again.Workers)
		}
	})

	t.Run("a registration that never comes stays visible", func(t *testing.T) {
		l, rec, w, _, binds := newLaunch(t)
		l.Wait = func(context.Context, string, string, string) (int, error) {
			return 0, errors.New("the dispatcher did not register within 3m")
		}
		got, _, err := l.Run(context.Background(), *w)
		if err == nil {
			t.Fatal("an unregistered dispatcher counted as started")
		}
		if got.DispatcherTerminal != "term-1" || got.DispatcherStage != "started" {
			t.Fatalf("record %+v", got)
		}
		if *binds != 0 || len(rec.launched) != 1 {
			t.Fatalf("an unregistered start bound or launched a worker: binds %d launches %d", *binds, len(rec.launched))
		}
	})

	t.Run("an uncertain launch starts nothing else", func(t *testing.T) {
		l, rec, w, _, binds := newLaunch(t)
		rec.uncertain = true
		got, _, err := l.Run(context.Background(), *w)
		if !errors.Is(err, terminals.ErrUncertain) {
			t.Fatalf("uncertain: %v", err)
		}
		if got.DispatcherStage != "uncertain" || *binds != 0 || len(rec.launched) != 1 {
			t.Fatalf("record %+v binds %d launches %d", got, *binds, len(rec.launched))
		}
	})

	t.Run("an uncertain launch records the window it names", func(t *testing.T) {
		l, rec, w, _, _ := newLaunch(t)
		rec.uncertain, rec.container = true, "win-new"
		got, _, err := l.Run(context.Background(), *w)
		if !errors.Is(err, terminals.ErrUncertain) {
			t.Fatalf("uncertain: %v", err)
		}
		// No tab is saved: a recorded tab reads as a started agent, and then nobody could start over.
		if got.DispatcherPlace.Container != "win-new" || got.DispatcherTerminal != "" || got.DispatcherStage != "uncertain" {
			t.Fatalf("record %+v", got)
		}
		if _, err := wsops.ReplaceDispatcher(l.State, w.ID, "Codex", time.Now()); err != nil {
			t.Fatalf("start over refused: %v", err)
		}
	})

	t.Run("a missing command never starts anything", func(t *testing.T) {
		l, rec, w, _, _ := newLaunch(t)
		l.Cfg = harnesskit.LaunchConfig{}
		if _, _, err := l.Run(context.Background(), *w); err == nil {
			t.Fatal("a workspace with no launch command started a process")
		}
		if len(rec.launched) != 0 {
			t.Fatalf("launched %d", len(rec.launched))
		}
	})
}

// fakeOpencode answers the API calls a launch makes and records them, so a test proves the order
// of the steps without a real OpenCode.
type fakeOpencode struct {
	mu         sync.Mutex
	calls      [][]string
	create     string
	createErr  error
	commandErr error
	// release holds the command call until the test lets it go, which is a slow service.
	release chan struct{}
}

func (f *fakeOpencode) run(_ context.Context, _, _ string, argv []string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), argv...))
	release := f.release
	f.mu.Unlock()
	if len(argv) > 1 && argv[1] == "/api/session" {
		if f.createErr != nil {
			return "", f.createErr
		}
		return f.create, nil
	}
	if release != nil {
		<-release
	}
	if f.commandErr != nil {
		return "", f.commandErr
	}
	return "{}", nil
}

func (f *fakeOpencode) snapshot() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.calls...)
}

// waitForCalls waits for the background command step, which the launch never waits for.
func waitForCalls(t *testing.T, f *fakeOpencode, want int) [][]string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if calls := f.snapshot(); len(calls) >= want {
			return calls
		}
		if time.Now().After(deadline) {
			t.Fatalf("the opencode command never ran; %d calls", len(f.snapshot()))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A managed OpenCode launch runs through OpenCode's own API: the prompt form fills the input box
// and never submits, so the tab registers nothing. Every launch path goes through the same steps.
func TestManagedOpencodeLaunchUsesTheAPI(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	root := "/tmp/opencode project"

	newLaunch := func(t *testing.T) (*wsops.WorkspaceLaunch, *launchRecorder, *fakeOpencode) {
		t.Helper()
		state := t.TempDir()
		w := workspaces.Workspace{ID: workspaceID, Root: root, Name: "proj", Kind: "dir", Dispatcher: "OpenCode", Backend: "tmux", Stage: wsops.StageAnnouncement}
		if err := workspaces.SaveIn(state, w); err != nil {
			t.Fatal(err)
		}
		cfg, err := launcher.LaunchCommands(state)
		if err != nil {
			t.Fatal(err)
		}
		fake := &fakeOpencode{create: `{"data":{"id":"ses_new1"}}`}
		before := launcher.OpencodeAPI
		launcher.OpencodeAPI = fake.run
		t.Cleanup(func() { launcher.OpencodeAPI = before })
		rec := &launchRecorder{}
		l := &wsops.WorkspaceLaunch{State: state, Backend: rec, Cfg: cfg, NoWait: true,
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 4, nil },
		}
		return l, rec, fake
	}

	t.Run("creates the session, starts opencode --yolo --session, then sends walkie-launch", func(t *testing.T) {
		l, rec, fake := newLaunch(t)
		w, _ := workspaces.LoadIn(l.State, workspaceID)
		if _, steps, err := l.Run(context.Background(), w); err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if len(rec.launched) != 1 {
			t.Fatalf("launched %d", len(rec.launched))
		}
		if got := rec.launched[0].Argv; !slices.Equal(got, []string{"opencode", "--yolo", "--session", "ses_new1"}) {
			t.Fatalf("argv %q", got)
		}
		// The command goes out in the background and may be here already, so only the first
		// call is checked now. The wait below checks the command.
		calls := fake.snapshot()
		if len(calls) == 0 || !slices.Equal(calls[0][:2], []string{"POST", "/api/session"}) {
			t.Fatalf("the create went as %q", calls)
		}
		if !strings.Contains(calls[0][3], `"directory":"`+root+`"`) {
			t.Fatalf("the create names no folder: %s", calls[0][3])
		}
		calls = waitForCalls(t, fake, 2)
		command := calls[1]
		if !slices.Equal(command[:2], []string{"POST", "/api/session/ses_new1/command"}) {
			t.Fatalf("the command went to %q", command[:2])
		}
		var body struct{ Name, Text string }
		if err := json.Unmarshal([]byte(command[3]), &body); err != nil {
			t.Fatal(err)
		}
		if body.Name != "walkie-launch" {
			t.Fatalf("the command is %q", body.Name)
		}
		var text map[string]string
		if err := json.Unmarshal([]byte(body.Text), &text); err != nil {
			t.Fatal(err)
		}
		if text["dir"] != root || text["WALKIE_WORKSPACE"] != workspaceID || text["WALKIE_ROLE"] != "dispatcher" {
			t.Fatalf("the launch text %v", text)
		}
	})

	t.Run("a failed create starts nothing and stays free to retry", func(t *testing.T) {
		l, rec, fake := newLaunch(t)
		fake.createErr = errors.New("the service is down")
		w, _ := workspaces.LoadIn(l.State, workspaceID)
		if _, _, err := l.Run(context.Background(), w); err == nil {
			t.Fatal("a failed create was accepted")
		}
		if len(rec.launched) != 0 {
			t.Fatalf("launched %d", len(rec.launched))
		}
		got, err := workspaces.LoadIn(l.State, workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		if got.DispatcherStage == "uncertain" || got.DispatcherTerminal != "" {
			t.Fatalf("the record blocks a retry: %+v", got)
		}
	})

	t.Run("a failed command keeps the launch and notes it once", func(t *testing.T) {
		l, rec, fake := newLaunch(t)
		fake.commandErr = errors.New("command not found")
		w, _ := workspaces.LoadIn(l.State, workspaceID)
		if _, steps, err := l.Run(context.Background(), w); err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		got, err := workspaces.LoadIn(l.State, workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		if got.DispatcherTerminal == "" || got.DispatcherStage != "started" {
			t.Fatalf("the record after a failed command: %+v", got)
		}
		waitForCalls(t, fake, 2)
		// A second run finds the recorded terminal and starts no second tab.
		if _, _, err := l.Run(context.Background(), got); err != nil {
			t.Fatalf("the second run: %v", err)
		}
		if len(rec.launched) != 1 {
			t.Fatalf("launched %d, want no second tab", len(rec.launched))
		}
	})

	// main exits right after a CLI launch, and that would kill the command step with it. The launch
	// lock must be free meanwhile, since the started agent may need it to register.
	t.Run("a short-lived command stays until the send ends, with the lock free", func(t *testing.T) {
		l, _, fake := newLaunch(t)
		fake.release = make(chan struct{})
		w, _ := workspaces.LoadIn(l.State, workspaceID)
		done := make(chan error, 1)
		go func() {
			_, _, err := l.RunThenSend(context.Background(), w)
			done <- err
		}()
		waitForCalls(t, fake, 2)
		select {
		case err := <-done:
			close(fake.release)
			t.Fatalf("returned with the command still running: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		unlock, err := wsops.LockWorkspaceLaunch(context.Background(), l.State, workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		unlock()
		close(fake.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a slow command leaves the launch alone", func(t *testing.T) {
		l, rec, fake := newLaunch(t)
		fake.release = make(chan struct{})
		w, _ := workspaces.LoadIn(l.State, workspaceID)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, steps, err := l.Run(context.Background(), w); err != nil {
				t.Errorf("run: %v (%v)", err, steps)
			}
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the launch waited for the command")
		}
		if len(rec.launched) != 1 {
			t.Fatalf("launched %d", len(rec.launched))
		}
		close(fake.release)
		waitForCalls(t, fake, 2)
	})

	t.Run("a launch.json entry skips the API and only gains its flag", func(t *testing.T) {
		l, rec, fake := newLaunch(t)
		statedir.WriteFile(launcher.LaunchConfigPath(l.State), `{"OpenCode": ["opencode"]}`)
		cfg, err := launcher.LaunchCommands(l.State)
		if err != nil {
			t.Fatal(err)
		}
		l.Cfg = cfg
		w, _ := workspaces.LoadIn(l.State, workspaceID)
		if _, steps, err := l.Run(context.Background(), w); err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if len(rec.launched) != 1 || !slices.Equal(rec.launched[0].Argv, []string{"opencode", "--yolo"}) {
			t.Fatalf("launched %q", rec.launched)
		}
		if calls := fake.snapshot(); len(calls) != 0 {
			t.Fatalf("an override called the API: %q", calls)
		}
	})

	t.Run("another harness never calls the API", func(t *testing.T) {
		l, rec, fake := newLaunch(t)
		if _, err := workspaces.Update(l.State, workspaceID, func(cur *workspaces.Workspace) { cur.Dispatcher = "Codex" }); err != nil {
			t.Fatal(err)
		}
		w, _ := workspaces.LoadIn(l.State, workspaceID)
		if _, steps, err := l.Run(context.Background(), w); err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if len(rec.launched) != 1 || !slices.Equal(rec.launched[0].Argv, []string{"codex", "--disable", "shell_snapshot", "--yolo", "$walkie start"}) {
			t.Fatalf("launched %q", rec.launched)
		}
		if calls := fake.snapshot(); len(calls) != 0 {
			t.Fatalf("the API ran for another harness: %q", calls)
		}
	})
}

// Only a program the login PATH names can satisfy this call: the process PATH is cut to the system
// folders, so a launch that ignores the login PATH fails instead of finding a real opencode.
func TestOpencodeAPIRunsTheLoginPathProgram(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	state, bin := t.TempDir(), t.TempDir()
	script := filepath.Join(bin, "opencode")
	body := "#!/bin/sh\nprintf '%s' '{\"data\":{\"id\":\"ses_from_script\"}}'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SaveLoginPath(state, bin); err != nil {
		t.Fatal(err)
	}
	out, err := launcher.RunOpencodeAPI(context.Background(), state, t.TempDir(), []string{"POST", "/api/session", "-d", "{}"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "ses_from_script") {
		t.Fatalf("output %q", out)
	}
}

// A refusal keeps its reason and names the call, so the group note says why. The launch JSON stays
// out of the error, since that body holds the group and the token.
func TestOpencodeAPIKeepsTheReasonAndLeavesTheBodyOut(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	state, bin := t.TempDir(), t.TempDir()
	script := filepath.Join(bin, "opencode")
	body := "#!/bin/sh\necho 'CommandNotFoundError: walkie-launch' >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SaveLoginPath(state, bin); err != nil {
		t.Fatal(err)
	}
	argv := []string{"POST", "/api/session/ses_1/command", "-d", `{"text":"{\"WALKIE_LAUNCH\":\"tok\"}"}`}
	_, err := launcher.RunOpencodeAPI(context.Background(), state, t.TempDir(), argv)
	if err == nil {
		t.Fatal("a refusing opencode was accepted")
	}
	for _, want := range []string{"POST /api/session/ses_1/command", "CommandNotFoundError"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q is missing %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "WALKIE_LAUNCH") {
		t.Errorf("the error carries the launch body: %q", err)
	}
}

// A delegated worker runs in its own session and carries the worker role into the launch text.
func TestOpencodeWorkerLaunchGetsItsOwnSession(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	root := "/tmp/opencode worker"
	state := t.TempDir()
	w := workspaces.Workspace{ID: workspaceID, Root: root, Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux"}
	if err := workspaces.SaveIn(state, w); err != nil {
		t.Fatal(err)
	}
	rec := &launchRecorder{}
	fake := &fakeOpencode{create: `{"data":{"id":"ses_worker1"}}`}
	before := launcher.OpencodeAPI
	launcher.OpencodeAPI = fake.run
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	place := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: "c1"}
	cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"OpenCode": {"opencode"}}}
	if _, _, err := wsops.LaunchWorker(context.Background(), state, w, rec, place, cfg, "OpenCode"); err != nil {
		t.Fatal(err)
	}
	if len(rec.launched) != 1 || !slices.Equal(rec.launched[0].Argv, []string{"opencode", "--session", "ses_worker1"}) {
		t.Fatalf("launched %+v", rec.launched)
	}
	calls := waitForCalls(t, fake, 2)
	var body struct{ Name, Text string }
	if err := json.Unmarshal([]byte(calls[1][3]), &body); err != nil {
		t.Fatal(err)
	}
	var text map[string]string
	if err := json.Unmarshal([]byte(body.Text), &text); err != nil {
		t.Fatal(err)
	}
	if text["WALKIE_ROLE"] != "worker" || text["WALKIE_WORKSPACE"] != workspaceID {
		t.Fatalf("launch text %v", text)
	}
}

// A failed command step never undoes the start: the tab stays, and a phone group hears one note.
func TestOpencodeCommandFailureIsNoted(t *testing.T) {
	before := launcher.OpencodeAPI
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	fake := &fakeOpencode{commandErr: errors.New("command not found")}
	launcher.OpencodeAPI = fake.run
	spec := terminals.LaunchSpec{Dir: "/tmp/opencode project", Env: map[string]string{"WALKIE_GROUP": "group-1@g.us"}}
	notes := make(chan error, 2)
	launcher.SendOpencodeLaunch(t.TempDir(), "ses_new1", spec, func(err error) { notes <- err })
	select {
	case err := <-notes:
		if err == nil {
			t.Fatal("a failed command noted nothing")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the failure was never noted")
	}
	if len(notes) != 0 {
		t.Fatalf("noted %d times", len(notes)+1)
	}
}

// Every harness walkie knows starts with no launch.json; a file entry still wins, and a broken
// file is still an error rather than a silent fallback.
func TestLaunchCommandsHaveBuiltIns(t *testing.T) {
	want := map[string][]string{
		"Claude Code": {"claude", "--dangerously-skip-permissions", "/walkie start"},
		"Codex":       {"codex", "--yolo", "$walkie start"},
		"OMP":         {"omp", "--yolo", "/skill:walkie start"},
		"pi":          {"pi", "/skill:walkie start"},
		"OpenCode":    {"opencode", "--yolo"},
	}
	check := func(t *testing.T, cfg harnesskit.LaunchConfig, skip string) {
		for h, argv := range want {
			if h == skip {
				continue
			}
			if !slices.Equal(cfg.Commands[h], argv) {
				t.Errorf("%s: %q, want %q", h, cfg.Commands[h], argv)
			}
		}
		if _, ok := cfg.Commands["Agent"]; ok {
			t.Error("Agent got a built-in command")
		}
	}
	t.Run("no file", func(t *testing.T) {
		cfg, err := launcher.LaunchCommands(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		check(t, cfg, "")
		if len(cfg.Override) != 0 {
			t.Errorf("no file still names overrides: %v", cfg.Override)
		}
	})
	t.Run("a file entry wins and the rest stay built in", func(t *testing.T) {
		dir := t.TempDir()
		statedir.WriteFile(launcher.LaunchConfigPath(dir), `{"Codex": ["codex", "--yolo"]}`)
		cfg, err := launcher.LaunchCommands(dir)
		if err != nil || !slices.Equal(cfg.Commands["Codex"], []string{"codex", "--yolo"}) {
			t.Fatalf("%v %q", err, cfg.Commands["Codex"])
		}
		if !cfg.Named("Codex") || cfg.Named("OMP") {
			t.Errorf("the override set is %v", cfg.Override)
		}
		check(t, cfg, "Codex")
	})
	t.Run("a broken file is an error", func(t *testing.T) {
		dir := t.TempDir()
		statedir.WriteFile(launcher.LaunchConfigPath(dir), `{not json`)
		if _, err := launcher.LaunchCommands(dir); err == nil {
			t.Fatal("a broken launch.json was accepted")
		}
	})
	// The shell a backend types into can hold another conversation's Claude Code values, as a
	// tmux server's global env did after a restart. The launched agent must start without them.
	t.Run("a launch drops the inherited Claude Code session values", func(t *testing.T) {
		dropped := []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_PID"}
		inherited := []string{"PATH=/usr/bin:/bin", "CLAUDE_CONFIG_DIR=/tmp/claude-profile"}
		for _, name := range dropped {
			inherited = append(inherited, name+"=old-conversation")
		}
		// printEnv runs the line a backend types, with the agent swapped for env, and returns
		// what the agent would have seen.
		printEnv := func(t *testing.T, spec terminals.LaunchSpec) string {
			t.Helper()
			spec.Argv = []string{"/usr/bin/env"}
			cmd := exec.Command("/bin/sh", "-c", terminals.ShellLine(terminals.LaunchArgv(spec)))
			cmd.Env = inherited
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			return string(out)
		}
		check := func(t *testing.T, got string, keep ...string) {
			t.Helper()
			for _, name := range dropped {
				if strings.Contains(got, name+"=") {
					t.Errorf("the agent still sees %s: %q", name, got)
				}
			}
			for _, want := range append(keep, "PATH=", "CLAUDE_CONFIG_DIR=/tmp/claude-profile") {
				if !strings.Contains(got, want) {
					t.Errorf("the agent lost %s: %q", want, got)
				}
			}
		}
		cfg, err := launcher.LaunchCommands(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for harness := range want {
			for _, role := range []string{"dispatcher", "worker"} {
				spec, err := launcher.AgentSpec(cfg, harness, t.TempDir(), "ws_ab12cd34ef56ab78", role, "k1")
				if err != nil {
					t.Fatal(err)
				}
				check(t, printEnv(t, spec), "WALKIE_WORKSPACE=ws_ab12cd34ef56ab78", "WALKIE_ROLE="+role)
			}
		}
		// A resume of every session builds its own spec, with only the saved PATH.
		check(t, printEnv(t, terminals.LaunchSpec{Dir: t.TempDir(), Env: map[string]string{"PATH": "/opt/saved/bin:/usr/bin:/bin"}}), "PATH=/opt/saved/bin")
		// A spec with no values of its own goes through the same filter.
		check(t, printEnv(t, terminals.LaunchSpec{Dir: t.TempDir()}))

		// The opencode call that makes an OpenCode session does not pass them on either.
		state, bin := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\n/usr/bin/env\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := chatgroups.SaveLoginPath(state, bin); err != nil {
			t.Fatal(err)
		}
		for _, kv := range inherited {
			name, value, _ := strings.Cut(kv, "=")
			t.Setenv(name, value)
		}
		out, err := launcher.RunOpencodeAPI(context.Background(), state, t.TempDir(), []string{"GET", "/api/x"})
		if err != nil {
			t.Fatal(err)
		}
		check(t, out)
	})
}

// The built-in commands as the spec names them. A launch runs them through a shell, so the test
// runs the same shell line with a fake program and reads back what the program got.
var specLaunch = map[string][]string{
	"Claude Code": {"claude", "--dangerously-skip-permissions", "/walkie start"},
	"Codex":       {"codex", "--disable", "shell_snapshot", "--yolo", "$walkie start"},
	"OMP":         {"omp", "--yolo", "/skill:walkie start"},
	"pi":          {"pi", "/skill:walkie start"},
	"OpenCode":    {"opencode", "--yolo"},
}

func TestBuiltInLaunchRunsThroughTheShell(t *testing.T) {
	bin := t.TempDir()
	// Each fake program writes its own name, the harness it was started as, then one argument a line.
	fake := "#!/bin/sh\n{ basename \"$0\"; echo \"$WALKIE_HARNESS\"; for a in \"$@\"; do echo \"$a\"; done; } > \"$WALKIE_TEST_OUT\"\n"
	for _, argv := range specLaunch {
		if err := os.WriteFile(filepath.Join(bin, argv[0]), []byte(fake), 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := launcher.LaunchCommands(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A harness added to launcher.BuiltInLaunch must be added here too, or its command goes untested.
	if len(cfg.Commands) != len(specLaunch) {
		t.Fatalf("launcher.BuiltInLaunch has %d harnesses, this test knows %d", len(cfg.Commands), len(specLaunch))
	}
	for harness, want := range specLaunch {
		t.Run(harness, func(t *testing.T) {
			spec, err := launcher.AgentSpec(cfg, harness, t.TempDir(), "ws_ab12cd34ef56ab78", "dispatcher", "k1")
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "argv")
			cmd := exec.Command("/bin/sh", "-c", terminals.ShellLine(terminals.LaunchArgv(spec)))
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "WALKIE_TEST_OUT=" + out, "walkie=EXPANDED"}
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, b)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			wantLines := append([]string{want[0], harness}, want[1:]...)
			if !slices.Equal(got, wantLines) {
				t.Fatalf("the program got %q, want %q", got, wantLines)
			}
		})
	}
}

// The session id goes into an API path and a program's arguments, so an odd answer from the
// service starts nothing.
func TestOpencodeSessionRefusesAnIDOfAnotherShape(t *testing.T) {
	for _, id := range []string{"../session", "ses_a/b", "--help", "ses_a b"} {
		body, err := json.Marshal(map[string]any{"data": map[string]string{"id": id}})
		if err != nil {
			t.Fatal(err)
		}
		fake := &fakeOpencode{create: string(body)}
		before := launcher.OpencodeAPI
		launcher.OpencodeAPI = fake.run
		_, err = launcher.OpencodeSession(context.Background(), t.TempDir(), "/tmp/project")
		launcher.OpencodeAPI = before
		if err == nil {
			t.Fatalf("took the id %q", id)
		}
	}
}

// A failed create leaves a worker with no tab, so nothing has to be cleaned up before a retry.
func TestAFailedCreateStartsNoWorker(t *testing.T) {
	state := t.TempDir()
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: "/tmp/project", Name: "proj", Kind: "dir", Dispatcher: "OpenCode", Backend: "tmux", Stage: wsops.StageAnnouncement}
	if err := workspaces.SaveIn(state, w); err != nil {
		t.Fatal(err)
	}
	fake := &fakeOpencode{createErr: errors.New("service is down")}
	before := launcher.OpencodeAPI
	launcher.OpencodeAPI = fake.run
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	rec := &launchRecorder{}
	place := workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "tmux", Container: "c1"}
	cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"OpenCode": {"opencode"}}}
	if _, _, err := wsops.LaunchWorker(context.Background(), state, w, rec, place, cfg, "OpenCode"); err == nil {
		t.Fatal("the launch hid the failed create")
	}
	if len(rec.launched) != 0 {
		t.Fatalf("started %+v", rec.launched)
	}
	got, err := workspaces.LoadIn(state, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Workers) != 0 {
		t.Fatalf("a worker is on record: %+v", got.Workers)
	}
}

// main exits right after wsops.LaunchWorkspaceAs, so the send and its stderr line must end before it.
func TestAStartWaitsForTheSendAndItsErrorLine(t *testing.T) {
	state := t.TempDir()
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "OpenCode", Backend: "tmux", Stage: wsops.StageAnnouncement}
	if err := workspaces.SaveIn(state, w); err != nil {
		t.Fatal(err)
	}
	rec := &launchRecorder{}
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return rec }
	t.Cleanup(func() { terminals.Factories["tmux"] = old })
	fake := &fakeOpencode{create: `{"data":{"id":"ses_new1"}}`, commandErr: errors.New("command not found"), release: make(chan struct{})}
	before := launcher.OpencodeAPI
	launcher.OpencodeAPI = fake.run
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	realErr := os.Stderr
	os.Stderr = stderr
	t.Cleanup(func() { os.Stderr = realErr })
	go func() {
		waitForCalls(t, fake, 2)
		time.Sleep(50 * time.Millisecond)
		close(fake.release)
	}()
	var out, errOut strings.Builder
	c := &cli{Env: clienv.Env{Dir: state, Out: &out, Err: &errOut}}
	if _, err := wsops.LaunchWorkspaceAs(&c.Env, context.Background(), w, "walkie start", &errOut, true); err != nil {
		t.Fatalf("launch: %v (%s)", err, errOut.String())
	}
	data, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "opencode launch command: command not found") {
		t.Fatalf("stderr %q, then %q", data, errOut.String())
	}
}

// The auto-approve flag stays first and the session id follows it, so the built-in and the
// session walkie creates agree.
func TestOpencodeBuiltInKeepsTheSessionAfterItsFlag(t *testing.T) {
	cfg, err := launcher.LaunchCommands(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOpencode{create: `{"data":{"id":"ses_built1"}}`}
	before := launcher.OpencodeAPI
	launcher.OpencodeAPI = fake.run
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	spec, err := launcher.AgentSpec(cfg, "OpenCode", t.TempDir(), "ws_ab12cd34ef56ab78", "worker", "")
	if err != nil {
		t.Fatal(err)
	}
	session, err := launcher.PrepareOpencode(context.Background(), t.TempDir(), cfg, "OpenCode", &spec)
	if err != nil || session == "" {
		t.Fatalf("prepare: %v %q", err, session)
	}
	want := []string{"opencode", "--yolo", "--session", session}
	if !slices.Equal(spec.Argv, want) {
		t.Fatalf("argv %q, want %q", spec.Argv, want)
	}
}

// A launch is answered only by a session whose harness started no more than five seconds
// before the launch began. An older session that matches is a dead or earlier dispatcher.
func TestWaitRegisteredTakesOnlyAFreshSession(t *testing.T) {
	const wsID = "ws_ab12cd34ef56ab78"
	const moment = 1000
	rig := func(t *testing.T, w workspaces.Workspace, harness, group string, start int64, procs map[int]fakeProc) *cli {
		c := newCLI(t.TempDir())
		w.ID, w.Root, w.Name, w.Kind, w.Dispatcher, w.Backend, w.Stage = wsID, t.TempDir(), "proj", "dir", "Codex", "tmux", wsops.StageAnnouncement
		if err := workspaces.SaveIn(c.Dir, w); err != nil {
			t.Fatal(err)
		}
		d := c.SessionDir(3)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "workspace"), wsID+"\n")
		statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
		statedir.WriteFile(filepath.Join(d, "harness"), harness+"\n")
		if group != "" {
			statedir.WriteFile(filepath.Join(d, "group"), group+"\n")
		}
		if start != 0 {
			statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9801003,"start":`+strconv.FormatInt(start, 10)+`}`+"\n")
		}
		useFakeProcs(t, procs)
		return c
	}
	const group = "120363000000000003@g.us"
	live := func(start int64) map[int]fakeProc {
		return map[int]fakeProc{9801003: {ppid: 1, command: "codex", start: lstart(time.Unix(start, 0))}}
	}
	saved := workspaces.Workspace{DispatcherLaunched: moment}
	for _, tc := range []struct {
		name    string
		w       workspaces.Workspace
		harness string
		group   string
		start   int64
		procs   map[int]fakeProc
		taken   bool
	}{
		{"started six seconds before the saved moment", saved, "Codex", group, moment - 6, live(moment - 6), false},
		{"started four seconds before the saved moment", saved, "Codex", group, moment - 4, live(moment - 4), true},
		{"started after the saved moment", saved, "Codex", group, moment + 3, live(moment + 3), true},
		{"no process record", saved, "Codex", group, 0, nil, false},
		{"wrong harness", saved, "OMP", group, moment + 3, live(moment + 3), false},
		{"no group", saved, "Codex", "", moment + 3, live(moment + 3), false},
		// A moment an earlier run saved holds while this run launches nothing.
		{"an earlier run's moment, old session", workspaces.Workspace{DispatcherLaunched: moment, DispatcherTerminal: "%1", DispatcherStage: "started"}, "Codex", group, moment - 60, live(moment - 60), false},
		// A record from before the moment was saved falls back to the launch's process start.
		{"no saved moment, launch start, old session", workspaces.Workspace{DispatcherStart: moment}, "Codex", group, moment - 60, live(moment - 60), false},
		{"no saved moment, launch start, fresh session", workspaces.Workspace{DispatcherStart: moment}, "Codex", group, moment + 1, live(moment + 1), true},
		// With neither, a session counts only while its harness runs.
		{"neither, live session", workspaces.Workspace{}, "Codex", group, moment - 60, live(moment - 60), true},
		{"neither, dead session", workspaces.Workspace{}, "Codex", group, moment - 60, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := rig(t, tc.w, tc.harness, tc.group, tc.start, tc.procs)
			n, err := launcher.WaitRegistered(&c.Env, context.Background(), wsID, "Codex", "dispatcher", 250*time.Millisecond)
			if tc.taken && (err != nil || n != 3) {
				t.Fatalf("got %d %v, want session 3 taken", n, err)
			}
			if !tc.taken && err == nil {
				t.Fatalf("got session %d, want it ignored", n)
			}
		})
	}
}

// A launch saves the moment it began next to the stage, so the wait can tell the agent it
// started from one that ran before.
func TestDispatcherLaunchSavesItsMoment(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	ws, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
		w.DispatcherSession, w.DispatcherTerminal, w.DispatcherStage = 0, "", ""
	})
	if err != nil {
		t.Fatal(err)
	}
	l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}, NoWait: true,
		Bind: func(string, int) error { return nil },
		Wait: func(context.Context, string, string, string) (int, error) { return 9, nil },
	}
	before := time.Now().Unix()
	if _, _, err := l.Run(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := saved.DispatcherLaunched
	if seen < before || seen > time.Now().Unix() {
		t.Fatalf("launch moment %d, want the time the launch began", seen)
	}
}

// OpenCode runs every session in one shared service, so its harness-pid names that old
// process. Its age and life prove nothing about the launch, so a matching session is taken.
func TestWaitRegisteredTakesAnOpenCodeSessionOfAnOldService(t *testing.T) {
	const wsID = "ws_ab12cd34ef56ab78"
	c := newCLI(t.TempDir())
	w := workspaces.Workspace{ID: wsID, Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "OpenCode", Backend: "tmux", Stage: wsops.StageAnnouncement, DispatcherLaunched: 5000}
	if err := workspaces.SaveIn(c.Dir, w); err != nil {
		t.Fatal(err)
	}
	d := c.SessionDir(3)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "workspace"), wsID+"\n")
	statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "OpenCode\n")
	statedir.WriteFile(filepath.Join(d, "group"), "120363000000000003@g.us\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9801203,"start":1400}`+"\n")
	useFakeProcs(t, map[int]fakeProc{9801203: {ppid: 1, command: "opencode", start: lstart(time.Unix(1400, 0))}})
	if n, err := launcher.WaitRegistered(&c.Env, context.Background(), wsID, "OpenCode", "dispatcher", 250*time.Millisecond); err != nil || n != 3 {
		t.Fatalf("got %d %v, want the OpenCode session taken", n, err)
	}
}
