package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// streamRig runs `walkie watch 1 --stream` in a goroutine against the test daemon, with a fake
// clock, so a test spans an hour without waiting for it.
type streamRig struct {
	*pausedWatchRig
	clock       *retryRig
	out, errOut *lockedBuffer
	done        chan int
	gone        chan struct{}
	// pauses are the waits the stream asked for while it held lines back.
	pauses []time.Duration
}

func newStreamRig(t *testing.T) *streamRig {
	t.Helper()
	r := &streamRig{pausedWatchRig: newPausedWatchRig(t, "Claude Code"), clock: newRetryRig(t), out: &lockedBuffer{}, errOut: &lockedBuffer{}}
	// The session was made on the real clock, so the fake one starts at the real time.
	r.clock.mu.Lock()
	r.clock.now = time.Now()
	r.clock.start = r.clock.now
	r.clock.mu.Unlock()
	r.pausedWatchRig.c = &cli{Env: clienv.Env{Dir: r.dir, Out: r.out, Err: r.errOut}}
	return r
}

// advance moves the fake clock.
func (r *streamRig) advance(d time.Duration) {
	r.clock.mu.Lock()
	defer r.clock.mu.Unlock()
	r.clock.now = r.clock.now.Add(d)
}

// start runs the stream on its own and stops it when the test ends.
func (r *streamRig) start(t *testing.T, extra ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.done = make(chan int, 1)
	r.gone = make(chan struct{})
	gone := r.gone
	go func() {
		defer close(gone)
		r.done <- watching.Watch(&r.c.Env, ctx, append([]string{"1", "--stream"}, extra...))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-gone:
		case <-time.After(5 * time.Second):
		}
	})
}

// exited waits for the stream to end and gives its exit code.
func (r *streamRig) exited(t *testing.T) int {
	t.Helper()
	select {
	case code := <-r.done:
		return code
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end")
	}
	return -1
}

// running fails when the stream has ended.
func (r *streamRig) running(t *testing.T) {
	t.Helper()
	select {
	case code := <-r.done:
		t.Fatalf("the stream ended with exit %d (out %q err %q), want it still running", code, r.out.String(), r.errOut.String())
	default:
	}
}

// queue puts one order per id in the session's queue.
func (r *streamRig) queue(ids ...string) {
	for _, id := range ids {
		r.s.q.Append(r.s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: id, Time: time.Now().Unix(), Text: "text " + id})
	}
}

func (r *streamRig) printed(id string) bool {
	return strings.Contains(r.out.String(), "ORDER | "+id+" |")
}

func (r *streamRig) record(t *testing.T, id string) delivery.Record {
	t.Helper()
	rec, err := delivery.NewStore(r.dir).Load(1, id)
	if err != nil {
		t.Fatalf("record %s: %v", id, err)
	}
	return rec
}

