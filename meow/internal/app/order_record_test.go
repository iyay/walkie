package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestOrderRecordFindsAnOrderOnlyForTheSessionItWentTo(t *testing.T) {
	s, dir, group1, group2 := orderRecordRig(t)
	before := time.Now()
	s.onMessage(wire.InMsg{Chat: group1, ID: "O1", Text: "build the login page"})
	s.onMessage(wire.InMsg{Chat: group2, ID: "O2", Text: "fix the footer"})
	after := time.Now()

	e, ok := delivery.DeliveredOrder(dir, 1, "O1", after)
	if !ok || e.Chat != group1 || e.Text != "build the login page" {
		t.Fatalf("order to session 1: %+v %v", e, ok)
	}
	if e.Time.Before(before) || e.Time.After(after) {
		t.Fatalf("order time %v, want between %v and %v", e.Time, before, after)
	}
	if e, ok := delivery.DeliveredOrder(dir, 2, "O2", after); !ok || e.Chat != group2 || e.Text != "fix the footer" {
		t.Fatalf("order to session 2: %+v %v", e, ok)
	}
	// An order is found only under the session the router gave it to.
	for _, tc := range []struct {
		n  int
		id string
	}{{2, "O1"}, {1, "O2"}, {3, "O1"}, {0, "O1"}, {-1, "O1"}, {100, "O1"}, {1, "NOPE"}, {1, ""}} {
		if e, ok := delivery.DeliveredOrder(dir, tc.n, tc.id, after); ok {
			t.Errorf("session %d id %q found %+v", tc.n, tc.id, e)
		}
	}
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

// The record lives on disk, so a new daemon on the same state folder still finds what the old
// one delivered, and adds to it without losing it.
func TestOrderRecordSurvivesADaemonRestart(t *testing.T) {
	s, dir, group1, _ := orderRecordRig(t)
	s.onMessage(wire.InMsg{Chat: group1, ID: "O1", Text: "first"})
	again := newServer(dir, s.phone, s.wa, delivery.NewLimiter(60, 10, 60))
	again.notify, again.exit = s.notify, s.exit
	again.onMessage(wire.InMsg{Chat: group1, ID: "O2", Text: "second"})
	for id, text := range map[string]string{"O1": "first", "O2": "second"} {
		if e, ok := delivery.DeliveredOrder(dir, 1, id, time.Now()); !ok || e.Text != text {
			t.Fatalf("%s after restart: %+v %v", id, e, ok)
		}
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

// writeRecord puts entries straight in session 1's record file, the way the daemon writes them.
func writeRecord(t *testing.T, dir string, entries ...delivery.DeliveredEntry) {
	t.Helper()
	var b strings.Builder
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(delivery.OrderRecordPath(dir, 1), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOrderRecordDropsOrdersOlderThanOneHourWhenItWrites(t *testing.T) {
	s, dir, group1, _ := orderRecordRig(t)
	now := time.Now()
	writeRecord(t, dir,
		delivery.DeliveredEntry{ID: "OLD", Chat: group1, Text: "stale", Time: now.Add(-2 * time.Hour)},
		delivery.DeliveredEntry{ID: "KEEP", Chat: group1, Text: "recent", Time: now.Add(-time.Minute)},
	)
	s.onMessage(wire.InMsg{Chat: group1, ID: "O1", Text: "next order"})
	data, err := os.ReadFile(delivery.OrderRecordPath(dir, 1))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "OLD") {
		t.Fatalf("an order older than one hour stayed in the file:\n%s", data)
	}
	for _, id := range []string{"KEEP", "O1"} {
		if _, ok := delivery.DeliveredOrder(dir, 1, id, time.Now()); !ok {
			t.Fatalf("%s lost when the file was trimmed", id)
		}
	}
}

func TestOrderRecordStaysUnderItsSizeCap(t *testing.T) {
	s, dir, group1, _ := orderRecordRig(t)
	now := time.Now()
	// Two of these fit under the cap and a third does not, so the file has to drop its oldest.
	big := strings.Repeat("a", 480<<10)
	var fill []delivery.DeliveredEntry
	for i := 0; len(fill)*len(big) < 2*delivery.OrderRecordCap; i++ {
		fill = append(fill, delivery.DeliveredEntry{ID: fmt.Sprintf("F%d", i), Chat: group1, Text: big, Time: now.Add(-time.Minute)})
	}
	// The file starts over the cap, the way it might after a crash or a hand edit. The
	// daemon then refuses to trust it, and its next write starts the file clean.
	writeRecord(t, dir, fill...)
	if _, ok := delivery.DeliveredOrder(dir, 1, "F0", time.Now()); ok {
		t.Fatal("a record file over its cap was trusted")
	}
	s.onMessage(wire.InMsg{Chat: group1, ID: "O1", Text: "next order"})
	if fi, err := os.Stat(delivery.OrderRecordPath(dir, 1)); err != nil || fi.Size() > delivery.OrderRecordCap {
		t.Fatalf("record file %v %v, want at most %d bytes", fi, err, delivery.OrderRecordCap)
	}
	if _, ok := delivery.DeliveredOrder(dir, 1, "O1", time.Now()); !ok {
		t.Fatal("newest order lost")
	}
	// Orders each under the cap keep the file under it after every write, and keep the newest
	// two. Two records fit, so one more than that fills the file and pushes the oldest out.
	for i := 0; i < delivery.OrderRecordCap/len(big)+1; i++ {
		s.onMessage(wire.InMsg{Chat: group1, ID: fmt.Sprintf("B%d", i), Text: big})
		if fi, err := os.Stat(delivery.OrderRecordPath(dir, 1)); err != nil || fi.Size() > delivery.OrderRecordCap {
			t.Fatalf("after order %d: record file %v %v, want at most %d bytes", i, fi, err, delivery.OrderRecordCap)
		}
		for _, id := range []string{fmt.Sprintf("B%d", i), fmt.Sprintf("B%d", i-1)} {
			if _, ok := delivery.DeliveredOrder(dir, 1, id, time.Now()); !ok && id != "B-1" {
				t.Fatalf("after order %d: %s lost", i, id)
			}
		}
	}
	if _, ok := delivery.DeliveredOrder(dir, 1, "O1", time.Now()); ok {
		t.Fatal("the oldest order stayed although the file was full")
	}
}

// A damaged record never crashes the daemon and never answers with a hit it cannot prove.
func TestOrderRecordCorruptFileGivesNoHit(t *testing.T) {
	s, dir, group1, _ := orderRecordRig(t)
	good, _ := json.Marshal(delivery.DeliveredEntry{ID: "GOOD", Chat: group1, Text: "fine", Time: time.Now()})
	for _, tc := range []struct{ name, body string }{
		{"garbage", "not json at all\n\x00\xff"},
		{"cut short", `{"id":"O1","chat":"` + group1 + `","text":"half`},
		{"no time", `{"id":"O1","chat":"` + group1 + `","text":"no time"}` + "\n"},
		{"wrong types", `{"id":1,"chat":2,"text":3,"time":"soon"}` + "\n"},
		{"mixed", "junk\n" + string(good) + "\n" + `{"id":"O1",` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(delivery.OrderRecordPath(dir, 1), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if e, ok := delivery.DeliveredOrder(dir, 1, "O1", time.Now()); ok {
				t.Fatalf("corrupt record gave a hit: %+v", e)
			}
			if _, ok := delivery.DeliveredOrder(dir, 1, "GOOD", time.Now()); ok != (tc.name == "mixed") {
				t.Fatalf("good line next to junk found %v", ok)
			}
			// The next order still records, on top of the damaged file.
			s.onMessage(wire.InMsg{Chat: group1, ID: "AFTER", Text: "go on"})
			if _, ok := delivery.DeliveredOrder(dir, 1, "AFTER", time.Now()); !ok {
				t.Fatal("an order after a corrupt file was not recorded")
			}
		})
	}
}
