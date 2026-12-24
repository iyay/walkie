package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/permission"
	"walkie/internal/wire"
)

// orderRecordRig is a server with session 1 in its own group, feedback switched on, and a
// second live session in a group of its own.
func orderRecordRig(t *testing.T) (s *server, dir, group1, group2 string) {
	t.Helper()
	s, _, dir, group1 = feedbackRoutingRig(t, true)
	group2 = makeGroup(t, s, "@2")
	liveSession(t, dir, 2, group2)
	return s, dir, group1, group2
}

// Only a typed text the router queued as ORDER goes in the record. Everything else that
// reaches the inbox from the linked account stays out.
func TestOrderRecordSkipsWhatIsNotADeliveredTextOrder(t *testing.T) {
	photo := func(context.Context) ([]byte, error) { return []byte("jpg"), nil }
	for _, tc := range []struct {
		name string
		send func(s *server, dir, group string)
	}{
		{"status", func(s *server, _, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "?"}) }},
		{"reaction", func(s *server, _, g string) {
			s.onReaction(wire.InMsg{Chat: g, ID: "X1", Target: "SENT1", Text: "ok"})
		}},
		{"forwarded", func(s *server, _, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "do this", Forwarded: true})
		}},
		{"photo", func(s *server, _, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "do this", Image: photo})
		}},
		{"voice", func(s *server, _, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "X1", Voice: photo}) }},
		{"document", func(s *server, _, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "do this", Attachment: &wire.Attachment{Kind: "document", Name: "plan.txt", MIME: "text/plain"}, Media: photo})
		}},
		{"own send echo", func(s *server, _, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "SENT1", Text: "do this"}) }},
		{"prompt answer", func(s *server, _, g string) {
			s.perms.Mu.Lock()
			s.perms.Open[permission.PermKey{N: 1, ID: "P1"}] = make(chan string, 1)
			s.perms.Mu.Unlock()
			s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "allow", Quoted: "P1"})
		}},
		{"wake word", func(s *server, dir, g string) {
			os.WriteFile(filepath.Join(dir, "sessions", "1", "idle"), nil, 0o600)
			s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "resume"})
			os.Remove(filepath.Join(dir, "sessions", "1", "idle"))
		}},
		{"new", func(s *server, dir, g string) {
			// A /new through onMessage starts a real terminal catch, so the router step is
			// driven straight, the same way onMessage calls it.
			s.mu.Lock()
			s.enqueue(delivery.ReadSessions(dir, time.Now()), wire.InMsg{Chat: g, ID: "X1", Text: "/new", Kind: "message"})
			s.mu.Unlock()
		}},
		{"feedback", func(s *server, _, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "/feedback nice"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, group1, _ := orderRecordRig(t)
			s.wake = func(int) {}
			tc.send(s, dir, group1)
			if e, ok := delivery.DeliveredOrder(dir, 1, "X1", time.Now()); ok {
				t.Fatalf("%s was recorded as an order: %+v", tc.name, e)
			}
			if e, ok := delivery.DeliveredOrder(dir, 1, "SENT1", time.Now()); ok {
				t.Fatalf("%s recorded walkie's own message: %+v", tc.name, e)
			}
			// A plain order after it still lands, so the rig itself records orders.
			s.onMessage(wire.InMsg{Chat: group1, ID: "O1", Text: "carry on"})
			if _, ok := delivery.DeliveredOrder(dir, 1, "O1", time.Now()); !ok {
				t.Fatal("a plain order after it was not recorded")
			}
		})
	}
}

func TestOrderRecordForgetsAnOrderAfterOneHour(t *testing.T) {
	s, dir, group1, _ := orderRecordRig(t)
	s.onMessage(wire.InMsg{Chat: group1, ID: "O1", Text: "ship it"})
	e, ok := delivery.DeliveredOrder(dir, 1, "O1", time.Now())
	if !ok {
		t.Fatal("fresh order not found")
	}
	if _, ok := delivery.DeliveredOrder(dir, 1, "O1", e.Time.Add(time.Hour-time.Nanosecond)); !ok {
		t.Fatal("order just under one hour old was not found")
	}
	if _, ok := delivery.DeliveredOrder(dir, 1, "O1", e.Time.Add(time.Hour)); ok {
		t.Fatal("order one hour old was still found")
	}
	if _, ok := delivery.DeliveredOrder(dir, 1, "O1", e.Time.Add(2*time.Hour)); ok {
		t.Fatal("order two hours old was still found")
	}
}

func TestOrderRecordFileIsOwnerOnly(t *testing.T) {
	s, dir, group1, _ := orderRecordRig(t)
	s.onMessage(wire.InMsg{Chat: group1, ID: "O1", Text: "first"})
	s.onMessage(wire.InMsg{Chat: group1, ID: "O2", Text: "second"})
	fi, err := os.Stat(delivery.OrderRecordPath(dir, 1))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record file %v %v, want mode 0600", fi, err)
	}
}
