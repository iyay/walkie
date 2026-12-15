package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/wire"
)

// Three left groups, in the order deleteleft walks them.
var leftIDs = []string{"120363000000000071@g.us", "120363000000000072@g.us", "120363000000000073@g.us"}

func writeLeft(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "left-groups"), []byte(strings.Join(leftIDs, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// cancelAfterDeleteWA ends the request's time right after the first chat delete goes through.
type cancelAfterDeleteWA struct {
	*fakeWA
	cancel context.CancelFunc
}

func (w *cancelAfterDeleteWA) DeleteChat(ctx context.Context, jid string) error {
	err := w.fakeWA.DeleteChat(ctx, jid)
	w.cancel()
	return err
}

func TestDeleteLeftSkipsWhatItHadNoTimeFor(t *testing.T) {
	s, wa, dir := newTestServer(t)
	writeLeft(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.wa = &cancelAfterDeleteWA{fakeWA: wa, cancel: cancel}

	r := s.handleCtx(ctx, wire.Request{Cmd: "deleteleft"})
	want := "deleted 1 of 3; skipped (no time): " + leftIDs[1] + " " + leftIDs[2]
	if r.OK || r.Error != want {
		t.Fatalf("deleteleft out of time: %+v, want error %q", r, want)
	}
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if len(wa.deleted) != 1 || wa.deleted[0] != leftIDs[0] {
		t.Fatalf("deleted %v, want only %s", wa.deleted, leftIDs[0])
	}
}

func TestDeleteLeftStopsAfterADeleteThatRanOutOfTime(t *testing.T) {
	s, wa, dir := newTestServer(t)
	writeLeft(t, dir)
	w := newHoldWA(wa)
	s.wa = w
	// The first delete never gets an answer, so the request's time runs out inside it.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	r := s.handleCtx(ctx, wire.Request{Cmd: "deleteleft"})
	want := "deleted 0 of 3; failed: " + leftIDs[0] + "; skipped (no time): " + leftIDs[1] + " " + leftIDs[2]
	if r.OK || r.Error != want {
		t.Fatalf("deleteleft with a stuck delete: %+v, want error %q", r, want)
	}
	if n := len(w.started); n != 1 {
		t.Fatalf("%d chat deletes reached WhatsApp, want 1", n)
	}
}
