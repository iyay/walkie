package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/wire"
)

// When the groups file cannot be read, a message from a session's own group is not kept, and
// the group hears once that it should send it again.
func TestUnreadableGroupsFileSaysSendItAgain(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	path := filepath.Join(dir, "groups")
	data, _ := os.ReadFile(path)
	os.Remove(path)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(path); os.WriteFile(path, data, 0o600) })
	wa.mu.Lock()
	before := len(wa.sent)
	wa.mu.Unlock()
	s.onMessage(wire.InMsg{Chat: g, ID: "lost-1", Text: "do the thing"})
	wa.mu.Lock()
	got := wa.sent[before:]
	wa.mu.Unlock()
	if len(got) != 1 || !strings.Contains(got[0], "Not queued, send it again.") {
		t.Fatalf("sent %q, want one send-it-again notice", got)
	}
	if q := readQueue(t, dir, 1); len(q) != 0 {
		t.Fatalf("the message was queued: %+v", q)
	}
	// The notice comes back as an echo, and more messages arrive: none of them starts a loop.
	for i := 0; i < 5; i++ {
		s.onMessage(wire.InMsg{Chat: g, ID: fmt.Sprintf("echo-%d", i), Text: "Not queued, send it again."})
	}
	wa.mu.Lock()
	again := len(wa.sent) - before
	wa.mu.Unlock()
	if again != 1 {
		t.Fatalf("%d notices, want one a minute", again)
	}
}

// A chat no session owns gets nothing, even when the groups file cannot be read.
func TestUnreadableGroupsFileTellsNoStranger(t *testing.T) {
	s, wa, dir := newTestServer(t)
	path := filepath.Join(dir, "groups")
	os.Remove(path)
	os.Mkdir(path, 0o700)
	t.Cleanup(func() { os.Remove(path) })
	s.onMessage(wire.InMsg{Chat: "120363000000000555@g.us", ID: "x", Text: "hi"})
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if len(wa.sent) != 0 {
		t.Fatalf("sent %q to a stranger", wa.sent)
	}
}
