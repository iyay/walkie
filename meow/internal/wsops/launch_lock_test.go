package wsops

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"walkie/internal/harnesskit"
	"walkie/internal/ownership"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// Two inits that read the same record before either launches still start one dispatcher: the
// decision is made under a workspace lock, on the record as it is then.
func TestConcurrentInitLaunchesOneDispatcher(t *testing.T) {
	// The test may reach a terminal check. No real terminal answers in a test: the TestMain of
	// internal/app made sure of that before this test moved here.
	oldRun := terminals.RealTermRun
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
		return "", errors.New("no real terminal in tests")
	}
	t.Cleanup(func() { terminals.RealTermRun = oldRun })
	const wsID = "ws_ab12cd34ef56ab78"
	state := t.TempDir()
	w := workspaces.Workspace{ID: wsID, Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux", Stage: StageAnnouncement}
	if err := workspaces.SaveIn(state, w); err != nil {
		t.Fatal(err)
	}
	var dispatchers atomic.Int32
	newLaunch := func() *WorkspaceLaunch {
		rec := &launchRecorder{onLaunch: func(spec terminals.LaunchSpec) {
			if spec.Env["WALKIE_ROLE"] == "dispatcher" {
				dispatchers.Add(1)
			}
			// A launch takes a moment, which is when the other init would decide too.
			time.Sleep(50 * time.Millisecond)
		}}
		return &WorkspaceLaunch{State: state, Backend: rec, Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}},
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 4, nil },
		}
	}
	a, b := newLaunch(), newLaunch()
	snapA, _ := workspaces.LoadIn(state, wsID)
	snapB, _ := workspaces.LoadIn(state, wsID)
	var wg sync.WaitGroup
	for _, run := range []func(){
		func() { a.Run(context.Background(), snapA) },
		func() { b.Run(context.Background(), snapB) },
	} {
		wg.Add(1)
		go func() { defer wg.Done(); run() }()
	}
	wg.Wait()
	if got := dispatchers.Load(); got != 1 {
		t.Fatalf("launched %d dispatchers, want 1", got)
	}
}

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
