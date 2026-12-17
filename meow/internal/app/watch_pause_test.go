package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// pausedOwnerPid is the fake harness process that owns the session in the paused watcher tests.
const pausedOwnerPid = 9000501

// pausedWatchRig starts a session of the given harness whose owner process runs in a fake
// process table, with a short poll so no test waits long. The watcher runs on its own.
type pausedWatchRig struct {
	s    *server
	dir  string
	c    *cli
	done chan watching.WatchOutcome
	// gone closes when the watcher goroutine has returned, whoever read its outcome.
	gone chan struct{}
	// end stops the watcher goroutine, the way SIGTERM stops the real watcher.
	end context.CancelFunc
	// noticed counts the idle pause notices, warned the 15-minute warnings.
	noticed, warned atomic.Int32
}

func newPausedWatchRig(t *testing.T, harness string) *pausedWatchRig {
	t.Helper()
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	config := t.TempDir()
	os.MkdirAll(filepath.Join(config, "sessions"), 0700)
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid():        {ppid: pausedOwnerPid - 1, command: "/tmp/walkie.test", start: lstart(at)},
		pausedOwnerPid - 1: {ppid: pausedOwnerPid, command: "/bin/zsh -c walkie", start: lstart(at)},
		pausedOwnerPid:     {ppid: 1, command: harnessCommand(harness), start: lstart(at)},
	})
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", harness, "--harness-id", "own-id", "--new"); code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	r := &pausedWatchRig{s: s, dir: dir, c: &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}, done: make(chan watching.WatchOutcome, 1), gone: make(chan struct{})}
	oldPoll, oldNotice, oldWarn, oldWatchPoll := watching.PausePoll, watching.PauseNotice, watching.IdleWarn, watching.WatchPoll
	watching.PausePoll, watching.WatchPoll = 5*time.Millisecond, 5*time.Millisecond
	oldOwnerPoll := watching.OwnerPoll
	watching.OwnerPoll = 5 * time.Millisecond
	t.Cleanup(func() { watching.OwnerPoll = oldOwnerPoll })
	watching.PauseNotice = func(*clienv.Env, int) { r.noticed.Add(1) }
	watching.IdleWarn = func(*clienv.Env, int) { r.warned.Add(1) }
	t.Cleanup(func() {
		watching.PausePoll, watching.PauseNotice, watching.IdleWarn, watching.WatchPoll = oldPoll, oldNotice, oldWarn, oldWatchPoll
	})
	return r
}

// run starts the watcher on its own and stops it when the test ends.
func (r *pausedWatchRig) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.end = cancel
	go func() {
		defer close(r.gone)
		r.done <- watching.WatchRunWith(&r.c.Env, ctx, 1, false, func(int) harnesskit.Adapter { return &fixtureAdapter{} })
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.gone:
		case <-time.After(5 * time.Second):
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for !r.leased() {
		select {
		case o := <-r.done:
			t.Fatalf("the watcher ended before it took its lease: %+v", o)
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the watcher to take its lease")
		}
	}
}

// killEnds makes a kill end the watcher and counts the kills. A kill that only counts leaves
// the waiter alive, and a close that removes the folder then races it: the waiter sees the
// stop mark go, comes back, and writes new files into the folder that is being removed.
func (r *pausedWatchRig) killEnds(t *testing.T) *atomic.Int32 {
	t.Helper()
	kills := &atomic.Int32{}
	old := platform.PIDKillerFor
	platform.PIDKillerFor = func() platform.PIDKiller {
		return platform.PIDKiller{
			Command: func(int) string { return "walkie watch 1" },
			Kill: func(int) error {
				kills.Add(1)
				r.end()
				select {
				case <-r.gone:
					return nil
				case <-time.After(5 * time.Second):
					return errors.New("the watcher did not end")
				}
			},
		}
	}
	t.Cleanup(func() { platform.PIDKillerFor = old })
	return kills
}

func (r *pausedWatchRig) path(name string) string {
	return filepath.Join(r.dir, "sessions", "1", name)
}