// noted says whether one history line of the record ends with or holds the text.
func noted(rec delivery.Record, text string) bool {
	for _, line := range rec.History {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

// holdBack makes the stream's pauses instant: each one moves the fake clock and is recorded
// with what the stream had printed when it paused.
func (r *streamRig) holdBack(t *testing.T) *[]string {
	t.Helper()
	var seen []string
	old := watching.StreamPause
	watching.StreamPause = func(_ context.Context, _ *clienv.Env, _ int, d time.Duration) {
		r.pauses = append(r.pauses, d)
		seen = append(seen, r.out.String())
		r.advance(d)
	}
	t.Cleanup(func() { watching.StreamPause = old })
	return &seen
}

func TestStreamPrintsTwoBatchesWithoutExiting(t *testing.T) {
	r := newStreamRig(t)
	r.queue("item-1")
	r.start(t)
	waitFor(t, "the first line", func() bool { return r.printed("item-1") })
	waitFor(t, "item-1 to be confirmed", func() bool { return r.record(t, "item-1").State == delivery.AdmissionConfirmed })
	if rec := r.record(t, "item-1"); !noted(rec, "confirmed: printed to a stream") {
		t.Fatalf("history %q, want the stream note", rec.History)
	}
	// The batch is acked and the stream waits again, still holding the lease.
	waitFor(t, "the queue to be acked", func() bool { return len(queuedIDs(t, r.dir)) == 0 })
	waitFor(t, "the lease", r.leased)
	r.running(t)

	r.queue("item-2")
	waitFor(t, "the second line", func() bool { return r.printed("item-2") })
	waitFor(t, "item-2 to be confirmed", func() bool { return r.record(t, "item-2").State == delivery.AdmissionConfirmed })
	if got := strings.Count(r.out.String(), "ORDER | "); got != 2 {
		t.Fatalf("printed %d item lines, want 2 (out %q)", got, r.out.String())
	}
	if !r.leased() {
		t.Fatal("the stream let go of its lease between batches")
	}
	r.running(t)
	if r.errOut.String() != "" {
		t.Fatalf("stderr %q, want nothing", r.errOut.String())
	}
}

// failAfter is a stdout whose first ok writes work and every later one fails.
type failAfter struct {
	mu    sync.Mutex
	ok    int
	calls int
	got   bytes.Buffer
}

var errReaderGone = errors.New("the reader is gone")

func (w *failAfter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	if w.calls > w.ok {
		return 0, errReaderGone
	}
	return w.got.Write(p)
}

func TestStreamFailedWriteLeavesTheItemUncertainAndExitsThree(t *testing.T) {
	r := newStreamRig(t)
	w := &failAfter{ok: 1}
	r.pausedWatchRig.c = &cli{Env: clienv.Env{Dir: r.dir, Out: w, Err: r.errOut}}
	r.queue("item-1", "item-2", "item-3")
	r.start(t)
	if code := r.exited(t); code != 3 {
		t.Fatalf("exit %d, want 3 (err %q)", code, r.errOut.String())
	}
	// The line that reached the reader counts as read; the one that did not stays uncertain
	// with the reason; the one after it was never touched.
	if rec := r.record(t, "item-1"); rec.State != delivery.AdmissionConfirmed {
		t.Fatalf("item-1 is %q, want confirmed", rec.State)
	}
	rec := r.record(t, "item-2")
	if rec.State != delivery.AdmissionUncertain || !noted(rec, "uncertain: ") || !noted(rec, errReaderGone.Error()) {
		t.Fatalf("item-2 is %q with history %q, want uncertain and the reason", rec.State, rec.History)
	}
	if _, err := delivery.NewStore(r.dir).Load(1, "item-3"); err == nil {
		t.Fatal("item-3 got a record though nothing was printed for it")
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 3 {
		t.Fatalf("queue holds %v, want all three kept", ids)
	}
	// Stdout is gone, so nothing more is written there; the reason goes to stderr.
	if w.calls != 2 || strings.Count(w.got.String(), "\n") != 1 {
		t.Fatalf("stdout saw %d writes and %q, want the one good line and one failed try", w.calls, w.got.String())
	}
	if !strings.Contains(r.errOut.String(), errReaderGone.Error()) {
		t.Fatalf("stderr %q, want the reason", r.errOut.String())
	}
	if r.leased() {
		t.Fatal("the stream kept its lease after it ended")
	}
}

// A reader that is gone on the last line, or on a notice, must not let the queue drop the item:
// the next stream has to show it again.
func TestStreamKeepsTheQueueItemWhenTheLastWriteFails(t *testing.T) {
	for _, name := range []string{"a fresh line", "an uncertain notice"} {
		t.Run(name, func(t *testing.T) {
			r := newStreamRig(t)
			if name == "an uncertain notice" {
				store := delivery.NewStore(r.dir)
				store.Begin(delivery.Record{Session: 1, Source: "item-1", Group: "g", Harness: "Claude Code", Text: "old"})
				store.Mark(1, "item-1", delivery.AdmissionUncertain, "waiting for the agent's confirmation")
			}
			r.pausedWatchRig.c = &cli{Env: clienv.Env{Dir: r.dir, Out: &failAfter{}, Err: r.errOut}}
			r.queue("item-1")
			r.start(t)
			if code := r.exited(t); code != 3 {
				t.Fatalf("exit %d, want 3 (err %q)", code, r.errOut.String())
			}
			if ids := queuedIDs(t, r.dir); len(ids) != 1 {
				t.Fatalf("queue holds %v, want item-1 kept", ids)
			}
			if rec := r.record(t, "item-1"); rec.State != delivery.AdmissionUncertain {
				t.Fatalf("item-1 is %q, want uncertain", rec.State)
			}
		})
	}
}

// TestStreamChildProcess is walkie itself, run by the closed-pipe test below.
func TestStreamChildProcess(t *testing.T) {
	if os.Getenv("WALKIE_STREAM_CHILD") != "1" {
		t.Skip("only runs as the child of a closed-pipe test")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	// A child that finds no daemon must not start one: that would be the test binary.
	watching.WatchStartDaemon = func(context.Context, *clienv.Env) error { return nil }
	os.Exit(cmdline.RunCLI(context.Background(), args, os.Stdin, os.Stdout, os.Stderr))
}

func TestStreamClosedPipeExitsThreeInsteadOfDyingFromSIGPIPE(t *testing.T) {
	_, _, dir, _ := watchTestSession(t, "hello")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Nobody reads this pipe, so the first line the child prints meets a closed pipe.
	reader.Close()
	var errOut bytes.Buffer
	cmd := exec.Command(os.Args[0], "-test.run=^TestStreamChildProcess$", "--", "watch", "1", "--stream")
	cmd.Env = append(os.Environ(), "WALKIE_STREAM_CHILD=1", "WALKIE_STATE="+dir)
	cmd.Stdout, cmd.Stderr = writer, &errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err = <-waited:
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the child never ended")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("child ended with %v (stderr %q), want exit 3 and not a signal", err, errOut.String())
	}
	rec, lerr := delivery.NewStore(dir).Load(1, "item-1")
	if lerr != nil || rec.State != delivery.AdmissionUncertain || !noted(rec, "broken pipe") {
		t.Fatalf("record %+v %v, want uncertain with the broken pipe as the reason", rec, lerr)
	}
	if !strings.Contains(errOut.String(), "broken pipe") {
		t.Fatalf("stderr %q, want the reason", errOut.String())
	}
	if ids := queuedIDs(t, dir); len(ids) != 1 {
		t.Fatalf("queue holds %v, want the item kept", ids)
	}
}

func TestStreamPrintsAnItemUncertainAtStartOnceAndGoesOn(t *testing.T) {
	r := newStreamRig(t)
	store := delivery.NewStore(r.dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "item-1", Group: "g", Harness: "Claude Code", Text: "first words"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "item-1", delivery.AdmissionUncertain, "waiting for the agent's confirmation"); err != nil {
		t.Fatal(err)
	}
	r.queue("item-1")
	r.start(t)
	want := "item-1 is uncertain; resolve it with walkie replies 1 accepted|retry item-1\n  said: " + watching.QuotedReply("first words") + "\n"
	waitFor(t, "the uncertain notice", func() bool { return strings.Contains(r.out.String(), want) })
	// The stream does not end over it: a new item still comes through.
	r.queue("item-2")
	waitFor(t, "the new line", func() bool { return r.printed("item-2") })
	waitFor(t, "item-2 to be confirmed", func() bool { return r.record(t, "item-2").State == delivery.AdmissionConfirmed })
	r.running(t)
	if got := strings.Count(r.out.String(), "item-1 is uncertain"); got != 1 {
		t.Fatalf("the uncertain notice came %d times, want once (out %q)", got, r.out.String())
	}
	if r.printed("item-1") {
		t.Fatalf("the uncertain item was printed as a fresh line (out %q)", r.out.String())
	}
	if rec := r.record(t, "item-1"); rec.State != delivery.AdmissionUncertain {
		t.Fatalf("item-1 is %q, want it left uncertain for the agent", rec.State)
	}
}

func TestStreamHoldsBackPastTheLineCapAndDropsNothing(t *testing.T) {
	r := newStreamRig(t)
	seen := r.holdBack(t)
	// One item is uncertain already: its notice lines must not use up the cap.
	store := delivery.NewStore(r.dir)
	store.Begin(delivery.Record{Session: 1, Source: "item-00", Group: "g", Harness: "Claude Code", Text: "old"})
	store.Mark(1, "item-00", delivery.AdmissionUncertain, "waiting for the agent's confirmation")
	ids := []string{"item-00"}
	for i := 1; i <= 25; i++ {
		ids = append(ids, fmt.Sprintf("item-%02d", i))
	}
	r.queue(ids...)
	r.start(t)
	waitFor(t, "all 25 lines", func() bool { return r.printed("item-25") })
	if len(*seen) != 1 {
		t.Fatalf("the stream held back %d times, want once", len(*seen))
	}
	// At the pause it had printed exactly the cap, then said how many wait.
	before := (*seen)[0]
	if got := strings.Count(before, "ORDER | "); got != watching.StreamLinesPerMinute {
		t.Fatalf("%d item lines before the pause, want %d", got, watching.StreamLinesPerMinute)
	}
	if got := strings.Count(r.out.String(), "5 more items wait; they come next\n"); got != 1 {
		t.Fatalf("the hold-back line came %d times, want once (out %q)", got, r.out.String())
	}
	if want := []time.Duration{time.Minute}; len(r.pauses) != 1 || r.pauses[0] != want[0] {
		t.Fatalf("pauses %v, want %v: the oldest line leaves the minute after it was printed", r.pauses, want)
	}
	for i := 1; i <= 25; i++ {
		id := fmt.Sprintf("item-%02d", i)
		waitFor(t, id+" to be confirmed", func() bool { return r.record(t, id).State == delivery.AdmissionConfirmed })
	}
	if got := strings.Count(r.out.String(), "ORDER | "); got != 25 {
		t.Fatalf("%d item lines in the end, want all 25", got)
	}
	waitFor(t, "the queue to be acked", func() bool { return len(queuedIDs(t, r.dir)) == 0 })
	r.running(t)
}

func TestStreamRearmsAfterTwentyFiveMinutesWhileWaiting(t *testing.T) {
	// Monitor stops a command after 30 minutes. The stream must end on its own line first,
	// or the agent restarts it in a way that wakes a stopped session.
	if watching.StreamRearmAfter >= 30*time.Minute {
		t.Fatalf("watching.StreamRearmAfter is %v, want under Monitor's 30 minutes", watching.StreamRearmAfter)
	}
	r := newStreamRig(t)
	r.start(t)
	waitFor(t, "the lease", r.leased)
	// Not yet: a minute before the rearm, an item still comes through.
	r.advance(watching.StreamRearmAfter - time.Minute)
	r.queue("item-1")
	waitFor(t, "the line", func() bool { return r.printed("item-1") })
	r.running(t)
	r.advance(time.Minute)
	if code := r.exited(t); code != 0 {
		t.Fatalf("exit %d, want 0 (err %q)", code, r.errOut.String())
	}
	if !strings.HasSuffix(r.out.String(), watching.StreamRearmLine+"\n") || strings.Count(r.out.String(), watching.StreamRearmLine) != 1 {
		t.Fatalf("out %q, want the item line and then the rearm line", r.out.String())
	}
	if r.leased() {
		t.Fatal("the stream kept its lease after its rearm line")
	}
}

// A stream whose time is over and that printed nothing, for a session with no open order,
// ends as idle: the agent then waits in a plain watch, which has no time cap. An item it
// printed, an open order, or an open-orders file that cannot be read still gets the rearm
// line, since the agent had work or walkie cannot tell.
func TestStreamEndsIdleOnlyWhenItPrintedNothingAndNoOrderIsOpen(t *testing.T) {
	const idle = "STREAM IDLE: start walkie watch 1 as a background job\n"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *streamRig)
		want  string
	}{
		{"nothing printed and no open order", func(*testing.T, *streamRig) {}, idle},
		{"a peer item printed and no open order", func(t *testing.T, r *streamRig) {
			// A PEER opens no order, so only the printed line tells this stream it had work.
			r.s.q.Append(r.s.dir, delivery.Routed{N: 1, Kind: "PEER", ID: "peer-1", Time: time.Now().Unix(), Text: "news"})
		}, watching.StreamRearmLine + "\n"},
		{"nothing printed and an open order", func(t *testing.T, r *streamRig) {
			if err := orderbook.WriteOrders(r.dir, 1, []orderbook.OpenOrder{{ID: "order-1", Text: "do it"}}); err != nil {
				t.Fatal(err)
			}
		}, watching.StreamRearmLine + "\n"},
		{"nothing printed and an open-orders file that cannot be read", func(t *testing.T, r *streamRig) {
			// A folder in its place cannot be read as a file, even by root.
			if err := os.Mkdir(orderbook.OrdersPath(r.dir, 1), 0700); err != nil {
				t.Fatal(err)
			}
		}, watching.StreamRearmLine + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStreamRig(t)
			tc.setup(t, r)
			r.start(t)
			waitFor(t, "the lease", r.leased)
			waitFor(t, "every queued item to be printed", func() bool { return len(queuedIDs(t, r.dir)) == 0 })
			r.advance(watching.StreamRearmAfter)
			if code := r.exited(t); code != 0 {
				t.Fatalf("exit %d, want 0 (err %q)", code, r.errOut.String())
			}
			if out := r.out.String(); !strings.HasSuffix(out, tc.want) || strings.Count(out, "STREAM ") != 1 {
				t.Fatalf("out %q, want it to end with %q and hold no other closing line", out, tc.want)
			}
			if r.leased() {
				t.Fatal("the stream kept its lease after its last line")
			}
		})
	}
}

