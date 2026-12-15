package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/platform"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// retryRig stands in for the clock and the pauses of the retry loop. A pause moves the fake
// clock by its length and returns at once, so a test spans minutes without sleeping.
type retryRig struct {
	mu     sync.Mutex
	start  time.Time
	now    time.Time
	pauses []time.Duration
	// onPause runs after each pause, on the goroutine that paused.
	onPause func(r *retryRig)
}

func newRetryRig(t *testing.T) *retryRig {
	t.Helper()
	r := &retryRig{start: time.Unix(1_000_000, 0)}
	r.now = r.start
	oldNow, oldPause := clienv.RetryNow, watching.RetryPause
	clienv.RetryNow = func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.now
	}
	watching.RetryPause = func(_ context.Context, _ *clienv.Env, _ int, d time.Duration) { r.pause(d) }
	t.Cleanup(func() { clienv.RetryNow, watching.RetryPause = oldNow, oldPause })
	return r
}

func (r *retryRig) pause(d time.Duration) {
	r.mu.Lock()
	r.pauses = append(r.pauses, d)
	r.now = r.now.Add(d)
	r.mu.Unlock()
	// A watcher that spins on a dead socket must let the test goroutine run.
	runtime.Gosched()
	if r.onPause != nil {
		r.onPause(r)
	}
}

func (r *retryRig) waits() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.pauses...)
}

func (r *retryRig) elapsed() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now.Sub(r.start)
}

// retryTestCtx ends a run that a bug would leave retrying for ever.
func retryTestCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// retryTestDir is a state folder with a session 1 and no daemon, in a short path because a
// unix socket path has a length limit.
func retryTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0700); err != nil {
		t.Fatal(err)
	}
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	noPushEnv(t)
	return dir
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// fakeDaemon is a daemon that drops, refuses and comes back. It only knows wait, and answer
// says what the nth wait gets.
type fakeDaemon struct {
	t      *testing.T
	sock   string
	answer func(wait int) (resp daemonapi.Response, hold bool)
	// dropAck says the nth wait loses its line when the ack comes in.
	dropAck func(wait int) bool

	mu    sync.Mutex
	ln    net.Listener
	conns []net.Conn
	waits int
	acks  int
}

func newFakeDaemon(t *testing.T, dir string, answer func(wait int) (daemonapi.Response, bool)) *fakeDaemon {
	f := &fakeDaemon{t: t, sock: filepath.Join(dir, "meow.sock"), answer: answer}
	t.Cleanup(func() { f.down(false) })
	return f
}

func (f *fakeDaemon) up() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ln != nil {
		return
	}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		f.t.Errorf("fake daemon cannot listen: %v", err)
		return
	}
	f.ln = ln
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns = append(f.conns, conn)
			f.mu.Unlock()
			go f.serve(conn)
		}
	}()
}

// down drops every open line and stops listening. stale leaves the socket file behind, so a
// dial is refused instead of finding nothing.
func (f *fakeDaemon) down(stale bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ln != nil {
		f.ln.(*net.UnixListener).SetUnlinkOnClose(!stale)
		f.ln.Close()
		f.ln = nil
	}
	for _, c := range f.conns {
		c.Close()
	}
	f.conns = nil
}

func (f *fakeDaemon) removeSocket() { os.Remove(f.sock) }

func (f *fakeDaemon) count() (waits, acks int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waits, f.acks
}

func (f *fakeDaemon) serve(conn net.Conn) {
	defer conn.Close()
	dec, enc := json.NewDecoder(conn), json.NewEncoder(conn)
	var req wire.Request
	if dec.Decode(&req) != nil {
		return
	}
	if req.Cmd != "wait" {
		enc.Encode(daemonapi.Response{Error: "bad request"})
		return
	}
	f.mu.Lock()
	f.waits++
	n := f.waits
	f.mu.Unlock()
	resp, hold := f.answer(n)
	if hold {
		// Silent until the line is cut.
		var next wire.Request
		dec.Decode(&next)
		return
	}
	enc.Encode(resp)
	if len(resp.Items) == 0 {
		return
	}
	var next wire.Request
	if dec.Decode(&next) == nil && next.Cmd == "ack" {
		// The daemon dies right after it got the ack: nothing is dropped, nothing is answered.
		if f.dropAck != nil && f.dropAck(n) {
			return
		}
		f.mu.Lock()
		f.acks++
		f.mu.Unlock()
		enc.Encode(daemonapi.Response{OK: true})
	}
}