// pause sets the stop mark and waits until the watcher has fully paused: pause.lock taken
// first, then the lease gone and watch.pid naming it again.
func (r *pausedWatchRig) pause(t *testing.T) {
	t.Helper()
	statedir.WriteFile(r.path("stop"), "")
	r.paused(t)
}

func (r *pausedWatchRig) paused(t *testing.T) {
	t.Helper()
	waitFor(t, "the watcher to pause", func() bool {
		return clienv.PauseHeld(&r.c.Env, 1) && !r.leased() && r.watchLockFree() && statedir.ReadPID(r.path("watch.pid")) == os.Getpid()
	})
}

// ended waits for the watcher to end and returns how.
func (r *pausedWatchRig) ended(t *testing.T) watching.WatchOutcome {
	t.Helper()
	select {
	case o := <-r.done:
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher did not end")
	}
	return watching.WatchOutcome{}
}

// stillRunning fails when the watcher ended within a few polls.
func (r *pausedWatchRig) stillRunning(t *testing.T) {
	t.Helper()
	select {
	case o := <-r.done:
		t.Fatalf("the paused watcher ended with %+v, want it still waiting", o)
	case <-time.After(100 * time.Millisecond):
	}
}

// setOwner writes an owner record whole, as walkie does; a start time no process has makes
// the owner read as gone.
func (r *pausedWatchRig) setOwner(text string) {
	ownership.WriteBinding(r.path("owner"), text+"\n")
}

// watchLockFree says whether nobody holds watch.lock, without waiting. It is checked before
// watch.pid, since the waiter writes watch.pid again only after it let go of the lock.
func (r *pausedWatchRig) watchLockFree() bool {
	f, err := os.Open(r.path("watch.lock"))
	if err != nil {
		return true
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}

// leased says whether this process holds the session's lease. It reads the file only: the
// watched check deletes a lease it catches half written, which would race the watcher.
func (r *pausedWatchRig) leased() bool {
	lease, err := clienv.ReadLease(&r.c.Env, 1)
	return err == nil && lease.Pid == os.Getpid()
}

func TestPausedWatcherWaitsAndComesBack(t *testing.T) {
	for _, harness := range []string{"Claude Code", "OMP", "pi"} {
		t.Run(harness, func(t *testing.T) {
			r := newPausedWatchRig(t, harness)
			r.run(t)
			r.pause(t)
			// Paused: no lease, the watch lock is free, and stop and close still find the process.
			if r.leased() {
				t.Fatal("a paused watcher still holds its lease")
			}
			if !clienv.WatchLockFrees(&r.c.Env, 1) {
				t.Fatal("a paused watcher still holds watch.lock")
			}
			if pid := statedir.ReadPID(r.path("watch.pid")); pid != os.Getpid() {
				t.Fatalf("watch.pid = %d, want the paused watcher %d", pid, os.Getpid())
			}
			r.stillRunning(t)
			// The pause ends: the queued order reaches the harness through the same process.
			r.s.q.Append(r.s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "after-pause", Time: time.Now().Unix(), Text: "hi"})
			os.Remove(r.path("stop"))
			o := r.ended(t)
			if o.Kind != watching.WatchUncertain || len(o.Uncertain) != 1 || o.Uncertain[0] != "after-pause" {
				t.Fatalf("outcome %+v, want the queued order handed over", o)
			}
			if clienv.PauseHeld(&r.c.Env, 1) {
				t.Fatal("pause.lock is still held after the watcher came back")
			}
		})
	}
}