func TestStreamRearmWhileHoldingBackKeepsTheRestOfTheQueue(t *testing.T) {
	r := newStreamRig(t)
	// The hold-back pause runs out the whole stream time.
	old := watching.StreamPause
	watching.StreamPause = func(_ context.Context, _ *clienv.Env, _ int, d time.Duration) { r.advance(watching.StreamRearmAfter) }
	t.Cleanup(func() { watching.StreamPause = old })
	var ids []string
	for i := 1; i <= 25; i++ {
		ids = append(ids, fmt.Sprintf("item-%02d", i))
	}
	r.queue(ids...)
	r.start(t)
	if code := r.exited(t); code != 0 {
		t.Fatalf("exit %d, want 0 (err %q)", code, r.errOut.String())
	}
	if got := strings.Count(r.out.String(), "ORDER | "); got != watching.StreamLinesPerMinute || !strings.HasSuffix(r.out.String(), watching.StreamRearmLine+"\n") {
		t.Fatalf("out %q, want %d lines and the rearm line", r.out.String(), watching.StreamLinesPerMinute)
	}
	if got := queuedIDs(t, r.dir); len(got) != 25 {
		t.Fatalf("queue holds %d items, want all 25 kept", len(got))
	}
	for _, id := range ids[watching.StreamLinesPerMinute:] {
		if _, err := delivery.NewStore(r.dir).Load(1, id); err == nil {
			t.Fatalf("%s has a record though it was never printed", id)
		}
	}
	// The next stream takes up where this one stopped: the 20 printed lines are not printed
	// again, and the other 5 come now.
	watching.StreamPause = old
	r.out.buf.Reset()
	r.start(t)
	waitFor(t, "the last line", func() bool { return r.printed("item-25") })
	if got := strings.Count(r.out.String(), "ORDER | "); got != 5 {
		t.Fatalf("the next stream printed %d lines, want the 5 that were left (out %q)", got, r.out.String())
	}
	waitFor(t, "the queue to be acked", func() bool { return len(queuedIDs(t, r.dir)) == 0 })
}