// offLine is what a watcher says when the user turned the daemon off.
var offLine = "WATCHER ERROR: " + platform.ErrMeowOff.Error()

var retryItem = delivery.Routed{N: 1, Kind: "ORDER", ID: "item-1", Time: 1, Text: "after the restart"}

func confirmingAdapter() (*fixtureAdapter, func(int) harnesskit.Adapter) {
	fa := &fixtureAdapter{answers: []delivery.Admission{delivery.AdmissionConfirmed}}
	return fa, func(int) harnesskit.Adapter { return fa }
}

func secs(n ...int) []time.Duration {
	var out []time.Duration
	for _, s := range n {
		out = append(out, time.Duration(s)*time.Second)
	}
	return out
}

// The watcher reads the daemon's wait-open answer as walkie's own trouble only because both
// sides use one text. This drives a real second wait so a reword on either side shows up here.
func TestSecondWaitAnswerIsAWalkieSideFailure(t *testing.T) {
	s, _, dir := newTestServer(t)
	s.keepalive = 20 * time.Millisecond
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	first, r := waitConn(t, sock, "wait", 1)
	// A keepalive proves the first wait holds the slot before the second one dials.
	first.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := r.ReadBytes('\n'); err != nil {
		t.Fatalf("first wait: %v", err)
	}
	c2, r2 := waitConn(t, sock, "wait", 1)
	got := nextLine(t, c2, r2)
	if got.OK || !strings.HasSuffix(got.Error, daemonapi.WaitOpenText) {
		t.Fatalf("second wait %+v", got)
	}
	if !watching.IsWalkieSideFailure(errors.New(got.Error)) {
		t.Fatalf("the daemon's answer %q is not a walkie-side failure", got.Error)
	}
}

// The daemon drops the line mid-wait, refuses the dial, loses its socket, then comes back with
// a reply that was queued after the restart. The watcher must still be there to take it.
func TestWatchRetryOutlivesADaemonRestartAndDeliversTheNextItem(t *testing.T) {
	dir := retryTestDir(t)
	f := newFakeDaemon(t, dir, func(wait int) (daemonapi.Response, bool) {
		if wait == 1 {
			return daemonapi.Response{}, true
		}
		return daemonapi.Response{OK: true, Items: []delivery.Routed{retryItem}}, false
	})
	f.up()
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	rig := newRetryRig(t)
	rig.onPause = func(r *retryRig) {
		// The lease must keep saying "watched" through every failure.
		if !clienv.Watched(&c.Env, 1) {
			t.Errorf("the lease was gone after %d pauses", len(r.waits()))
		}
		switch len(r.waits()) {
		case 2:
			f.removeSocket()
		case 4:
			f.up()
		}
	}
	fa, adapterOf := confirmingAdapter()
	done := make(chan watching.WatchOutcome, 1)
	go func() { done <- watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf) }()

	waitFor(t, "the first wait", func() bool { w, _ := f.count(); return w == 1 })
	// A stale socket file: the dial is refused. Later the file is gone: the dial finds nothing.
	f.down(true)

	var got watching.WatchOutcome
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher never ended")
	}
	if got.Kind != watching.WatchAcked || !reflect.DeepEqual(got.Confirmed, []string{"item-1"}) {
		t.Fatalf("outcome %+v, want the item after the restart delivered and acked", got)
	}
	if want := secs(1, 2, 4, 8); !reflect.DeepEqual(rig.waits(), want) {
		t.Errorf("pauses %v, want %v", rig.waits(), want)
	}
	if len(fa.calls) != 1 {
		t.Errorf("the harness got %v, want the item once", fa.calls)
	}
	if _, acks := f.count(); acks != 1 {
		t.Errorf("acks %d, want 1", acks)
	}
}

