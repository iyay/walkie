package app

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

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
	// The resume word wakes the session, so it gets no paused notice.
	s, wa, _, g = pauseRig(t, "stop")
	s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "resume"})
	if got := sentTo(wa, g, pauseNoticeText); got != 0 {
		t.Fatalf("sent %q, want no pause notice for the resume word", wa.sent)
	}
	// Only an order gets the notice. A status question is queued and gets none.
	s, wa, dir, g = pauseRig(t, "stop")
	s.onMessage(wire.InMsg{Chat: g, ID: "X1", Text: "?"})
	if q := readQueue(t, dir, 1); len(q) != 1 || q[0].Kind != "STATUS" || sentTo(wa, g, pauseNoticeText) != 0 {
		t.Fatalf("queue %+v, sent %q, want a queued question and no pause notice", q, wa.sent)
	}
}