func TestPausedWatcherEndsQuietly(t *testing.T) {
	t.Run("owner gone", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		r.setOwner(`{"pid":9000501,"start":1}`)
		if o := r.ended(t); o.Kind != watching.WatchQuiet {
			t.Fatalf("outcome %+v, want a quiet end", o)
		}
		if clienv.PauseHeld(&r.c.Env, 1) {
			t.Fatal("pause.lock is still held after a quiet end")
		}
		if _, err := os.Stat(r.path("watch.pid")); err == nil {
			t.Fatal("watch.pid still names a watcher that ended")
		}
	})
	t.Run("session folder removed", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		os.Rename(filepath.Join(r.dir, "sessions", "1"), filepath.Join(r.dir, "old-1"))
		if o := r.ended(t); o.Kind != watching.WatchQuiet {
			t.Fatalf("outcome %+v, want a quiet end", o)
		}
	})
	t.Run("session folder made again under the same number", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		os.Rename(filepath.Join(r.dir, "sessions", "1"), filepath.Join(r.dir, "old-1"))
		// A new session takes number 1 with no marks, which looks like a resume to a careless
		// waiter.
		os.MkdirAll(filepath.Join(r.dir, "sessions", "1"), 0700)
		if o := r.ended(t); o.Kind != watching.WatchQuiet {
			t.Fatalf("outcome %+v, want a quiet end", o)
		}
		if _, err := os.Stat(r.path("watch.lock")); err == nil {
			t.Fatal("the old waiter touched the new session's watch.lock")
		}
		if _, err := os.Stat(r.path("watch.pid")); err == nil {
			t.Fatal("the old waiter wrote the new session's watch.pid")
		}
	})
	t.Run("another watcher took the session", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		other, err := watching.HoldWatch(&r.c.Env, 1)
		if err != nil {
			t.Fatalf("HoldWatch: %v", err)
		}
		defer other()
		os.Remove(r.path("stop"))
		if o := r.ended(t); o.Kind != watching.WatchQuiet {
			t.Fatalf("outcome %+v, want a quiet end", o)
		}
	})
	t.Run("the command prints nothing", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		// The stop goes in only once the watcher runs, or the command refuses a paused session.
		// A helper goroutine may not fail the test, so it only gives up at its deadline.
		go func() {
			deadline := time.Now().Add(5 * time.Second)
			for !r.leased() && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			statedir.WriteFile(r.path("stop"), "")
			for !clienv.PauseHeld(&r.c.Env, 1) && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			r.setOwner(`{"pid":9000501,"start":1}`)
		}()
		code, out, errOut := runTestCLI(t, r.dir, "watch", "1")
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("exit %d, out %q, err %q, want a silent exit 0", code, out, errOut)
		}
	})
}

func TestPausedWatcherOwnerUnknown(t *testing.T) {
	t.Run("at pause time it ends as today", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.setOwner("{not json")
		r.run(t)
		statedir.WriteFile(r.path("stop"), "")
		if o := r.ended(t); o.Kind != watching.WatchStopped {
			t.Fatalf("outcome %+v, want the old stop", o)
		}
		if clienv.PauseHeld(&r.c.Env, 1) {
			t.Fatal("pause.lock held by a watcher that should have ended")
		}
	})
	t.Run("during the pause it keeps waiting", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		r.setOwner("{not json")
		r.stillRunning(t)
		if !clienv.PauseHeld(&r.c.Env, 1) {
			t.Fatal("the waiter let go of pause.lock while its owner could not be told")
		}
	})
}

func TestPausedWatcherOtherPathsUnchanged(t *testing.T) {
	t.Run("OpenCode still stops", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		statedir.WriteFile(r.path("harness"), "OpenCode\n")
		r.run(t)
		statedir.WriteFile(r.path("stop"), "")
		if o := r.ended(t); o.Kind != watching.WatchStopped {
			t.Fatalf("outcome %+v, want the old stop", o)
		}
	})
	t.Run("a one-pass read still stops", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		// A one-pass read with an empty queue returns at once, so a queued order makes it wait.
		r.s.q.Append(r.s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "once", Time: time.Now().Unix(), Text: "x"})
		statedir.WriteFile(r.path("stop"), "")
		if o := watching.WatchRunWith(&r.c.Env, context.Background(), 1, true, func(int) harnesskit.Adapter { return &fixtureAdapter{} }); o.Kind != watching.WatchStopped {
			t.Fatalf("outcome %+v, want the old stop", o)
		}
	})
}