// The daemon drops the line right after it got the ack. The queue still holds the batch, so the
// next wait brings it back; the harness already has it, so it is acked without a second handoff.
func TestWatchRetryRetriesALostAckWithoutDeliveringTwice(t *testing.T) {
	fastPoll(t)
	dir := retryTestDir(t)
	f := newFakeDaemon(t, dir, func(wait int) (daemonapi.Response, bool) {
		if wait <= 2 {
			return daemonapi.Response{OK: true, Items: []delivery.Routed{retryItem}}, false
		}
		return daemonapi.Response{}, true
	})
	f.dropAck = func(wait int) bool { return wait == 1 }
	f.up()
	rig := newRetryRig(t)
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	fa, adapterOf := confirmingAdapter()
	done := make(chan watching.WatchOutcome, 1)
	go func() { done <- watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf) }()

	waitFor(t, "the second batch to be acked", func() bool { _, a := f.count(); return a == 1 })
	writeStopMark(t, dir)
	select {
	case got := <-done:
		if got.Kind != watching.WatchStopped {
			t.Fatalf("outcome %+v, want the watcher to live on until the stop mark", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher never ended")
	}
	if len(fa.calls) != 1 {
		t.Errorf("the harness got %v, want the item once", fa.calls)
	}
	if want := secs(1); !reflect.DeepEqual(rig.waits(), want) {
		t.Errorf("pauses %v, want %v", rig.waits(), want)
	}
}

// The wait starts at 1 s, doubles up to 60 s and starts over after a batch reaches the daemon.
func TestWatchRetryWaitsDoubleToTheCapAndResetAfterABatch(t *testing.T) {
	dir := retryTestDir(t)
	f := newFakeDaemon(t, dir, func(wait int) (daemonapi.Response, bool) {
		if wait == 1 {
			// A batch that reaches the daemon and has nothing in it.
			return daemonapi.Response{OK: true}, false
		}
		return daemonapi.Response{}, true
	})
	old := watching.RetryAlarmAfter
	watching.RetryAlarmAfter = 1000 * time.Hour
	t.Cleanup(func() { watching.RetryAlarmAfter = old })
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	rig := newRetryRig(t)
	rig.onPause = func(r *retryRig) {
		if len(r.waits()) == 8 {
			f.up()
		}
	}
	_, adapterOf := confirmingAdapter()
	done := make(chan watching.WatchOutcome, 1)
	go func() { done <- watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf) }()

	waitFor(t, "the second wait", func() bool { w, _ := f.count(); return w == 2 })
	f.down(false)
	waitFor(t, "a pause after the drop", func() bool { return len(rig.waits()) >= 9 })
	writeStopMark(t, dir)
	select {
	case got := <-done:
		if got.Kind != watching.WatchStopped {
			t.Fatalf("outcome %+v, want stopped", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher never ended")
	}
	waits := rig.waits()
	if want := secs(1, 2, 4, 8, 16, 32, 60, 60, 1); !reflect.DeepEqual(waits[:9], want) {
		t.Errorf("pauses %v, want %v", waits[:9], want)
	}
}

func writeStopMark(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

// Everything that is not walkie's own trouble ends the watcher at once, with today's line.
func TestWatchRetryEndsOnEverythingThatIsNotWalkieSide(t *testing.T) {
	run := func(t *testing.T, dir string) (watching.WatchOutcome, *retryRig) {
		rig := newRetryRig(t)
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
		_, adapterOf := confirmingAdapter()
		return watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf), rig
	}
	t.Run("meow-off mark", func(t *testing.T) {
		dir := retryTestDir(t)
		os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600)
		got, rig := run(t, dir)
		if got.Kind != watching.WatchError || got.ErrLine != offLine || len(rig.waits()) != 0 {
			t.Fatalf("outcome %+v after pauses %v, want today's line at once", got, rig.waits())
		}
	})
	t.Run("meow-off mark with a reason", func(t *testing.T) {
		dir := retryTestDir(t)
		outdated := platform.OffState{Reason: platform.OffOutdated, Stopped: time.Now()}
		if err := platform.WriteOffMark(dir, outdated); err != nil {
			t.Fatal(err)
		}
		got, rig := run(t, dir)
		if want := "WATCHER ERROR: " + outdated.Line(time.Now()); got.Kind != watching.WatchError || got.ErrLine != want || len(rig.waits()) != 0 {
			t.Fatalf("outcome %+v after pauses %v, want %q at once", got, rig.waits(), want)
		}
	})
	t.Run("mark set while retrying", func(t *testing.T) {
		dir := retryTestDir(t)
		rig := newRetryRig(t)
		rig.onPause = func(*retryRig) { os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600) }
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
		_, adapterOf := confirmingAdapter()
		got := watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf)
		if got.Kind != watching.WatchError || got.ErrLine != offLine || len(rig.waits()) != 1 {
			t.Fatalf("outcome %+v after pauses %v, want one retry and then today's line", got, rig.waits())
		}
	})
	t.Run("stop mark", func(t *testing.T) {
		dir := retryTestDir(t)
		rig := newRetryRig(t)
		rig.onPause = func(*retryRig) { writeStopMark(t, dir) }
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
		_, adapterOf := confirmingAdapter()
		if got := watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf); got.Kind != watching.WatchStopped {
			t.Fatalf("outcome %+v, want stopped", got)
		}
	})
	t.Run("stop and off marks set while retrying", func(t *testing.T) {
		// An update stops each session, then turns the daemon off. The watcher must wait in
		// its pause, so the resume after the update finds it.
		for _, order := range []string{"stop then off", "off then stop"} {
			t.Run(order, func(t *testing.T) {
				dir := retryTestDir(t)
				rig := newRetryRig(t)
				rig.onPause = func(*retryRig) {
					if order == "stop then off" {
						writeStopMark(t, dir)
						os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600)
					} else {
						os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600)
						writeStopMark(t, dir)
					}
				}
				c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
				_, adapterOf := confirmingAdapter()
				if got := watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf); got.Kind != watching.WatchStopped {
					t.Fatalf("outcome %+v, want stopped so the watcher waits out the update", got)
				}
			})
		}
	})
	t.Run("session gone", func(t *testing.T) {
		dir := retryTestDir(t)
		rig := newRetryRig(t)
		rig.onPause = func(*retryRig) { os.RemoveAll(filepath.Join(dir, "sessions", "1")) }
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
		_, adapterOf := confirmingAdapter()
		got := watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf)
		if got.Kind != watching.WatchError || got.ErrLine != "WATCHER ERROR: session #1 does not exist; run walkie start first" {
			t.Fatalf("outcome %+v, want the missing session line", got)
		}
	})
	t.Run("another watcher holds the session", func(t *testing.T) {
		dir := retryTestDir(t)
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
		release, err := watching.HoldWatch(&c.Env, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		got, rig := run(t, dir)
		if got.Kind != watching.WatchError || !strings.Contains(got.ErrLine, "already has a watcher") || len(rig.waits()) != 0 {
			t.Fatalf("outcome %+v after pauses %v, want the watcher line at once", got, rig.waits())
		}
	})
	t.Run("any other daemon error", func(t *testing.T) {
		dir := retryTestDir(t)
		f := newFakeDaemon(t, dir, func(int) (daemonapi.Response, bool) { return daemonapi.Response{Error: "bad request"}, false })
		f.up()
		got, rig := run(t, dir)
		if got.Kind != watching.WatchError || got.ErrLine != "WATCHER ERROR: bad request" || len(rig.waits()) != 0 {
			t.Fatalf("outcome %+v after pauses %v, want the daemon's line at once", got, rig.waits())
		}
	})
	t.Run("a one-pass read does not retry", func(t *testing.T) {
		dir := retryTestDir(t)
		rig := newRetryRig(t)
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
		_, adapterOf := confirmingAdapter()
		got := watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, true, adapterOf)
		if got.Kind != watching.WatchError || len(rig.waits()) != 0 {
			t.Fatalf("outcome %+v after pauses %v, want the error at once", got, rig.waits())
		}
	})
}

