package app

import (
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"walkie/internal/delivery"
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
	// The retried reply is older than a message that wakes the wait, so it goes first.
	t.Run("a new message wakes the wait", func(t *testing.T) {
		handed := &handedLog{}
		r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
			handed.add(item.ID)
			return delivery.AdmissionConfirmed, nil
		})
		watching.WatchPoll, r.stopAfter = time.Hour, 2 // no tick can see the retry
		emptyQueue(t, r.dir)
		parkAReply(t, r.dir, "item-9", "parked text")
		done := make(chan int, 1)
		go func() { done <- r.run(t, seams) }()
		waitOpen(t, r.s)
		runTestCLI(t, r.dir, "replies", "1", "retry", "item-9")
		r.queueReply("item-2", "two")
		<-done
		if got := handed.got(); !reflect.DeepEqual(got, []string{"item-9", "item-2"}) {
			t.Errorf("handoffs %v, want the retried reply first", got)
		}
	})
}
