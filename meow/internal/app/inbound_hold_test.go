package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/wire"
)

func TestHoldKeepsMessagesUntilOnePrefixRelease(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold-1", Text: "/hold"})
	s.onMessage(wire.InMsg{Chat: g, ID: "report-1", Text: "stakeholder report", Forwarded: true})
	s.onMessage(wire.InMsg{Chat: g, ID: "request-2", Text: "investigate"})
	s.onMessage(wire.InMsg{Chat: g, ID: "later-3", Text: "next topic"})
	if got := readQueue(t, dir, 1); len(got) != 0 {
		t.Fatalf("hold leaked to harness: %+v", got)
	}
	wa.mu.Lock()
	replies := len(wa.sent)
	wa.mu.Unlock()
	if replies == 0 {
		t.Fatal("daemon did not confirm hold")
	}
	s.onReaction(wire.InMsg{Chat: g, ID: "send-1", Target: "request-2", Text: "👍"})
	if said := strings.Join(wa.sentLines()[replies:], "\n"); !strings.Contains(said, "Sent") {
		t.Fatalf("send answered %q, want Sent", said)
	}
	got := readQueue(t, dir, 1)
	if len(got) != 1 || got[0].Kind != "ORDER" || len(got[0].Members) != 2 || got[0].Members[0].Kind != "REFERENCE" || got[0].Members[1].Text != "investigate" {
		t.Fatalf("prefix release: %+v", got)
	}
	wa.mu.Lock()
	before := len(wa.sent)
	wa.mu.Unlock()
	s.onMessage(wire.InMsg{Chat: g, ID: "cancel-1", Text: "/cancel"})
	if said := strings.Join(wa.sentLines()[before:], "\n"); !strings.Contains(said, "Canceled") || strings.Contains(said, "Sent") {
		t.Fatalf("cancel answered %q, want Canceled and never Sent", said)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "ordinary", Text: "after hold"})
	got = readQueue(t, dir, 1)
	if len(got) != 2 || got[1].ID != "ordinary" {
		t.Fatalf("suffix cancellation: %+v", got)
	}
	// With the hold over, a reaction is for the agent again.
	s.onReaction(wire.InMsg{Chat: g, ID: "late", Target: "SENT1", Text: "👍"})
	if got = readQueue(t, dir, 1); len(got) != 3 || got[2].Kind != "REACTION" {
		t.Fatalf("reaction after the hold: %+v", got)
	}
}

func TestHoldRestartAndRepeatedEventsCannotResurrectMessages(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	hold := wire.InMsg{Chat: g, ID: "hold", Text: "/hold"}
	msg := wire.InMsg{Chat: g, ID: "report", Text: "report", Forwarded: true}
	s.onMessage(hold)
	s.onMessage(msg)
	s.onMessage(msg)
	s.onMessage(wire.InMsg{Chat: g, ID: "repeat", Text: "/hold"})
	restarted := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
	restarted.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	got := readQueue(t, dir, 1)
	if len(got) != 1 || len(got[0].Members) != 1 {
		t.Fatalf("restart duplicated members: %+v", got)
	}
	restarted.onMessage(hold)
	restarted.onMessage(msg)
	restarted.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	restarted.onReaction(wire.InMsg{Chat: g, ID: "reaction", Target: "report", Text: "👍"})
	if got := readQueue(t, dir, 1); len(got) != 1 {
		t.Fatalf("replayed release: %+v", got)
	}
}