// switchDaemon is the real daemon on a socket that a test can take down and put back.
type switchDaemon struct {
	s    *server
	sock string
	mu   sync.Mutex
	ln   net.Listener
}

func (d *switchDaemon) up() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ln != nil {
		return
	}
	ln, err := platform.ListenSocket(d.sock)
	if err != nil {
		panic(err)
	}
	d.ln = ln
	go d.s.serve(ln)
}

func (d *switchDaemon) down() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ln != nil {
		d.ln.Close()
		d.ln = nil
	}
}

// downThenUp runs a foreground watcher over a real daemon that is down from the start and comes
// back once the fake clock has moved upAfter. The session's pushes are off.
func downThenUp(t *testing.T, upAfter time.Duration) (watching.WatchOutcome, *retryRig, *fakeWA, *noticeServer) {
	t.Helper()
	c, wa, ntfy, rig := downDaemonSetup(t, upAfter, true)
	_, adapterOf := confirmingAdapter()
	return watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf), rig, wa, ntfy
}

// downDaemonSetup builds the real daemon, takes it down and arms the fake clock to bring it
// back after upAfter. withItem queues one order; without it the wait stays open and quiet,
// and the daemon sends a keepalive every few milliseconds.
func downDaemonSetup(t *testing.T, upAfter time.Duration, withItem bool) (*cli, *fakeWA, *noticeServer, *retryRig) {
	t.Helper()
	noPushEnv(t)
	s, wa, dir := newTestServer(t)
	s.keepalive = 5 * time.Millisecond
	d := &switchDaemon{s: s, sock: filepath.Join(dir, "meow.sock")}
	d.up()
	t.Cleanup(d.down)
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "work")
	ntfy := pushTo(t, dir)
	if code, _, errOut := runTestCLI(t, dir, "notification", "1", "off"); code != 0 {
		t.Fatalf("notification off: %d %q", code, errOut)
	}
	if withItem {
		s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "item-1", Time: time.Now().Unix(), Text: "one"})
	}
	wa.sent, wa.ids = nil, nil
	d.down()
	rig := newRetryRig(t)
	rig.onPause = func(r *retryRig) {
		if r.elapsed() >= upAfter {
			d.up()
		}
	}
	return &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}, wa, ntfy, rig
}

