package app

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// etaShape is the "about HH:MM" time a queued send answers with.
var etaShape = regexp.MustCompile(`^[0-2][0-9]:[0-5][0-9]$`)

func wantQueued(t *testing.T, r daemonapi.Response) {
	t.Helper()
	if !r.OK || r.Status != "queued" || r.ID == "" || !etaShape.MatchString(r.Parts["eta"]) {
		t.Fatalf("answer %+v, want a queued send with an id and a time", r)
	}
}

func TestTextSendQueuesWhenALimitIsFull(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit *delivery.Limiter
	}{
		{"the hour cap", delivery.NewLimiter(1, 60, 60)},
		{"the minute cap", delivery.NewLimiter(60, 1, 60)},
		{"the group share", delivery.NewLimiter(60, 60, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, _ := newTestServer(t)
			s.limit = tc.limit
			a := makeGroup(t, s, "@1")
			if r := s.handle(wire.Request{Cmd: "send", To: a, Text: "first"}); !r.OK || r.Status == "queued" {
				t.Fatalf("first send: %+v", r)
			}
			r := s.handle(wire.Request{Cmd: "send", To: a, Text: "second"})
			wantQueued(t, r)
			if wa.sent[len(wa.sent)-1] != "text "+a+" first" {
				t.Fatalf("sent %q, want the second one held back", wa.sent)
			}
			items, err := s.out.Items(a)
			if err != nil || len(items) != 1 || items[0].ID != r.ID || items[0].Req.Text != "second" {
				t.Fatalf("outbox %+v %v", items, err)
			}
		})
	}
}

func TestTextSendQueuesBehindOlderSends(t *testing.T) {
	t.Run("its own group has sends waiting", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		a := makeGroup(t, s, "@1")
		if _, err := s.out.Add(delivery.OutboxItem{ID: "OLD", Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: a, Text: "old"}}); err != nil {
			t.Fatal(err)
		}
		before := len(wa.sent)
		wantQueued(t, s.handle(wire.Request{Cmd: "send", To: a, Text: "new"}))
		if len(wa.sent) != before {
			t.Fatalf("the new send jumped the queue: %q", wa.sent)
		}
	})
	t.Run("another group waits only on the global cap", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		a := makeGroup(t, s, "@1")
		b := makeGroup(t, s, "@2")
		if _, err := s.out.Add(delivery.OutboxItem{ID: "OLD", Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: b, Text: "old"}}); err != nil {
			t.Fatal(err)
		}
		before := len(wa.sent)
		wantQueued(t, s.handle(wire.Request{Cmd: "send", To: a, Text: "new"}))
		if len(wa.sent) != before {
			t.Fatalf("the new send took the slot group b waits for: %q", wa.sent)
		}
	})
	t.Run("another group waits only on its own full share", func(t *testing.T) {
		s, _, _ := newTestServer(t)
		s.limit = delivery.NewLimiter(60, 60, 1)
		a := makeGroup(t, s, "@1")
		b := makeGroup(t, s, "@2")
		if r := s.handle(wire.Request{Cmd: "send", To: b, Text: "fills b"}); !r.OK || r.Status == "queued" {
			t.Fatalf("send to b: %+v", r)
		}
		if _, err := s.out.Add(delivery.OutboxItem{ID: "OLD", Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: b, Text: "old"}}); err != nil {
			t.Fatal(err)
		}
		// Group b waits on its own share, not on a slot group a could take, so a goes now.
		if r := s.handle(wire.Request{Cmd: "send", To: a, Text: "new"}); !r.OK || r.Status == "queued" {
			t.Fatalf("send to a: %+v", r)
		}
	})
	t.Run("another group waits for a later time or a clear", func(t *testing.T) {
		for _, cleared := range []bool{false, true} {
			s, _, _ := newTestServer(t)
			a := makeGroup(t, s, "@1")
			b := makeGroup(t, s, "@2")
			item := delivery.OutboxItem{ID: "OLD", Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: b, Text: "old"}}
			if cleared {
				s.markClearing(b)
			} else {
				item.NotBefore = time.Now().Add(time.Hour)
			}
			if _, err := s.out.Add(item); err != nil {
				t.Fatal(err)
			}
			if r := s.handle(wire.Request{Cmd: "send", To: a, Text: "new"}); !r.OK || r.Status == "queued" {
				t.Fatalf("cleared %v: send %+v, want it to go at once", cleared, r)
			}
		}
	})
}