func TestStreamRearmWhilePausedKeepsThePause(t *testing.T) {
	for _, mark := range []string{"stop", "idle"} {
		t.Run(mark, func(t *testing.T) {
			r := newStreamRig(t)
			if mark == "stop" {
				r.start(t)
				waitFor(t, "the lease", r.leased)
				statedir.WriteFile(r.path(mark), "")
			} else {
				// An idle mark only comes when the idle time runs out, so the stream starts
				// in it, as a stream does that is started again after its rearm.
				statedir.WriteFile(r.path(mark), "")
				r.start(t)
			}
			r.paused(t)
			r.advance(watching.StreamRearmAfter)
			if code := r.exited(t); code != 0 {
				t.Fatalf("exit %d, want 0 (err %q)", code, r.errOut.String())
			}
			if r.out.String() != watching.StreamRearmLine+"\n" {
				t.Fatalf("out %q, want only the rearm line", r.out.String())
			}
			if !statedir.FileExists(r.path(mark)) {
				t.Fatalf("the %s mark is gone: the rearm ended the pause", mark)
			}
			if clienv.PauseHeld(&r.c.Env, 1) || r.leased() {
				t.Fatal("the stream still holds a lock after its rearm line")
			}
			// The next stream goes back to waiting in the pause, with nothing printed, and
			// brings the queued item once the pause ends.
			r.queue("item-1")
			r.out.buf.Reset()
			r.start(t)
			waitFor(t, "the pause", func() bool { return clienv.PauseHeld(&r.c.Env, 1) })
			r.running(t)
			if r.out.String() != "" || r.leased() || !statedir.FileExists(r.path(mark)) {
				t.Fatalf("the new stream left the pause (out %q, lease %v)", r.out.String(), r.leased())
			}
			os.Remove(r.path(mark))
			waitFor(t, "the line after the pause", func() bool { return r.printed("item-1") })
			r.running(t)
		})
	}
}