func TestPausedWatcherIdle(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	shortIdle(t, 300*time.Millisecond, 250*time.Millisecond)
	watching.WatchPoll = 5 * time.Millisecond
	r.run(t)
	r.paused(t)
	if _, err := os.Stat(r.path("idle")); err != nil {
		t.Fatalf("the idle pause left no idle mark: %v", err)
	}
	waitFor(t, "the idle notice", func() bool { return r.noticed.Load() == 1 })
	r.stillRunning(t)
	if got := r.noticed.Load(); got != 1 {
		t.Fatalf("idle notices = %d, want one", got)
	}
	if got := r.warned.Load(); got != 0 {
		t.Fatalf("15-minute warnings = %d, want none for a paused-mode harness", got)
	}
}

// pauseSession makes a bare session folder with the files the pause code reads.
func pauseSession(t *testing.T, harness, id string) (*cli, int) {
	t.Helper()
	c := &cli{Env: clienv.Env{Dir: t.TempDir()}}
	n := 7
	d := c.SessionDir(n)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if harness != "" {
		statedir.WriteFile(filepath.Join(d, "harness"), harness+"\n")
	}
	if id != "" {
		statedir.WriteFile(filepath.Join(d, "harness-id"), id+"\n")
	}
	return c, n
}

func TestPauseLockHeld(t *testing.T) {
	c, n := pauseSession(t, "Claude Code", "cc-id")
	if clienv.PauseHeld(&c.Env, n) {
		t.Fatal("no pause.lock file yet, but pauseHeld says held")
	}
	release, err := watching.HoldPause(&c.Env, n)
	if err != nil {
		t.Fatalf("HoldPause: %v", err)
	}
	if !clienv.PauseHeld(&c.Env, n) {
		t.Fatal("pause.lock is held, but pauseHeld says free")
	}
	// A second hold must fail while the first one lives, so two waiters never share a session.
	if again, err := watching.HoldPause(&c.Env, n); err == nil {
		again()
		t.Fatal("a second HoldPause succeeded while the first still holds the lock")
	}
	release()
	if clienv.PauseHeld(&c.Env, n) {
		t.Fatal("pause.lock was let go, but pauseHeld still says held")
	}
	// The file stays behind after a release; a leftover file alone is not a waiter.
	if _, err := os.Stat(filepath.Join(c.SessionDir(n), "pause.lock")); err != nil {
		t.Fatalf("pause.lock file should stay after release: %v", err)
	}
	if clienv.PauseHeld(&c.Env, n) {
		t.Fatal("a leftover pause.lock file with no holder counts as held")
	}
}

