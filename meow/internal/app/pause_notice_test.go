package app

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/peers"
	"walkie/internal/wire"
)

// pauseRig is a daemon with session 1 in its own group, held back by mark ("stop", "idle" or
// none). Wakes are caught, so a resume never starts a real child.
func pauseRig(t *testing.T, mark string) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.wake = func(int) {}
	if mark != "" {
		setPauseMark(t, dir, 1, mark)
	}
	return s, wa, dir, g
}

// setPauseMark pauses session n the way walkie stop or the idle stop does.
func setPauseMark(t *testing.T, dir string, n int, mark string) {
	t.Helper()
	p := filepath.Join(dir, "sessions", strconv.Itoa(n), mark)
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A later pause must read as a new one even inside the same clock tick.
	later := time.Now().Add(time.Duration(len(mark)) * time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
}

func TestPausedSessionTellsTheUserOncePerPause(t *testing.T) {
	photo := func(context.Context) ([]byte, error) { return []byte("jpg"), nil }
	items := []struct {
		name   string
		send   func(s *server, g string)
		queued bool // whether the item lands in the queue at all
		notice bool // whether a marked session answers it
	}{
		{"text order", func(s *server, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "also fix Y"}) }, true, true},
		{"media order", func(s *server, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "look", Attachment: &wire.Attachment{Kind: "document", Name: "plan.txt", MIME: "text/plain"}, Media: photo})
		}, true, true},
		{"wake word", func(s *server, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "resume"}) }, false, false},
		{"status question", func(s *server, g string) { s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "?"}) }, true, false},
		{"reaction", func(s *server, g string) { s.onReaction(wire.InMsg{Chat: g, ID: "X1", Text: "👍", Target: "SENT1"}) }, true, false},
		{"forwarded text", func(s *server, g string) {
			s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "see this", Forwarded: true})
		}, true, false},
	}
	for _, mark := range []string{"stop", "idle", ""} {
		for _, it := range items {
			t.Run(mark+"/"+it.name, func(t *testing.T) {
				s, wa, dir, g := pauseRig(t, mark)
				it.send(s, g)
				want := 0
				if it.notice && mark != "" {
					want = 1
				}
				if got := sentTo(wa, g, pauseNoticeText); got != want {
					t.Fatalf("sent %q, want %d pause notice", wa.sent, want)
				}
				// With no mark the wake word is a plain order, so it is queued.
				wantQueued := it.queued || mark == ""
				if queued := len(readQueue(t, dir, 1)) == 1; queued != wantQueued {
					t.Fatalf("queued %v, want %v", queued, wantQueued)
				}
			})
		}
	}
}

func TestPauseNoticeComesBackAfterAResumeAndANewPause(t *testing.T) {
	s, wa, dir, g := pauseRig(t, "stop")
	s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "first"})
	s.onMessage(wire.InMsg{Chat: g, ID: "X2", Text: "second"})
	if got := sentTo(wa, g, pauseNoticeText); got != 1 {
		t.Fatalf("sent %q, want one notice for two orders in one pause", wa.sent)
	}
	if got := len(readQueue(t, dir, 1)); got != 2 {
		t.Fatalf("queue holds %d, want both orders kept", got)
	}
	// Any resume takes the mark away; a new pause writes a new one.
	if err := os.Remove(filepath.Join(dir, "sessions", "1", "stop")); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "X3", Text: "awake now"})
	setPauseMark(t, dir, 1, "idle")
	s.onMessage(wire.InMsg{Chat: g, ID: "X4", Text: "paused again"})
	if got := sentTo(wa, g, pauseNoticeText); got != 2 {
		t.Fatalf("sent %q, want a second notice after a new pause", wa.sent)
	}
}

func TestPauseNoticeGoesToTheAnnouncementAnOrderCameFrom(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	s.wake = func(int) {}
	setPauseMark(t, dir, ws.DispatcherSession, "stop")
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "A1", Text: "plan the release"})
	if got := len(readQueue(t, dir, ws.DispatcherSession)); got != 1 {
		t.Fatalf("queue holds %d, want the order kept", got)
	}
	if got := sentTo(wa, ws.Announcement, pauseNoticeText); got != 1 {
		t.Fatalf("sent %q, want one pause notice in the Announcement", wa.sent)
	}
}

// Items from other agents reach the queue through AppendPeer, never through the user's own
// route, so a paused session says nothing for them.
func TestPauseNoticeSkipsPeerItemsAndRelayedOrders(t *testing.T) {
	for _, kind := range []string{peers.KindPeer, wire.KindOrderVia} {
		t.Run(kind, func(t *testing.T) {
			s, wa, dir, g := pauseRig(t, "stop")
			if err := s.q.AppendPeer(s.dir, delivery.Routed{N: 1, Kind: kind, ID: "P1", Time: time.Now().Unix(), Text: "from a peer"}); err != nil {
				t.Fatal(err)
			}
			if got := len(readQueue(t, dir, 1)); got != 1 {
				t.Fatalf("queue holds %d, want the item kept", got)
			}
			if got := sentTo(wa, g, pauseNoticeText); got != 0 {
				t.Fatalf("sent %q, want no pause notice", wa.sent)
			}
		})
	}
}
