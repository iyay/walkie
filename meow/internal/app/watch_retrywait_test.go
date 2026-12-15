package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/watching"
)

// handedLog is the ids a stand-in harness took, safe to read while the loop still runs.
type handedLog struct {
	mu  sync.Mutex
	ids []string
}

func (h *handedLog) add(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ids = append(h.ids, id)
}

func (h *handedLog) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.ids...)
}

// emptyQueue drops the order watchTestSession put in, so a wait on it has nothing to return.
func emptyQueue(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, "sessions", "1", "queue.jsonl")); err != nil {
		t.Fatal(err)
	}
}

// parkAReply leaves a reply set aside the way the detached watcher does: uncertain and parked,
// with no queue item behind it.
func parkAReply(t *testing.T, dir, id, text string) {
	t.Helper()
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: id, Harness: "Claude Code", Text: text}); err != nil {
		t.Fatal(err)
	}
	if err := store.Park(1, id, delivery.AdmissionUncertain, "set aside for the test"); err != nil {
		t.Fatal(err)
	}
}

// waitOpen blocks until the daemon holds an open wait for session 1.
func waitOpen(t *testing.T, s *server) {
	t.Helper()
	waitWithin(t, 3*time.Second, "the daemon wait to open", func() bool {
		s.q.Mu.Lock()
		defer s.q.Mu.Unlock()
		return s.q.Waiting[1]
	})
}

// waitWithin is waitFor with a short limit, so a missing hand-over fails the test fast instead
// of after the long one.
func waitWithin(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// The user retries a parked reply while the detached watcher sits in a wait on an empty queue.
// The reply must reach the harness by itself, with no new message to wake the wait.
func TestDetachRetryReachesTheHarnessWhileTheWaitIsOpenOnAnEmptyQueue(t *testing.T) {
	handed := &handedLog{}
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		handed.add(item.ID)
		return delivery.AdmissionConfirmed, nil
	})
	r.stopAfter = 1000
	emptyQueue(t, r.dir)
	parkAReply(t, r.dir, "item-9", "parked text")
	done := make(chan int, 1)
	go func() { done <- r.run(t, seams) }()
	waitOpen(t, r.s)

	if code, out, errOut := runTestCLI(t, r.dir, "replies", "1", "retry", "item-9"); code != 0 {
		t.Fatalf("replies retry: exit %d, out %q, err %q", code, out, errOut)
	}
	waitWithin(t, 3*time.Second, "the retried reply to reach the harness", func() bool { return len(handed.got()) == 1 })

	writeStopMark(t, r.dir)
	if code := <-done; code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if got := handed.got(); !reflect.DeepEqual(got, []string{"item-9"}) {
		t.Errorf("handoffs %v, want only item-9, once", got)
	}
	if r.calls[0].Text != "parked text" {
		t.Errorf("the harness got %q, want the stored text", r.calls[0].Text)
	}
	if got := r.state(t, "item-9"); got != delivery.AdmissionConfirmed {
		t.Errorf("item-9 is %s, want confirmed", got)
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 0 {
		t.Errorf("the queue holds %v, want nothing: no message came", ids)
	}
}

// A queue item arrives right behind the retry and wakes the wait with it. The retried reply
// was first, so it goes first, and the item is still handed over once and acked. The poll is
// made very slow so only the batch path can notice the retry.
func TestDetachRetryGoesBeforeAQueueItemThatWakesTheWait(t *testing.T) {
	handed := &handedLog{}
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		handed.add(item.ID)
		return delivery.AdmissionConfirmed, nil
	})
	watching.WatchPoll = time.Hour
	r.stopAfter = 2
	emptyQueue(t, r.dir)
	parkAReply(t, r.dir, "item-9", "parked text")
	done := make(chan int, 1)
	go func() { done <- r.run(t, seams) }()
	waitOpen(t, r.s)

	if code, out, errOut := runTestCLI(t, r.dir, "replies", "1", "retry", "item-9"); code != 0 {
		t.Fatalf("replies retry: exit %d, out %q, err %q", code, out, errOut)
	}
	r.queueReply("item-2", "two")
	if code := <-done; code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if got, want := handed.got(), []string{"item-9", "item-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("handoffs %v, want %v: the retried reply is older than the queue item", got, want)
	}
	for _, id := range []string{"item-9", "item-2"} {
		if got := r.state(t, id); got != delivery.AdmissionConfirmed {
			t.Errorf("%s is %s, want confirmed", id, got)
		}
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 0 {
		t.Errorf("the queue holds %v, want the item acked", ids)
	}
}