func TestOwnerLivenessStates(t *testing.T) {
	at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	const pid = 9100001
	record := func(c *cli, n int, rec ownership.Record) {
		data, _ := json.Marshal(rec)
		statedir.WriteFile(filepath.Join(c.SessionDir(n), "owner"), string(data)+"\n")
	}
	// Claude's registry is an empty folder here, so a Claude session with no record is gone.
	emptyRegistry := func(t *testing.T) {
		config := t.TempDir()
		os.MkdirAll(filepath.Join(config, "sessions"), 0700)
		t.Setenv("CLAUDE_CONFIG_DIR", config)
	}

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, c *cli, n int, procs map[int]fakeProc)
		want  harnessrt.OwnerLive
	}{
		{"recorded owner still runs", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {
			procs[pid] = fakeProc{ppid: 1, command: "claude", start: lstart(at)}
			record(c, n, ownership.Record{Pid: pid, Start: at.Unix()})
		}, harnessrt.OwnerAlive},
		{"recorded owner is gone", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {
			record(c, n, ownership.Record{Pid: pid, Start: at.Unix()})
		}, harnessrt.OwnerGone},
		{"pid reused by another process", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {
			procs[pid] = fakeProc{ppid: 1, command: "other", start: lstart(at.Add(time.Hour))}
			record(c, n, ownership.Record{Pid: pid, Start: at.Unix()})
		}, harnessrt.OwnerGone},
		{"record names no process", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {
			record(c, n, ownership.Record{})
		}, harnessrt.OwnerUnknown},
		{"record cannot be read", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {
			statedir.WriteFile(filepath.Join(c.SessionDir(n), "owner"), "{not json\n")
		}, harnessrt.OwnerUnknown},
		{"Claude Code with no record falls back to its registry", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {}, harnessrt.OwnerGone},
		{"Claude Code with no record but a live registry entry", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {
			procs[pid] = fakeProc{ppid: 1, command: "claude", start: lstart(at)}
			entry := fmt.Sprintf(`{"pid":%d,"sessionId":"cc-id","procStart":%q}`, pid, at.UTC().Format("Mon Jan _2 15:04:05 2006"))
			statedir.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", "1.json"), entry)
		}, harnessrt.OwnerAlive},
		{"Claude registry cannot be read", func(t *testing.T, c *cli, n int, procs map[int]fakeProc) {
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "missing"))
		}, harnessrt.OwnerUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			procs := map[int]fakeProc{}
			useFakeProcs(t, procs)
			// No case may read the real Claude registry of this machine.
			emptyRegistry(t)
			c, n := pauseSession(t, "Claude Code", "cc-id")
			tc.setup(t, c, n, procs)
			if got := harnessrt.OwnerLiveness(&c.Env, n); got != tc.want {
				t.Fatalf("harnessrt.OwnerLiveness = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("omp and pi with no record cannot be told", func(t *testing.T) {
		useFakeProcs(t, map[int]fakeProc{})
		for _, harness := range []string{"OMP", "pi"} {
			c, n := pauseSession(t, harness, "id")
			if got := harnessrt.OwnerLiveness(&c.Env, n); got != harnessrt.OwnerUnknown {
				t.Fatalf("%s: harnessrt.OwnerLiveness = %v, want harnessrt.OwnerUnknown", harness, got)
			}
		}
	})
	t.Run("no harness or no id cannot be told", func(t *testing.T) {
		useFakeProcs(t, map[int]fakeProc{})
		for _, s := range [][2]string{{"", "id"}, {"Claude Code", ""}} {
			c, n := pauseSession(t, s[0], s[1])
			if got := harnessrt.OwnerLiveness(&c.Env, n); got != harnessrt.OwnerUnknown {
				t.Fatalf("harness %q id %q: harnessrt.OwnerLiveness = %v, want harnessrt.OwnerUnknown", s[0], s[1], got)
			}
		}
	})
}

// wakeThroughShell makes the daemon's resume child a shell line run in the session folder, so
// a test can wake the rig's real waiter without a second walkie binary.
func (r *pausedWatchRig) wakeThroughShell(t *testing.T, script string) {
	t.Helper()
	oldTimeout := lifecycle.WakeTimeout
	lifecycle.WakeTimeout = 3 * time.Second
	t.Cleanup(func() { lifecycle.WakeTimeout = oldTimeout })
	r.s.wakeCmd = func(name string, args ...string) *exec.Cmd {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = filepath.Join(r.dir, "sessions", "1")
		return cmd
	}
}