// fastPoll makes an open wait look for its stop mark every few milliseconds.
func readSessionFileQuiet(dir string, n int, name string) string {
	data, _ := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(n), name))
	return string(data)
}

func fastPoll(t *testing.T) {
	t.Helper()
	old := watching.WatchPoll
	watching.WatchPoll = 5 * time.Millisecond
	t.Cleanup(func() { watching.WatchPoll = old })
}

// The message that the watcher is back goes out on the first answer from the daemon, a
// keepalive here, while the wait is still open and no batch has come.
func TestWatchRetrySaysBackOnTheFirstKeepalive(t *testing.T) {
	fastPoll(t)
	c, wa, ntfy, _ := downDaemonSetup(t, 130*time.Second, false)
	_, adapterOf := confirmingAdapter()
	before := len(readSessionFileQuiet(c.Dir, 1, "sent-ids"))
	done := make(chan watching.WatchOutcome, 1)
	go func() { done <- watching.WatchRunWith(&c.Env, retryTestCtx(t), 1, false, adapterOf) }()

	// The only group message the watcher can send is that one: the alarm went out as a push
	// while the daemon was down. The send writes its id here.
	waitFor(t, "the connected again message", func() bool {
		return len(readSessionFileQuiet(c.Dir, 1, "sent-ids")) > before
	})
	// The wait is still open: the message did not wait for a batch.
	select {
	case got := <-done:
		t.Fatalf("the watcher ended before the stop mark: %+v", got)
	default:
	}
	writeStopMark(t, c.Dir)
	if got := <-done; got.Kind != watching.WatchStopped {
		t.Fatalf("outcome %+v, want stopped", got)
	}
	if n := countContaining(wa.sent, "connected again"); n != 1 {
		t.Errorf("group messages %q: %d say connected again, want exactly one", wa.sent, n)
	}
	if pushes := ntfy.got(); len(pushes) != 1 {
		t.Errorf("pushes %+v, want only the alarm", pushes)
	}
}

