package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

const movedLine = "WATCHER STOPPED: a new conversation took session #1"

// runCancelledWatcher starts a foreground watcher of session 1, lets mark run once the watcher
// has recorded its pid, then ends its context the way a SIGTERM does. It gives the exit code
// and what the watcher printed.
func runCancelledWatcher(t *testing.T, mark func(sessionDir string)) (int, string, string) {
	t.Helper()
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "work")
	t.Setenv("WALKIE_STATE", dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- cmdline.RunCLI(ctx, []string{"watch", "1"}, strings.NewReader(""), &out, &errOut)
	}()
	d := filepath.Join(dir, "sessions", "1")
	deadline := time.Now().Add(3 * time.Second)
	for statedir.ReadPID(filepath.Join(d, "watch.pid")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the watcher never recorded its pid")
		}
		time.Sleep(20 * time.Millisecond)
	}
	mark(d)
	cancel()
	select {
	case code := <-done:
		return code, out.String(), errOut.String()
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher did not end after its context ended")
		return 0, "", ""
	}
}

func TestStopMarkWatcherPrintsTheLineOnlyForItsOwnPid(t *testing.T) {
	cases := []struct {
		name     string
		mark     func(d string)
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{
			name:     "a mark for this watcher's pid",
			mark:     func(d string) { clienv.WriteMoveMark(d, os.Getpid(), movedLine) },
			wantCode: 0,
			wantOut:  movedLine + "\n",
		},
		{
			// The mark was left for another watcher, so this one ends as it does today.
			name:     "a mark for another pid",
			mark:     func(d string) { clienv.WriteMoveMark(d, os.Getpid()+1, movedLine) },
			wantCode: 3,
			wantErr:  "WATCHER ERROR: context canceled\n",
		},
		{
			name:     "no mark",
			mark:     func(string) {},
			wantCode: 3,
			wantErr:  "WATCHER ERROR: context canceled\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runCancelledWatcher(t, tc.mark)
			if code != tc.wantCode || out != tc.wantOut || errOut != tc.wantErr {
				t.Fatalf("exit %d, out %q, err %q; want exit %d, out %q, err %q", code, out, errOut, tc.wantCode, tc.wantOut, tc.wantErr)
			}
		})
	}
}

func TestStopMarkDetachedWatcherPrintsTheLineOnBothCancelledEndings(t *testing.T) {
	cases := []struct {
		name     string
		marked   bool
		ran      watching.WatchOutcome
		wantCode int
		wantOut  string
		wantErr  string
		notices  int
	}{
		// A run that failed because its context ended.
		{name: "error ending with a mark", marked: true, ran: watching.ErrorOutcome("%v", context.Canceled), wantOut: movedLine + "\n"},
		{name: "error ending without a mark", ran: watching.ErrorOutcome("%v", context.Canceled), wantCode: 3, wantErr: "WATCHER ERROR: context canceled\n", notices: 1},
		// A run that would retry, so the loop finds the ended context at its top.
		{name: "interrupted ending with a mark", marked: true, ran: watching.WatchOutcome{Kind: watching.WatchError, ErrLine: "WATCHER ERROR: no daemon", Retry: true}, wantOut: movedLine + "\n"},
		{name: "interrupted ending without a mark", ran: watching.WatchOutcome{Kind: watching.WatchError, ErrLine: "WATCHER ERROR: no daemon", Retry: true}, wantCode: 1, wantOut: "WATCHER INTERRUPTED\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, seams := newLoopRig(t, tc.ran)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run := seams.Run
			seams.Run = func(ctx context.Context, n int) watching.WatchOutcome {
				if tc.marked {
					clienv.WriteMoveMark(r.c.SessionDir(n), os.Getpid(), movedLine)
				}
				cancel()
				return run(ctx, n)
			}
			code := watching.DetachLoop(&r.c.Env, ctx, 1, seams)
			if code != tc.wantCode || r.out.String() != tc.wantOut || r.errOut.String() != tc.wantErr || len(r.notices) != tc.notices {
				t.Fatalf("exit %d, out %q, err %q, notices %q; want exit %d, out %q, err %q, %d notices",
					code, r.out.String(), r.errOut.String(), r.notices, tc.wantCode, tc.wantOut, tc.wantErr, tc.notices)
			}
		})
	}
}