func TestHoldQueueFailureRetainsPackageAndRetryIsUnique(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	s.onMessage(wire.InMsg{Chat: g, ID: "report", Text: "report"})
	if err := os.Mkdir(delivery.QueuePath(s.dir, 1), 0700); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	wa.mu.Lock()
	notices := strings.Join(wa.sent, "\n")
	wa.mu.Unlock()
	if !strings.Contains(notices, "pending messages were kept") || strings.Contains(notices, "Sent 1") {
		t.Fatalf("failed write notices: %s", notices)
	}
	if err := os.Remove(delivery.QueuePath(s.dir, 1)); err != nil {
		t.Fatal(err)
	}
	restarted := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
	restarted.onMessage(wire.InMsg{Chat: g, ID: "retry", Text: "/send"})
	got := readQueue(t, dir, 1)
	if len(got) != 1 || len(got[0].Members) != 1 {
		t.Fatalf("lost failed package: %+v", got)
	}
	// Restore the release journal as it was immediately before queue insertion.
	h, err := s.q.ReadHold(s.dir, g)
	if err != nil {
		t.Fatal(err)
	}
	h.Active = true
	h.Pending = got[0].Members
	raw, _ := json.Marshal(h)
	var record map[string]any
	json.Unmarshal(raw, &record)
	record["release"] = map[string]any{"item": got[0], "count": 1}
	raw, _ = json.Marshal(record)
	if err := os.WriteFile(delivery.HoldPath(s.dir, g), raw, 0600); err != nil {
		t.Fatal(err)
	}
	restarted.onMessage(wire.InMsg{Chat: g, ID: "retry-after-crash", Text: "/send"})
	if got := readQueue(t, dir, 1); len(got) != 1 {
		t.Fatalf("crash duplicated release: %+v", got)
	}
	// The same crash, with the hold file walkie wrote itself before a queue write that failed.
	restarted.onMessage(wire.InMsg{Chat: g, ID: "hold-again", Text: "/hold"})
	restarted.onMessage(wire.InMsg{Chat: g, ID: "one", Text: "first"})
	restarted.onMessage(wire.InMsg{Chat: g, ID: "two", Text: "second"})
	queue := delivery.QueuePath(s.dir, 1)
	if err := os.Rename(queue, queue+".kept"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(queue, 0700); err != nil {
		t.Fatal(err)
	}
	restarted.onReaction(wire.InMsg{Chat: g, ID: "r1", Target: "one", Text: "👍"})
	before, err := os.ReadFile(delivery.HoldPath(s.dir, g))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(queue); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(queue+".kept", queue); err != nil {
		t.Fatal(err)
	}
	restarted.onReaction(wire.InMsg{Chat: g, ID: "r2", Target: "one", Text: "👍"})
	if err := os.WriteFile(delivery.HoldPath(s.dir, g), before, 0600); err != nil {
		t.Fatal(err)
	}
	newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60)).onMessage(wire.InMsg{Chat: g, ID: "rest", Text: "/send"})
	var sent []string
	for _, item := range readQueue(t, dir, 1) {
		for _, m := range item.Members {
			sent = append(sent, m.ID)
		}
	}
	if strings.Join(sent, " ") != "report one two" {
		t.Fatalf("after the crash the queue holds %q, want each message once", sent)
	}
}