func countContaining(lines []string, part string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}

// After 2 minutes of failure there is one emergency push, even with the session's pushes off.
// The first batch that reaches the daemon after it puts one message in the group, no push.
func TestWatchRetryAlarmsOnceAfterTwoMinutesAndSaysWhenBack(t *testing.T) {
	got, rig, wa, ntfy := downThenUp(t, 130*time.Second)
	if got.Kind != watching.WatchAcked {
		t.Fatalf("outcome %+v, want the item delivered once the daemon is back", got)
	}
	// The last pause before the alarm is cut short so the alarm lands at 2 minutes sharp.
	if want := secs(1, 2, 4, 8, 16, 32, 57, 60); !reflect.DeepEqual(rig.waits(), want) {
		t.Errorf("pauses %v, want %v", rig.waits(), want)
	}
	pushes := ntfy.got()
	if len(pushes) != 1 {
		t.Fatalf("pushes %+v, want exactly one emergency push", pushes)
	}
	if pushes[0].priority != "high" || !strings.Contains(pushes[0].body, "cannot reach the walkie daemon") {
		t.Errorf("push %+v, want a loud one that says the daemon cannot be reached", pushes[0])
	}
	if n := countContaining(wa.sent, "connected again"); n != 1 {
		t.Errorf("group messages %q: %d say connected again, want exactly one", wa.sent, n)
	}
	if n := countContaining(wa.sent, "cannot reach"); n != 0 {
		t.Errorf("the alarm cannot reach a group while the daemon is down: %q", wa.sent)
	}
}

// A failure that ends before 2 minutes sends nothing at all.
func TestWatchRetryShortFailureSendsNothing(t *testing.T) {
	got, rig, wa, ntfy := downThenUp(t, 7*time.Second)
	if got.Kind != watching.WatchAcked {
		t.Fatalf("outcome %+v, want the item delivered", got)
	}
	if want := secs(1, 2, 4); !reflect.DeepEqual(rig.waits(), want) {
		t.Errorf("pauses %v, want %v", rig.waits(), want)
	}
	if pushes := ntfy.got(); len(pushes) != 0 {
		t.Errorf("pushes %+v, want none", pushes)
	}
	if countContaining(wa.sent, "connected again") != 0 || countContaining(wa.sent, "cannot reach") != 0 {
		t.Errorf("group messages %q, want no notice", wa.sent)
	}
}

// The good-news notice is quiet. With the link down it fails without a word to the phone.
func TestRetryReachedOnALinkDownGroupPushesNothing(t *testing.T) {
	_, n, dir := linkDownRig(t)
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	watching.RetryReached(&c.Env, 1, &watching.RetryState{Alarmed: true})
	settleDaemon(t, dir)
	if pushes := n.got(); len(pushes) != 0 {
		t.Fatalf("pushes %+v, want none for the connected-again notice", pushes)
	}
}