func TestStreamWaitsQuietlyInAStopMarkAndComesBackOnResume(t *testing.T) {
	r := newStreamRig(t)
	r.start(t)
	r.pause(t)
	r.running(t)
	if r.out.String() != "" || r.errOut.String() != "" {
		t.Fatalf("the paused stream printed (out %q err %q), want it quiet", r.out.String(), r.errOut.String())
	}
	// An item that arrives during the pause waits; it is not printed and not dropped.
	r.queue("item-1")
	r.running(t)
	if r.printed("item-1") {
		t.Fatal("the stream printed a line while paused")
	}
	// walkie resume clears the stop mark.
	os.Remove(r.path("stop"))
	waitFor(t, "the line after the resume", func() bool { return r.printed("item-1") })
	waitFor(t, "the lease", r.leased)
	r.running(t)
	if clienv.PauseHeld(&r.c.Env, 1) {
		t.Fatal("pause.lock is still held after the stream came back")
	}
}

func TestStreamRetriesInsideADaemonRestart(t *testing.T) {
	dir := retryTestDir(t)
	f := newFakeDaemon(t, dir, func(wait int) (daemonapi.Response, bool) {
		if wait == 2 {
			return daemonapi.Response{OK: true, Items: []delivery.Routed{retryItem}}, false
		}
		return daemonapi.Response{}, true
	})
	f.up()
	var out, errOut lockedBuffer
	c := &cli{Env: clienv.Env{Dir: dir, Out: &out, Err: &errOut}}
	rig := newRetryRig(t)
	rig.onPause = func(r *retryRig) {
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- watching.Watch(&c.Env, ctx, []string{"1", "--stream"}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
	waitFor(t, "the first wait", func() bool { w, _ := f.count(); return w == 1 })
	f.down(true)
	waitFor(t, "the line after the restart", func() bool { return strings.Contains(out.String(), "ORDER | item-1 |") })
	waitFor(t, "item-1 to be confirmed", func() bool {
		rec, err := delivery.NewStore(dir).Load(1, "item-1")
		return err == nil && rec.State == delivery.AdmissionConfirmed
	})
	if want := secs(1, 2, 4, 8); fmt.Sprint(rig.waits()) != fmt.Sprint(want) {
		t.Errorf("pauses %v, want %v", rig.waits(), want)
	}
	select {
	case code := <-done:
		t.Fatalf("the stream ended with exit %d (err %q) instead of waiting for the next item", code, errOut.String())
	default:
	}
	if !clienv.Watched(&c.Env, 1) {
		t.Fatal("the stream lost its lease")
	}
}

func TestStreamFlagMixesAreUsageErrors(t *testing.T) {
	_, _, dir, _ := watchTestSession(t, "one")
	for _, mix := range [][]string{
		{"watch", "1", "--stream", "--once"},
		{"watch", "1", "--stream", "--detach"},
		{"watch", "1", "--stream", "--no-batch"},
		{"watch", "--stream"},
	} {
		code, out, errOut := runTestCLI(t, dir, mix...)
		if code != 2 || out != "" || !strings.Contains(errOut, "usage: walkie watch") {
			t.Errorf("%v: exit %d out %q err %q, want usage and exit 2", mix, code, out, errOut)
		}
	}
	// Nothing was printed or recorded, and the item still waits.
	if _, err := delivery.NewStore(dir).Load(1, "item-1"); err == nil {
		t.Error("a refused mix left a delivery record")
	}
	if ids := queuedIDs(t, dir); len(ids) != 1 {
		t.Errorf("queue holds %v, want the item kept", ids)
	}
	// A resume may ask for a stream.
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	if f, code := watching.WatchArgs(&c.Env, []string{"1", "--stream", "--resumed"}); code != 0 || !f.Stream || !f.Resumed {
		t.Errorf("--stream --resumed gave %+v exit %d, want both flags and no error", f, code)
	}
}
