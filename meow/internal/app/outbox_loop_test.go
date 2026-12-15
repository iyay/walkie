package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/wire"
)

// waitIn queues a text for a group as if it came in at the given time.
func waitIn(t *testing.T, s *server, group, id, text string, at time.Time) {
	t.Helper()
	if _, err := s.out.Add(delivery.OutboxItem{ID: id, Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: group, Text: text}, Queued: at}); err != nil {
		t.Fatal(err)
	}
}

func lastSent(wa *fakeWA) string {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if len(wa.sent) == 0 {
		return ""
	}
	return wa.sent[len(wa.sent)-1]
}

func TestOutboxLoopSendsTheOldestGroupFirst(t *testing.T) {
	s, wa, _ := newTestServer(t)
	a := makeGroup(t, s, "@1")
	b := makeGroup(t, s, "@2")
	now := time.Now()
	waitIn(t, s, a, "A1", "from a", now.Add(-time.Minute))
	waitIn(t, s, b, "B1", "from b", now.Add(-2*time.Minute))
	if sent, _ := s.sendNext(now); !sent || lastSent(wa) != "text "+b+" from b" {
		t.Fatalf("first turn sent %v, last %q", sent, lastSent(wa))
	}
	if sent, _ := s.sendNext(now); !sent || lastSent(wa) != "text "+a+" from a" {
		t.Fatalf("second turn sent %v, last %q", sent, lastSent(wa))
	}
	if sent, wake := s.sendNext(now); sent || !wake.IsZero() {
		t.Fatalf("an empty outbox sent %v, wake %v", sent, wake)
	}
	if s.out.Count(a)+s.out.Count(b) != 0 {
		t.Fatal("sent items stayed in the outbox")
	}
}

func TestOutboxLoopSkipsAGroupWhoseShareIsFull(t *testing.T) {
	s, wa, _ := newTestServer(t)
	s.limit = delivery.NewLimiter(60, 60, 1)
	a := makeGroup(t, s, "@1")
	b := makeGroup(t, s, "@2")
	now := time.Now()
	s.limit.Allow(now, a)
	waitIn(t, s, a, "A1", "from a", now.Add(-2*time.Minute))
	waitIn(t, s, b, "B1", "from b", now.Add(-time.Minute))
	sent, _ := s.sendNext(now)
	if !sent || lastSent(wa) != "text "+b+" from b" {
		t.Fatalf("sent %v, last %q, want b to go while a waits for its share", sent, lastSent(wa))
	}
	// Group a still waits, so the loop says when to look again.
	if sent, wake := s.sendNext(now); sent || !wake.After(now) {
		t.Fatalf("sent %v, wake %v, want a later look for a", sent, wake)
	}
}

func TestOutboxLoopWaitsWhileTheLinkIsDown(t *testing.T) {
	s, wa, _ := newTestServer(t)
	a := makeGroup(t, s, "@1")
	waitIn(t, s, a, "A1", "held", time.Now())
	wa.mu.Lock()
	wa.user = ""
	wa.mu.Unlock()
	before := len(wa.sent)
	if sent, wake := s.sendNext(time.Now()); sent || wake.IsZero() {
		t.Fatalf("sent %v, wake %v, want a later look", sent, wake)
	}
	if len(wa.sent) != before || s.out.Count(a) != 1 {
		t.Fatalf("a send went out or the item went while unlinked")
	}
}

func TestOutboxLoopSetsARefusedItemAsideAfterThreeTries(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}}); r.Status != "queued" {
		t.Fatalf("send: %+v", r)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	wa.mu.Lock()
	wa.sendErr = errors.New("refused")
	wa.mu.Unlock()
	now := time.Now()
	for try := 1; try <= outboxTries; try++ {
		if s.out.Count(group) != 1 {
			t.Fatalf("try %d: the item left too early", try)
		}
		s.sendNext(now)
		// The next try waits its gap; jump past it.
		now = now.Add(time.Hour)
	}
	if s.out.Count(group) != 0 {
		t.Fatal("the item is still waiting after three refusals")
	}
	failed, _ := filepath.Glob(filepath.Join(dir, "outbox", group, delivery.FailedDir, "*.json"))
	if len(failed) != 1 {
		t.Fatalf("failed items %v", failed)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].QueuedAnswer != "" {
		t.Fatalf("open orders %+v, want the order open again with no queued answer", open)
	}
	s.posts.Wait()
	if got := n.got(); len(got) != 1 || !strings.Contains(got[0].body, "could not be sent") {
		t.Fatalf("pushes %+v, want one about the lost message", got)
	}
	// The answer had no push of its own, so the push names its session to say which chat lost it.
	if got, want := n.got()[0].title, outbound.TitleFor(&clienv.Env{Dir: dir}, 1); got != want {
		t.Fatalf("push title %q, want %q", got, want)
	}
}