func TestHoldMediaWithoutCaptionsCannotLeak(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	fetch := func(context.Context) ([]byte, error) { return []byte("media"), nil }
	for _, m := range []wire.InMsg{{Chat: g, ID: "photo", Text: " ", Image: fetch}, {Chat: g, ID: "voice", Voice: fetch, Forwarded: true}, {Chat: g, ID: "document", Attachment: &wire.Attachment{Kind: "document", Name: "report.txt"}, Media: fetch}} {
		s.onMessage(m)
	}
	if got := readQueue(t, dir, 1); len(got) != 0 {
		t.Fatalf("media escaped hold: %+v", got)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	got := readQueue(t, dir, 1)
	if len(got) != 1 || len(got[0].Members) != 3 {
		t.Fatalf("mixed media package: %+v", got)
	}
	members := got[0].Members
	if !strings.Contains(members[0].Text, "[image ") || !strings.Contains(members[1].Text, "[voice ") || !members[1].Forwarded || members[2].Attachment == nil || members[2].Attachment.Path == "" {
		t.Fatalf("lost saved media: %+v", members)
	}
}

func TestHoldControlsAndIsolation(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*server, string)
		want int
		kind string
	}{
		{"send without hold", func(s *server, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"}) }, 0, ""},
		{"cancel without hold", func(s *server, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "cancel", Text: "/cancel"}) }, 0, ""},
		{"empty hold", func(s *server, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
			s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
			s.onMessage(wire.InMsg{Chat: g, ID: "normal", Text: "hello"})
		}, 1, "ORDER"},
		{"forwarded hold is reference", func(s *server, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "forward", Text: "/hold", Forwarded: true})
		}, 1, "REFERENCE"},
		{"controls and old reactions stay quiet", func(s *server, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
			for i, text := range []string{"Resume", "/new"} {
				s.onMessage(wire.InMsg{Chat: g, ID: fmt.Sprint(i), Text: text})
			}
			for i, text := range []string{"👍", "❌", "✅", "🙂"} {
				s.onReaction(wire.InMsg{Chat: g, ID: fmt.Sprint("r", i), Target: "SENT1", Text: text})
			}
			// A control word that was held would come out with this send.
			s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
		}, 0, ""},
		{"other sender cannot start hold", func(s *server, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "foreign", Text: "/hold", Other: true})
			s.onMessage(wire.InMsg{Chat: g, ID: "normal", Text: "hello"})
		}, 1, "ORDER"},
		{"daemon echo cannot start hold", func(s *server, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "SENT1", Text: "/hold"})
			s.onMessage(wire.InMsg{Chat: g, ID: "normal", Text: "hello"})
		}, 1, "ORDER"},
		{"ordinary reaction outside hold", func(s *server, g string) {
			s.onReaction(wire.InMsg{Chat: g, ID: "reaction", Target: "SENT1", Text: "👍"})
		}, 1, "REACTION"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			g := ownGroup(t, s)
			liveSession(t, dir, 1, g)
			tc.run(s, g)
			got := readQueue(t, dir, 1)
			if len(got) != tc.want || (len(got) > 0 && got[0].Kind != tc.kind) {
				t.Fatalf("unexpected harness items: %+v", got)
			}
		})
	}
}

func TestHoldCancelReactionOnlyRemovesItsPrefix(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	for _, id := range []string{"a", "b", "c"} {
		s.onMessage(wire.InMsg{Chat: g, ID: id, Text: id})
	}
	s.onReaction(wire.InMsg{Chat: g, ID: "foreign", Target: "b", Text: "❌", Other: true})
	s.onReaction(wire.InMsg{Chat: g, ID: "cancel", Target: "b", Text: "❌"})
	s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	got := readQueue(t, dir, 1)
	if len(got) != 1 || len(got[0].Members) != 1 || got[0].Members[0].ID != "c" {
		t.Fatalf("cancel prefix: %+v", got)
	}
}

func TestHoldInvalidStateBlocksDelivery(t *testing.T) {
	for _, data := range []string{"null", "{}", "broken json"} {
		t.Run(data, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			g := ownGroup(t, s)
			liveSession(t, dir, 1, g)
			s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
			if err := os.WriteFile(delivery.HoldPath(s.dir, g), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			s.onMessage(wire.InMsg{Chat: g, ID: "report", Text: "private report"})
			if got := readQueue(t, dir, 1); len(got) != 0 {
				t.Fatalf("bad state released content: %+v", got)
			}
		})
	}
}

func TestHoldReleasedPackageIsOneVisibleOpenOrder(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	s.onMessage(wire.InMsg{Chat: g, ID: "reference", Text: "report", Forwarded: true})
	s.onMessage(wire.InMsg{Chat: g, ID: "request", Text: "please investigate"})
	s.onReaction(wire.InMsg{Chat: g, ID: "send", Target: "request", Text: "👍"})
	a := &fixtureAdapter{answers: []delivery.Admission{delivery.AdmissionConfirmed}}
	ok, n, err := watchOnce(t, dir, 1, a)
	if err != nil || !ok || n != 1 {
		t.Fatalf("handoff: %v %d %v", ok, n, err)
	}
	orders := orderbook.ReadOrders(s.dir, 1)
	if len(orders) != 1 || orders[0].Message() != "request" || orders[0].Text != "please investigate" {
		t.Fatalf("open orders: %+v", orders)
	}
}

