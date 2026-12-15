package platform

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testLifecycle is a lifecycle whose socket answers only when a test says so, so a start can
// be counted and a failure can be staged without a real daemon.
func testLifecycle(t *testing.T) (*Lifecycle, *atomic.Bool, *atomic.Int32) {
	t.Helper()
	alive := &atomic.Bool{}
	starts := &atomic.Int32{}
	l := NewLifecycle(t.TempDir())
	l.Ready = 2 * time.Second
	l.Alive = func(context.Context) bool { return alive.Load() }
	return l, alive, starts
}

func TestLifecycleEnsureStartsOneDaemon(t *testing.T) {
	l, alive, starts := testLifecycle(t)
	l.Start = func(context.Context) error {
		starts.Add(1)
		// A slow start is what makes a second caller race the first.
		time.Sleep(50 * time.Millisecond)
		alive.Store(true)
		return nil
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = l.Ensure(context.Background())
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d got %v, want one shared daemon", i, err)
		}
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("concurrent starts ran the daemon %d times, want 1", got)
	}
}

// A stale socket does not stop a start. The daemon clears it in listen, under its own lock.
func TestLifecycleStartsPastAStaleSocket(t *testing.T) {
	l, alive, _ := testLifecycle(t)
	if err := os.WriteFile(l.socket, []byte("a daemon that died"), 0600); err != nil {
		t.Fatal(err)
	}
	started := false
	l.Start = func(context.Context) error {
		started = true
		alive.Store(true)
		return nil
	}
	if err := l.Ensure(context.Background()); err != nil {
		t.Fatalf("ensure with a stale socket: %v", err)
	}
	if !started {
		t.Fatal("a stale socket kept the daemon from starting")
	}
}

func TestLifecycleStartFailureLeavesNoRunningState(t *testing.T) {
	l, alive, _ := testLifecycle(t)
	boom := errors.New("daemon refused to start")
	l.Start = func(context.Context) error { return boom }
	if err := l.Ensure(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("ensure got %v, want the start error", err)
	}
	if alive.Load() {
		t.Fatal("a failed start must not report a running daemon")
	}
}

func TestLifecycleStartTimeoutIsAnError(t *testing.T) {
	l, _, _ := testLifecycle(t)
	l.Ready = 100 * time.Millisecond
	l.Start = func(context.Context) error { return nil } // returns at once and never answers
	err := l.Ensure(context.Background())
	if err == nil {
		t.Fatal("a daemon that never answers must be a start failure")
	}
}

func TestLifecycleCancelledStartStops(t *testing.T) {
	l, _, _ := testLifecycle(t)
	ctx, cancel := context.WithCancel(context.Background())
	l.Start = func(ctx context.Context) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}
	if err := l.Ensure(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ensure got %v, want a cancellation", err)
	}
}

func TestLifecycleProbeKeepsABusyDaemon(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "wm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "meow.sock")
	// A daemon in the middle of a long send accepts the connection but answers late, so the
	// dial alone is what says it is there.
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// A daemon busy in a long send answers late; the probe must not need the answer.
			conn.Close()
		}
	}()
	if !ProbeDaemon(context.Background(), socket) {
		t.Fatal("a daemon that accepts but answers late is still running")
	}
	// A file left by a daemon that died is no daemon.
	stale := filepath.Join(dir, "dead.sock")
	if err := os.WriteFile(stale, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if ProbeDaemon(context.Background(), stale) {
		t.Fatal("a socket file with nothing behind it is not a daemon")
	}
}

func TestLifecycleDaemonLockIsOneOwner(t *testing.T) {
	dir := t.TempDir()
	release, err := DaemonLock(dir)
	if err != nil {
		t.Fatalf("first daemon lock: %v", err)
	}
	if _, err := DaemonLock(dir); err == nil {
		t.Fatal("a second daemon must not take the same state folder")
	}
	release()
	release2, err := DaemonLock(dir)
	if err != nil {
		t.Fatalf("the lock should come free with its daemon: %v", err)
	}
	release2()
}

func TestLifecycleKillSwitchStopsTheStart(t *testing.T) {
	replaced := OffState{Reason: OffReplaced, Stopped: time.Now()}
	rows := []struct {
		name string
		mark func(dir string) error
		// line is the whole error a caller prints.
		line string
	}{
		{"the user's own off", func(dir string) error { return os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600) }, ErrMeowOff.Error()},
		{"a mark with a reason", func(dir string) error { return WriteOffMark(dir, replaced) }, replaced.Line(time.Now())},
		{"a mark walkie cannot read", func(dir string) error { return os.WriteFile(filepath.Join(dir, "meow-off"), []byte("{"), 0600) }, ErrMeowOff.Error()},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			l, alive, starts := testLifecycle(t)
			l.Start = func(context.Context) error {
				starts.Add(1)
				alive.Store(true)
				return nil
			}
			if err := row.mark(l.dir); err != nil {
				t.Fatal(err)
			}
			err := l.Ensure(context.Background())
			if !errors.Is(err, ErrMeowOff) {
				t.Fatalf("ensure got %v, want the kill switch", err)
			}
			if err.Error() != row.line {
				t.Fatalf("ensure says %q, want %q", err.Error(), row.line)
			}
			if starts.Load() != 0 {
				t.Fatal("the kill switch must keep the daemon from starting")
			}
		})
	}
}

// Ensure never removes the socket: a daemon the login agent started may have made it after
// the probe, and listen clears a stale one under the daemon lock.
func TestEnsureLeavesTheSocketAlone(t *testing.T) {
	dir := t.TempDir()
	l := &Lifecycle{
		dir:    dir,
		socket: filepath.Join(dir, "meow.sock"),
		lock:   filepath.Join(dir, "lifecycle.lock"),
		Alive:  func(context.Context) bool { return false },
		Ready:  10 * time.Millisecond,
	}
	if err := os.WriteFile(l.socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(l.socket)
	if err != nil {
		t.Fatal(err)
	}
	l.Start = func(context.Context) error { return nil }
	_ = l.Ensure(context.Background())
	after, err := os.Stat(l.socket)
	if err != nil {
		t.Fatalf("the socket is gone after ensure: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("ensure replaced the socket file")
	}
}