func TestStopMarkHelperLeavesNoMarkBehind(t *testing.T) {
	const watcherPid = 4242
	cases := []struct {
		name string
		// pidFile is what watch.pid holds; empty means there is no file.
		pidFile string
		// command is what the process looks like on each look, in order; the last one repeats.
		command []string
		// holdLock keeps the watch lock taken, so the watcher never seems to end.
		holdLock bool
		wantOK   bool
		// wantMarkAtStop is what the mark holds when the stop looks at the watcher, or empty.
		wantMarkAtStop string
		wantKilled     bool
		// aliveLooks is how many times the watcher pid still looks alive after its lock is
		// free; -1 means it never ends.
		aliveLooks int
	}{
		{
			name:           "a live watcher",
			pidFile:        strconv.Itoa(watcherPid),
			command:        []string{"walkie watch 1"},
			wantOK:         true,
			wantMarkAtStop: strconv.Itoa(watcherPid) + "\n" + movedLine + "\n",
			wantKilled:     true,
		},
		{name: "no watch.pid", command: []string{"walkie watch 1"}, wantOK: true},
		{name: "a dead watch.pid", pidFile: strconv.Itoa(watcherPid), command: []string{""}, wantOK: true},
		{name: "watch.pid names another program", pidFile: strconv.Itoa(watcherPid), command: []string{"vim notes"}, wantOK: true},
		{
			// The watcher ended between the look and the stop: nothing is killed, the mark goes.
			name:           "the watcher already gone when the stop runs",
			pidFile:        strconv.Itoa(watcherPid),
			command:        []string{"walkie watch 1", ""},
			wantOK:         true,
			wantMarkAtStop: strconv.Itoa(watcherPid) + "\n" + movedLine + "\n",
		},
		{
			name:           "a watcher that does not let go of its lock",
			pidFile:        strconv.Itoa(watcherPid),
			command:        []string{"walkie watch 1"},
			holdLock:       true,
			wantMarkAtStop: strconv.Itoa(watcherPid) + "\n" + movedLine + "\n",
			wantKilled:     true,
		},
		{
			// A watcher in the foreground lets go of its lock a moment before it reads the
			// mark, so the mark must wait for the process too.
			name:           "a watcher still running after its lock is free",
			pidFile:        strconv.Itoa(watcherPid),
			command:        []string{"walkie watch 1"},
			wantOK:         true,
			wantMarkAtStop: strconv.Itoa(watcherPid) + "\n" + movedLine + "\n",
			wantKilled:     true,
			aliveLooks:     2,
		},
		{
			// The wait for the process has the same limit as the wait for the lock.
			name:           "a watcher that never ends after its lock is free",
			pidFile:        strconv.Itoa(watcherPid),
			command:        []string{"walkie watch 1"},
			wantOK:         true,
			wantMarkAtStop: strconv.Itoa(watcherPid) + "\n" + movedLine + "\n",
			wantKilled:     true,
			aliveLooks:     -1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			c := &cli{Env: clienv.Env{Dir: dir, Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}}
			d := c.SessionDir(1)
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.pidFile != "" {
				statedir.WriteFile(filepath.Join(d, "watch.pid"), tc.pidFile+"\n")
			}
			oldWait := clienv.ResumeLockWait
			clienv.ResumeLockWait = 50 * time.Millisecond
			t.Cleanup(func() { clienv.ResumeLockWait = oldWait })
			if tc.holdLock {
				lock, err := os.OpenFile(filepath.Join(d, "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			looks, markAtStop, killed := 0, "", false
			old := platform.PIDKillerFor
			platform.PIDKillerFor = func() platform.PIDKiller {
				return platform.PIDKiller{
					Command: func(int) string {
						i := min(looks, len(tc.command)-1)
						looks++
						// The last look is the stop's own; the watcher reads the mark after it.
						markAtStop = statedir.SessionFile(d, clienv.MoveMarkName)
						return tc.command[i]
					},
					Kill: func(pid int) error {
						killed = pid == watcherPid
						return nil
					},
				}
			}
			t.Cleanup(func() { platform.PIDKillerFor = old })
			// The fake says the watcher is alive for its first aliveLooks looks, and keeps
			// what the mark held on each of those looks.
			aliveSeen, markWhileAlive := 0, []string{}
			oldAlive := statedir.ProcessAliveFunc
			statedir.ProcessAliveFunc = func(pid int) bool {
				if pid != watcherPid || (tc.aliveLooks >= 0 && aliveSeen >= tc.aliveLooks) {
					return false
				}
				aliveSeen++
				markWhileAlive = append(markWhileAlive, statedir.SessionFile(d, clienv.MoveMarkName))
				return true
			}
			t.Cleanup(func() { statedir.ProcessAliveFunc = oldAlive })
			ok := clienv.StopWatcherWithReason(&c.Env, 1, movedLine)
			if ok != tc.wantOK || killed != tc.wantKilled || markAtStop != tc.wantMarkAtStop {
				t.Fatalf("ok %v, killed %v, mark at stop %q; want ok %v, killed %v, mark %q", ok, killed, markAtStop, tc.wantOK, tc.wantKilled, tc.wantMarkAtStop)
			}
			if tc.aliveLooks != 0 && len(markWhileAlive) == 0 {
				t.Fatal("the stop never looked whether the watcher was still running")
			}
			if tc.aliveLooks > 0 && len(markWhileAlive) != tc.aliveLooks {
				t.Fatalf("the stop looked %d times while the watcher ran, want %d", len(markWhileAlive), tc.aliveLooks)
			}
			for i, got := range markWhileAlive {
				if got != tc.wantMarkAtStop {
					t.Fatalf("look %d at a running watcher found the mark %q, want %q", i+1, got, tc.wantMarkAtStop)
				}
			}
			if _, err := os.Stat(filepath.Join(d, clienv.MoveMarkName)); !os.IsNotExist(err) {
				t.Fatalf("the mark outlived its stop: %v", err)
			}
		})
	}
}