// The real start runs this executable as a daemon. In a test that is the test binary, which
// would run the whole suite again in the background, so no test starts a real one.
func init() {
	watching.WatchStartDaemon = func(context.Context, *clienv.Env) error { return nil }
}

// A watcher whose daemon is down and not turned off starts it, without waiting for it, and
// then backs off as before. Nothing else starts a daemon.
func TestWatchRetryStartsADaemonThatIsDown(t *testing.T) {
	noDaemon := watching.ErrorOutcome("%v", daemonapi.ErrNoDaemon)
	noDaemon.Retry = true
	noAnswer := watching.ErrorOutcome("%v", watching.ErrNoAnswer)
	noAnswer.Retry = true
	waitOpen := watching.ErrorOutcome("%s", daemonapi.WaitOpenText)
	waitOpen.Retry = true
	cases := []struct {
		name    string
		failed  watching.WatchOutcome
		mark    string // a file to write in the state folder first, relative to it
		starts  int
		paused  bool
		endKind watching.WatchKind
	}{
		{"no daemon", noDaemon, "", 1, true, ""},
		{"no daemon, turned off", noDaemon, "meow-off", 0, false, watching.WatchError},
		{"no answer from a daemon that is up", noAnswer, "", 0, true, ""},
		{"a wait still open", waitOpen, "", 0, true, ""},
		{"no daemon, session stopped", noDaemon, "sessions/1/stop", 0, false, watching.WatchStopped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := retryTestDir(t)
			if tc.mark != "" {
				if err := os.WriteFile(filepath.Join(dir, tc.mark), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			starts := 0
			old := watching.WatchStartDaemon
			watching.WatchStartDaemon = func(context.Context, *clienv.Env) error { starts++; return nil }
			t.Cleanup(func() { watching.WatchStartDaemon = old })
			c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
			paused := false
			end := watching.RetryFailure(&c.Env, context.Background(), 1, &watching.RetryState{}, tc.failed, func(context.Context, time.Duration) { paused = true })
			if starts != tc.starts {
				t.Fatalf("start called %d times, want %d", starts, tc.starts)
			}
			if paused != tc.paused {
				t.Fatalf("paused %v, want %v", paused, tc.paused)
			}
			if tc.endKind == "" && end != nil || tc.endKind != "" && (end == nil || end.Kind != tc.endKind) {
				t.Fatalf("outcome %+v, want end kind %q", end, tc.endKind)
			}
		})
	}
}

// A start that fails is told once per run of failures, and the back-off goes on.
func TestWatchRetryLogsAFailedDaemonStartOncePerRun(t *testing.T) {
	dir := retryTestDir(t)
	old := watching.WatchStartDaemon
	watching.WatchStartDaemon = func(context.Context, *clienv.Env) error { return errors.New("cannot start") }
	t.Cleanup(func() { watching.WatchStartDaemon = old })
	var errOut strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: &errOut}}
	failed := watching.ErrorOutcome("%v", daemonapi.ErrNoDaemon)
	failed.Retry = true
	st := &watching.RetryState{}
	pauses := 0
	for range 3 {
		if end := watching.RetryFailure(&c.Env, context.Background(), 1, st, failed, func(context.Context, time.Duration) { pauses++ }); end != nil {
			t.Fatalf("a failed start ended the watcher: %+v", end)
		}
	}
	if pauses != 3 {
		t.Fatalf("paused %d times, want 3", pauses)
	}
	if got := strings.Count(errOut.String(), "cannot start the walkie daemon"); got != 1 {
		t.Fatalf("stderr %q, want the failed start told once", errOut.String())
	}
	// A batch that gets through ends the run, so the next failed start is told again.
	watching.RetryReached(&c.Env, 1, st)
	watching.RetryFailure(&c.Env, context.Background(), 1, st, failed, func(context.Context, time.Duration) {})
	if got := strings.Count(errOut.String(), "cannot start the walkie daemon"); got != 2 {
		t.Fatalf("stderr %q, want the failed start told again in a new run", errOut.String())
	}
}