func TestOutboxLoopNeverQueuesATimeoutAgain(t *testing.T) {
	s, wa, _ := newTestServer(t)
	a := makeGroup(t, s, "@1")
	waitIn(t, s, a, "A1", "slow", time.Now())
	old := outboxSendTimeout
	outboxSendTimeout = 10 * time.Millisecond
	t.Cleanup(func() { outboxSendTimeout = old })
	wa.mu.Lock()
	wa.hang = true
	wa.mu.Unlock()
	s.sendNext(time.Now())
	if s.out.Count(a) != 0 {
		t.Fatal("a send that may have gone out stays queued and would go twice")
	}
}

func TestOutboxLoopSetsAsideAnItemForAGroupNoLongerAllowed(t *testing.T) {
	s, _, dir := newTestServer(t)
	n := pushTo(t, dir)
	gone := "120363000000000299@g.us"
	waitIn(t, s, gone, "G1", "to nowhere", time.Now())
	s.sendNext(time.Now())
	if s.out.Count(gone) != 0 {
		t.Fatal("an item for a group walkie does not own still waits")
	}
	if _, err := os.Stat(filepath.Join(dir, "outbox", gone, delivery.FailedDir)); err != nil {
		t.Fatalf("no failed item: %v", err)
	}
	s.posts.Wait()
	if len(n.got()) != 1 {
		t.Fatalf("pushes %+v, want one", n.got())
	}
}

func TestOutboxLoopClosesOnlyTheOrdersItRecorded(t *testing.T) {
	s, _, dir, _ := sendTestSession(t)
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "first"}})
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}}); r.Status != "queued" {
		t.Fatalf("send: %+v", r)
	}
	// A new order comes in while the answer waits. The answer is not about it.
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "second"}})
	s.limit = delivery.NewLimiter(60, 60, 60)
	if sent, _ := s.sendNext(time.Now()); !sent {
		t.Fatal("nothing went out")
	}
	open := s.orders.Open(s.dir, 1)
	if len(open) != 1 || open[0].ID != "O2" {
		t.Fatalf("open orders %+v, want only the newer order", open)
	}
}

func TestOutboxLoopPushesWhenTheQueuedSendGoesOut(t *testing.T) {
	s, _, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	s.limit = delivery.NewLimiter(0, 0, 0)
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--ask", "which one?"); code != 0 {
		t.Fatalf("send: %q", out)
	}
	s.posts.Wait()
	if len(n.got()) != 0 {
		t.Fatalf("pushed before the send: %+v", n.got())
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	if sent, _ := s.sendNext(time.Now()); !sent {
		t.Fatal("nothing went out")
	}
	s.posts.Wait()
	if got := n.got(); len(got) != 1 || got[0].body != "which one?" {
		t.Fatalf("pushes %+v, want the push once the send went", got)
	}
}

func TestOutboxLoopWaitsWhileWhatsAppIsNotConnected(t *testing.T) {
	s, wa, _ := newTestServer(t)
	a := makeGroup(t, s, "@1")
	waitIn(t, s, a, "A1", "held", time.Now())
	// The device is still known, as after a restart or a wake, but the socket is not up yet.
	wa.mu.Lock()
	wa.offline = true
	wa.sendErr = errors.New("websocket not connected")
	wa.mu.Unlock()
	now := time.Now()
	for i := 0; i < outboxTries+1; i++ {
		if did, wake := s.sendNext(now); did || wake.IsZero() {
			t.Fatalf("turn %d: did %v, wake %v, want a later look", i, did, wake)
		}
		now = now.Add(time.Hour)
	}
	items, _ := s.out.Items(a)
	if len(items) != 1 || items[0].Tries != 0 {
		t.Fatalf("items %+v, want the send still waiting with no try counted", items)
	}
	wa.mu.Lock()
	wa.offline = false
	wa.sendErr = nil
	wa.mu.Unlock()
	if did, _ := s.sendNext(now); !did || lastSent(wa) != "text "+a+" held" {
		t.Fatalf("did %v, last %q, want the send once connected", did, lastSent(wa))
	}
}

func TestOutboxLoopDrainsWhatARestartLeft(t *testing.T) {
	s, wa, _ := newTestServer(t)
	a := makeGroup(t, s, "@1")
	now := time.Now()
	waitIn(t, s, a, "A1", "one", now.Add(-2*time.Minute))
	waitIn(t, s, a, "A2", "two", now.Add(-time.Minute))
	done := make(chan struct{})
	go func() {
		s.runOutbox()
		close(done)
	}()
	t.Cleanup(func() {
		s.quitOnce.Do(func() { close(s.quit) })
		<-done
	})
	waitFor(t, "the outbox to drain", func() bool { return s.out.Count(a) == 0 })
	wa.mu.Lock()
	sent := append([]string(nil), wa.sent...)
	wa.mu.Unlock()
	if len(sent) < 2 || sent[len(sent)-2] != "text "+a+" one" || sent[len(sent)-1] != "text "+a+" two" {
		t.Fatalf("sent %q, want one then two", sent)
	}
	// A send queued later wakes the loop.
	waitIn(t, s, a, "A3", "three", time.Now())
	s.wakeOutbox()
	waitFor(t, "the woken send", func() bool { return s.out.Count(a) == 0 })
}
