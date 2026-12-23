package app

import (
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

const notQueuedText = "Not queued, send it again."

// sentTo counts the plain texts the fake sent to one group with this exact text.
func sentTo(wa *fakeWA, group, text string) int {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	n := 0
	for _, line := range wa.sent {
		if line == "text "+group+" "+text {
			n++
		}
	}
	return n
}

func TestQueueWriteFailureRepliesInGroup(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	// A folder where the queue file belongs makes the open fail.
	if err := os.MkdirAll(delivery.QueuePath(s.dir, 1), 0o700); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "IN1", Text: "please deploy"})
	if got := sentTo(wa, g, notQueuedText); got != 1 {
		t.Fatalf("sent %q, want one %q in the group", wa.sent, notQueuedText)
	}
}

func TestQueuedOrderGetsNoNotQueuedReply(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "IN1", Text: "please deploy"})
	if got := readQueue(t, dir, 1); len(got) != 1 || got[0].ID != "IN1" {
		t.Fatalf("queue %+v, want the one order", got)
	}
	if got := sentTo(wa, g, notQueuedText); got != 0 {
		t.Fatalf("sent %q, want no reply for a queued order", wa.sent)
	}
}

// A failed inbox write only logs: the order still reaches the queue and the group hears nothing.
func TestInboxWriteFailureOnlyLogs(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	if err := os.MkdirAll(filepath.Join(dir, "inbox.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "IN1", Text: "please deploy"})
	if got := readQueue(t, dir, 1); len(got) != 1 || got[0].ID != "IN1" {
		t.Fatalf("queue %+v, want the order despite the inbox failure", got)
	}
	if got := sentTo(wa, g, notQueuedText); got != 0 {
		t.Fatalf("sent %q, want no reply for an inbox failure", wa.sent)
	}
}