func TestWakeRealWaiter(t *testing.T) {
	t.Run("an order queued during the pause", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		r.s.q.Append(r.s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "during-pause", Time: time.Now().Unix(), Text: "hi"})
		r.wakeThroughShell(t, "rm -f stop idle")
		if got := r.s.runWake(1); got != "Session #1 is watched again." {
			t.Fatalf("wake replied %q, want watched again", got)
		}
		if o := r.ended(t); len(o.Uncertain) != 1 || o.Uncertain[0] != "during-pause" {
			t.Fatalf("watcher outcome %+v, want the queued order handed over", o)
		}
		// The agent restarts its watcher next, so the session must not be paused again.
		if _, err := os.Stat(r.path("stop")); err == nil {
			t.Fatal("the wake wrote the stop mark back after the waiter came back")
		}
	})
	t.Run("a waiter that ends instead of coming back", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		// The harness is gone by the time the marks are cleared, so the waiter ends.
		r.wakeThroughShell(t, `printf '{"pid":9000501,"start":1}\n' > owner.tmp && mv owner.tmp owner && rm -f stop idle`)
		if got := r.s.runWake(1); got != "Could not wake session #1: its paused watcher has ended" {
			t.Fatalf("wake replied %q, want the ended reply", got)
		}
		if _, err := os.Stat(r.path("stop")); err != nil {
			t.Fatal("nothing watches the session, but the pause did not come back")
		}
	})
	t.Run("a stamp from an earlier come-back does not count", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		statedir.WriteFile(r.path("waiter-back"), "1\n")
		r.wakeThroughShell(t, `printf '{"pid":9000501,"start":1}\n' > owner.tmp && mv owner.tmp owner && rm -f stop idle`)
		if got := r.s.runWake(1); got != "Could not wake session #1: its paused watcher has ended" {
			t.Fatalf("wake replied %q, want the ended reply despite the old stamp", got)
		}
	})
	t.Run("an ended waiter next to a live watcher leaves no pause behind", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		// Another watcher took the session during the wake, so the waiter ends without a stamp.
		other, err := watching.HoldWatch(&r.c.Env, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer other()
		// The held watch lock is what the wake waits on, so it waits only this long for it.
		oldLock := clienv.ResumeLockWait
		clienv.ResumeLockWait = 50 * time.Millisecond
		t.Cleanup(func() { clienv.ResumeLockWait = oldLock })
		r.wakeThroughShell(t, "rm -f stop idle")
		r.s.runWake(1)
		if _, err := os.Stat(r.path("stop")); err == nil {
			t.Fatal("the wake paused a session that a watcher holds")
		}
	})
	t.Run("nothing queued", func(t *testing.T) {
		r := newPausedWatchRig(t, "pi")
		r.run(t)
		r.pause(t)
		r.wakeThroughShell(t, "rm -f stop idle")
		if got := r.s.runWake(1); got != "Session #1 is watched again." {
			t.Fatalf("wake replied %q, want watched again", got)
		}
		waitFor(t, "the waiter to watch again", func() bool { return r.leased() })
	})
}

func TestPausedWatcherComesBackWithANewIdleWindow(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	r.run(t)
	// Nearly six quiet hours have passed before the user pauses the session.
	old := time.Now().Add(-5*time.Hour - 50*time.Minute)
	statedir.WriteFile(r.path("idle-since"), strconv.FormatInt(old.Unix(), 10)+"\n")
	r.pause(t)
	os.Remove(r.path("stop"))
	waitFor(t, "the waiter to watch again", func() bool { return r.leased() && !clienv.PauseHeld(&r.c.Env, 1) })
	if since := time.Since(watching.IdleSince(&r.c.Env, 1)); since > time.Minute {
		t.Fatalf("idle window started %v ago after the come-back, want a new one", since)
	}
}

func TestGuardAndHintStayQuietForAWaiter(t *testing.T) {
	for _, mark := range []string{"stop", "idle"} {
		t.Run(mark, func(t *testing.T) {
			r := newPausedWatchRig(t, "Claude Code")
			r.run(t)
			r.pause(t)
			if mark == "idle" {
				statedir.WriteFile(r.path("idle"), "")
				os.Remove(r.path("stop"))
			}
			r.stillRunning(t)
			var guard, hint strings.Builder
			watching.WatchGuard(&clienv.Env{Dir: r.dir, Out: &guard, Err: &guard}, strings.NewReader(`{"session_id":"own-id"}`))
			watching.ChannelHint(&clienv.Env{Dir: r.dir, Out: &hint, Err: &hint}, strings.NewReader(`{"session_id":"own-id","prompt":"<task-notification>x</task-notification>"}`))
			if guard.String() != "" || hint.String() != "" {
				t.Fatalf("guard said %q and hint said %q, want both quiet for a paused session", guard.String(), hint.String())
			}
		})
	}
}