func TestHoldMediaRechecksTheBindingAfterDownload(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	s.onMessage(wire.InMsg{Chat: g, ID: "photo", Image: func(context.Context) ([]byte, error) {
		if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "group"), []byte("other@g.us"), 0600); err != nil {
			t.Fatal(err)
		}
		return []byte("photo"), nil
	}})
	h, err := s.q.ReadHold(s.dir, g)
	if err != nil || len(h.Pending) != 0 {
		t.Fatalf("stored media using stale binding: %+v %v", h, err)
	}
}

func TestHoldOldControlEventsCannotAffectANewPackage(t *testing.T) {
	for _, command := range []string{"/send", "/cancel"} {
		t.Run(command, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			g := ownGroup(t, s)
			liveSession(t, dir, 1, g)
			old := wire.InMsg{Chat: g, ID: "old-control", Text: command}
			s.onMessage(old)
			s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
			s.onMessage(wire.InMsg{Chat: g, ID: "report", Text: "report"})
			s.onReaction(wire.InMsg{Chat: g, ID: "old-reaction", Target: "SENT1", Text: "👍"})
			s.onMessage(old)
			h, err := s.q.ReadHold(s.dir, g)
			if err != nil || !h.Active || len(h.Pending) != 1 || len(readQueue(t, dir, 1)) != 0 {
				t.Fatalf("old control changed new package: %+v %v", h, err)
			}
			s.onMessage(wire.InMsg{Chat: g, ID: "cancel", Text: "/cancel"})
			s.onReaction(wire.InMsg{Chat: g, ID: "old-reaction", Target: "SENT1", Text: "👍"})
			if got := readQueue(t, dir, 1); len(got) != 0 {
				t.Fatalf("held reaction replay reached harness: %+v", got)
			}
		})
	}
}

func TestHoldWordsWorkWithoutTheSlash(t *testing.T) {
	t.Run("bare send with nothing held is answered, not queued", func(t *testing.T) {
		for _, word := range []string{"send", "Cancel", "SEND"} {
			s, wa, dir := newTestServer(t)
			g := ownGroup(t, s)
			liveSession(t, dir, 1, g)
			s.onMessage(wire.InMsg{Chat: g, ID: "w", Text: word})
			if got := readQueue(t, dir, 1); len(got) != 0 {
				t.Fatalf("%s queued %+v", word, got)
			}
			if lines := wa.sentLines(); len(lines) != 1 || !strings.Contains(lines[0], "No messages are held.") {
				t.Fatalf("%s: %q", word, lines)
			}
		}
	})
	t.Run("bare hold then bare send releases the held order", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		g := ownGroup(t, s)
		liveSession(t, dir, 1, g)
		s.onMessage(wire.InMsg{Chat: g, ID: "h", Text: "Hold"})
		s.onMessage(wire.InMsg{Chat: g, ID: "o", Text: "fix the tests"})
		if got := readQueue(t, dir, 1); len(got) != 0 {
			t.Fatalf("held order queued early: %+v", got)
		}
		s.onMessage(wire.InMsg{Chat: g, ID: "s", Text: "send"})
		if got := readQueue(t, dir, 1); len(got) != 1 {
			t.Fatalf("queue after send: %+v", got)
		}
		if lines := wa.sentLines(); !strings.Contains(lines[0], "hold, send and cancel") {
			t.Fatalf("hold notice does not name the short forms: %q", lines[0])
		}
	})
	t.Run("a bare word in a swipe-reply reaches the agent", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		g := ownGroup(t, s)
		liveSession(t, dir, 1, g)
		s.onMessage(wire.InMsg{Chat: g, ID: "q", Text: "send", Quoted: "SENT1"})
		if got := readQueue(t, dir, 1); len(got) != 1 {
			t.Fatalf("swipe-reply send: %+v", got)
		}
	})
	t.Run("a slash hold in a swipe-reply still holds", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		g := ownGroup(t, s)
		liveSession(t, dir, 1, g)
		s.onMessage(wire.InMsg{Chat: g, ID: "h", Text: "/hold", Quoted: "SENT1"})
		s.onMessage(wire.InMsg{Chat: g, ID: "o", Text: "fix the tests"})
		if got := readQueue(t, dir, 1); len(got) != 0 {
			t.Fatalf("not held: %+v", got)
		}
	})
}