// A retry the harness refuses again must not spin: each new try waits out the refusal backoff
// first, and the fourth refusal parks the reply again. It never waits for an unrelated message.
func TestDetachRefusedRetryBacksOffInsteadOfSpinning(t *testing.T) {
	handed := &handedLog{}
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		handed.add(item.ID)
		return delivery.AdmissionQueued, os.ErrPermission
	})
	r.stopAfter = 1000
	emptyQueue(t, r.dir)
	parkAReply(t, r.dir, "item-9", "parked text")
	done := make(chan int, 1)
	go func() { done <- r.run(t, seams) }()
	waitOpen(t, r.s)
	if code, _, _ := runTestCLI(t, r.dir, "replies", "1", "retry", "item-9"); code != 0 {
		t.Fatalf("replies retry: exit %d", code)
	}
	waitWithin(t, 3*time.Second, "the first try", func() bool { return len(handed.got()) >= 1 })
	// Twenty or more ticks go by. A spin would burn the refusals of the reply in that time.
	time.Sleep(150 * time.Millisecond)
	writeStopMark(t, r.dir)
	<-done
	if got := handed.got(); len(got) != 4 {
		t.Errorf("handoffs %v, want four: the retry and three more after the backoff", got)
	}
	if want := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}; fmt.Sprint(r.waits) != fmt.Sprint(want) {
		t.Errorf("waits %v, want %v: every new try comes after a backoff wait", r.waits, want)
	}
	rec, err := delivery.NewStore(r.dir).Load(1, "item-9")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != delivery.AdmissionRefused || !rec.Parked || rec.Refusals != 4 {
		t.Errorf("item-9 is %s (parked %v) with %d refusals, want refused, parked, 4", rec.State, rec.Parked, rec.Refusals)
	}
}

// The foreground watcher never parks, so a parked record does not end its wait: only a queue
// item does, and only that item is handed over.
func TestWatchForegroundWaitIgnoresARetriedParkedReply(t *testing.T) {
	fastPoll(t)
	s, _, dir, _ := watchTestSession(t, "one")
	emptyQueue(t, dir)
	parkAReply(t, dir, "item-9", "parked text")
	if code, _, errOut := runTestCLI(t, dir, "replies", "1", "retry", "item-9"); code != 0 {
		t.Fatalf("replies retry: exit %d, err %q", code, errOut)
	}
	handed := &handedLog{}
	adapterOf := func(int) harnesskit.Adapter {
		return scriptedAdapter(func(_ context.Context, item delivery.Routed, _ delivery.Record) (delivery.Admission, error) {
			handed.add(item.ID)
			return delivery.AdmissionConfirmed, nil
		})
	}
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	done := make(chan watching.WatchOutcome, 1)
	go func() { done <- watching.WatchBatch(&c.Env, retryTestCtx(t), 1, false, adapterOf) }()
	waitOpen(t, s)

	select {
	case o := <-done:
		t.Fatalf("the foreground wait ended on its own: %+v", o)
	case <-time.After(150 * time.Millisecond):
	}
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "item-2", Time: time.Now().Unix(), Text: "two"})
	if o := <-done; o.Kind != watching.WatchAcked {
		t.Fatalf("outcome %+v, want the queue item acked", o)
	}
	if got := handed.got(); !reflect.DeepEqual(got, []string{"item-2"}) {
		t.Errorf("handoffs %v, want only item-2: the foreground watcher leaves parked replies alone", got)
	}
	rec, err := delivery.NewStore(dir).Load(1, "item-9")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != delivery.AdmissionQueued || !rec.Parked {
		t.Errorf("item-9 is %s (parked %v), want it untouched", rec.State, rec.Parked)
	}
}