func TestPausedWatcherThatCannotPauseEndsAsBefore(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	r.run(t)
	// Something else keeps pause.lock, so this watcher cannot become the waiter.
	other, err := watching.HoldPause(&r.c.Env, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer other()
	statedir.WriteFile(r.path("stop"), "")
	if o := r.ended(t); o.Kind != watching.WatchStopped {
		t.Fatalf("outcome %+v, want the old stop so the agent hears of it", o)
	}
}

func TestWatcherBackFromAPauseRemovesItsPIDWhenItEnds(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	// On a real machine this process's command line is the watcher's, so the come-back hold
	// would take watch.pid as already its own.
	old := platform.ProcessCommand
	platform.ProcessCommand = func(int) string { return "walkie watch 1" }
	t.Cleanup(func() { platform.ProcessCommand = old })
	r.run(t)
	r.pause(t)
	r.s.q.Append(r.s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "after", Time: time.Now().Unix(), Text: "hi"})
	os.Remove(r.path("stop"))
	r.ended(t)
	if _, err := os.Stat(r.path("watch.pid")); err == nil {
		t.Fatal("watch.pid still names a watcher that ended after its pause")
	}
}

func TestPausedWatcherWaitsOutABriefLockCheck(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	r.run(t)
	// A check like walkie ls holds pause.lock for a moment just as the watcher pauses.
	check, err := watching.HoldPause(&r.c.Env, 1)
	if err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(r.path("stop"), "")
	time.Sleep(3 * watching.LockTryGap)
	check()
	r.paused(t)
	r.stillRunning(t)
}

// A paused watcher looks at its stop and idle marks on every tick, and the tick is 200 ms. This
// test puts the real tick back, so a slower one makes the watcher miss the 1 second limit.
func TestPausedWatcherSeesMarkFast(t *testing.T) {
	realPoll := watching.PausePoll
	for _, mark := range []string{"stop", "idle"} {
		t.Run(mark+" mark", func(t *testing.T) {
			r := newPausedWatchRig(t, "Claude Code")
			watching.PausePoll = realPoll
			r.run(t)
			r.pause(t)
			// With the idle mark the stop mark goes first; the idle mark alone must hold the pause.
			if mark == "idle" {
				statedir.WriteFile(r.path("idle"), "")
				os.Remove(r.path("stop"))
				r.stillRunning(t)
			}
			os.Remove(r.path(mark))
			start := time.Now()
			waitFor(t, "the watcher to come back", func() bool { return statedir.FileExists(r.path("waiter-back")) })
			if took := time.Since(start); took > time.Second {
				t.Fatalf("the watcher took %v to see the %s mark go, want under 1s", took, mark)
			}
		})
	}
}

// The ps fork for owner liveness is the costly part of a tick. Over a window the watcher may
// ask the owner only once per watching.OwnerPoll, however many ticks pass.
func TestPausedWatcherForksRarely(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	watching.PausePoll, watching.OwnerPoll = 2*time.Millisecond, 100*time.Millisecond
	var forks atomic.Int32
	oldStart := ownership.StartTime
	ownership.StartTime = func(pid int) (string, bool) {
		forks.Add(1)
		return oldStart(pid)
	}
	t.Cleanup(func() { ownership.StartTime = oldStart })
	r.run(t)
	r.pause(t)
	forks.Store(0)
	window := time.Now()
	time.Sleep(450 * time.Millisecond)
	r.stillRunning(t)
	got, elapsed := int(forks.Load()), time.Since(window)
	// One look per watching.OwnerPoll, plus one for the edge of the window. A look on every tick would
	// be over a hundred.
	most := int(elapsed/watching.OwnerPoll) + 1
	if got < 1 || got > most {
		t.Fatalf("owner checks in %v = %d, want between 1 and %d", elapsed, got, most)
	}
}