func TestQueuedAnswerMarksItsOrdersAndHoldsItsPush(t *testing.T) {
	s, _, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	before := s.orders.Open(s.dir, 1)
	s.limit = delivery.NewLimiter(0, 0, 0)
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "all done")
	if code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	s.posts.Wait()
	if got := n.got(); len(got) != 0 {
		t.Fatalf("a queued send pushed at once: %+v", got)
	}
	open := s.orders.Open(s.dir, 1)
	items, _ := s.out.Items(strings.TrimSpace(readSessionFile(t, dir, 1, "group")))
	if len(items) != 1 || len(open) != 1 {
		t.Fatalf("outbox %+v, open %+v", items, open)
	}
	id := items[0].ID
	if open[0].QueuedAnswer != id || open[0].Mark != before[0].Mark {
		t.Fatalf("order %+v, want queued_answer %q and the old mark %q", open[0], id, before[0].Mark)
	}
	if len(items[0].Closes) != 1 || items[0].Closes[0] != "O1" {
		t.Fatalf("closes %v", items[0].Closes)
	}
	// The echo of the message comes back once it goes out, so its id is listed already.
	sent, _ := os.ReadFile(filepath.Join(dir, "sessions", "1", "sent-ids"))
	if !strings.Contains(string(sent), id) {
		t.Fatalf("sent-ids %q lacks %q", sent, id)
	}
	// The push goes out with the send, once, with the same text.
	s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := s.sendNext(time.Now()); !did {
		t.Fatal("nothing went out")
	}
	s.posts.Wait()
	if got := n.got(); len(got) != 1 || got[0].body != "all done" {
		t.Fatalf("pushes %+v, want the push once the send went", got)
	}
}

func TestQueuedEmergencyPushesAtOnce(t *testing.T) {
	s, _, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	runTestCLI(t, dir, "notification", "1", "off")
	s.limit = delivery.NewLimiter(0, 0, 0)
	code, out, _ := runTestCLI(t, dir, "send", "1", "--notify-emergency", "watcher stopped")
	if code != 0 || !strings.HasPrefix(out, "queued meow ") {
		t.Fatalf("exit %d, out %q", code, out)
	}
	s.posts.Wait()
	if got := n.got(); len(got) != 1 || got[0].priority != "high" {
		t.Fatalf("pushes %+v, want one loud push at once", got)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := s.sendNext(time.Now()); !did {
		t.Fatal("nothing went out")
	}
	s.posts.Wait()
	if got := n.got(); len(got) != 1 {
		t.Fatalf("pushes %+v, want no second push when it goes", got)
	}
}

// A send of the closing session that still waits when its group is parked is kept in failed/
// at the park, so it never goes into the group after a new session takes it.
func TestParkSetsAsideWaitingSends(t *testing.T) {
	s, wa, dir, g := parkGroupRig(t)
	writeSessionGroup(t, dir, 1, g)
	if _, err := s.out.Add(delivery.OutboxItem{ID: "OLD1", Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: g, Text: "old answer"}, Queued: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK || !strings.HasPrefix(r.Status, "parked") {
		t.Fatalf("park: %+v", r)
	}
	if n := s.out.Count(g); n != 0 {
		t.Fatalf("%d sends still wait for the parked group", n)
	}
	groupDir, err := s.out.GroupDir(g)
	if err != nil {
		t.Fatal(err)
	}
	if kept, _ := os.ReadDir(filepath.Join(groupDir, delivery.FailedDir)); len(kept) == 0 {
		t.Fatal("the waiting send was not kept in failed/")
	}
	// A new session takes the group; the old answer still never goes out.
	if r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace}); !r.OK {
		t.Fatalf("take: %+v", r)
	}
	s.sendNext(time.Now())
	wa.mu.Lock()
	defer wa.mu.Unlock()
	for _, m := range wa.sent {
		if strings.Contains(m, "old answer") {
			t.Fatalf("the old answer went into the taken group: %v", wa.sent)
		}
	}
}
