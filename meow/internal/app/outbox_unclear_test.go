package app

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/wire"
)

// unclearRig queues one answer for session 1 and makes WhatsApp hang, so the queued send gets
// no answer in time.
func unclearRig(t *testing.T, push *wire.PushRequest, parts map[string]string) (*server, *fakeWA, string, string, *noticeServer) {
	t.Helper()
	s, wa, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: parts, Push: push}); r.Status != "queued" {
		t.Fatalf("send: %+v", r)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	old := outboxSendTimeout
	outboxSendTimeout = 10 * time.Millisecond
	t.Cleanup(func() { outboxSendTimeout = old })
	wa.mu.Lock()
	wa.hang = true
	wa.mu.Unlock()
	return s, wa, dir, group, n
}

// A queued send with no answer in time may have arrived or may be lost. walkie keeps a copy,
// says so in the log and on the phone, and never sends it again by itself.
func TestOutboxKeepsAQueuedSendWithNoAnswerInTime(t *testing.T) {
	s, wa, dir, group, n := unclearRig(t, nil, map[string]string{"close": "done"})
	log := captureStderr(t, func() {
		s.sendNext(time.Now())
		s.posts.Wait()
	})
	if s.out.Count(group) != 0 {
		t.Fatal("the item still waits, so it would go a second time")
	}
	failed, _ := filepath.Glob(filepath.Join(dir, "outbox", group, delivery.FailedDir, "*.json"))
	if len(failed) != 1 {
		t.Fatalf("failed items %v, want the item kept in failed/", failed)
	}
	lines := strings.Split(strings.TrimSpace(log), "\n")
	var hits []string
	for _, l := range lines {
		if strings.Contains(l, "may not have arrived") {
			hits = append(hits, l)
		}
	}
	if len(hits) != 1 || !strings.Contains(hits[0], group) {
		t.Fatalf("log %q, want one line naming the group and the doubt", log)
	}
	got := n.got()
	if len(got) != 1 || !strings.Contains(got[0].body, "may not have arrived") || got[0].priority == "high" {
		t.Fatalf("pushes %+v, want one normal push about the doubt", got)
	}
	// A plain text has no push of its own, so the title must still say which chat to check.
	if want := outbound.TitleFor(&clienv.Env{Dir: dir}, 1); got[0].title != want {
		t.Fatalf("push title %q, want the session title %q", got[0].title, want)
	}
	// The answer may be on the phone, so the order stays closed.
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("open orders %+v, want the order still closed", open)
	}
	// The next turn finds nothing to send.
	wa.mu.Lock()
	wa.hang = false
	before := len(wa.sent)
	wa.mu.Unlock()
	s.sendNext(time.Now().Add(time.Hour))
	wa.mu.Lock()
	after := len(wa.sent)
	wa.mu.Unlock()
	if after != before {
		t.Fatalf("sends went from %d to %d, want no second send", before, after)
	}
}

// A queued question carries its own push. The user still gets it, beside the doubt push.
func TestOutboxPushesAQueuedAskWithNoAnswerInTime(t *testing.T) {
	own := &wire.PushRequest{Title: "Session 1", Note: "Which option?"}
	s, _, _, _, n := unclearRig(t, own, map[string]string{"close": "ask", "ask": "1"})
	captureStderr(t, func() {
		s.sendNext(time.Now())
		s.posts.Wait()
	})
	var doubt, ask bool
	for _, p := range n.got() {
		doubt = doubt || strings.Contains(p.body, "may not have arrived")
		ask = ask || p.body == "Which option?"
	}
	if !doubt || !ask || len(n.got()) != 2 {
		t.Fatalf("pushes %+v, want the doubt push and the question's own push", n.got())
	}
	// Both pushes name the session, so the user knows which chat holds the question.
	for _, p := range n.got() {
		if p.title != own.Title {
			t.Fatalf("push title %q, want %q", p.title, own.Title)
		}
	}
}
