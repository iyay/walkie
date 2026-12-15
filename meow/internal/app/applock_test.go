package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// holdWA holds every app state call (mark, chat delete, recovery) until the test lets it go,
// and counts how many run at once.
type holdWA struct {
	*fakeWA
	started chan string   // each held call says what it is here
	release chan struct{} // closed to let every held call finish
	countMu sync.Mutex
	running int
	most    int
}

func newHoldWA(f *fakeWA) *holdWA {
	return &holdWA{fakeWA: f, started: make(chan string, 16), release: make(chan struct{})}
}

func (w *holdWA) hold(ctx context.Context, what string) error {
	w.countMu.Lock()
	w.running++
	w.most = max(w.most, w.running)
	w.countMu.Unlock()
	defer func() {
		w.countMu.Lock()
		w.running--
		w.countMu.Unlock()
	}()
	w.started <- what
	select {
	case <-w.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *holdWA) MarkUnread(ctx context.Context, jid, msgID string) error {
	return w.hold(ctx, "mark "+jid)
}
func (w *holdWA) DeleteChat(ctx context.Context, jid string) error {
	return w.hold(ctx, "delete "+jid)
}
func (w *holdWA) Recover(ctx context.Context, name appstate.WAPatchName) error {
	return w.hold(ctx, "recover "+string(name))
}

// waitHeld waits until a held call has started, or fails the test.
func waitHeld(t *testing.T, w *holdWA) string {
	t.Helper()
	select {
	case what := <-w.started:
		return what
	case <-time.After(2 * time.Second):
		t.Fatal("no app state call started")
		return ""
	}
}

// answerSoon runs one request and fails the test when it does not answer in time,
// which is what a request stuck behind the server's lock looks like.
func answerSoon(t *testing.T, s *server, r wire.Request) daemonapi.Response {
	t.Helper()
	got := make(chan daemonapi.Response, 1)
	go func() { got <- s.handle(r) }()
	select {
	case resp := <-got:
		return resp
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not answer while a slow call was held", r.Cmd)
		return daemonapi.Response{}
	}
}

// startHeld sends a request whose app state call the fake holds, and returns where its answer lands.
func startHeld(t *testing.T, s *server, w *holdWA, r wire.Request) chan daemonapi.Response {
	t.Helper()
	done := make(chan daemonapi.Response, 1)
	go func() { done <- s.handle(r) }()
	waitHeld(t, w)
	return done
}

func TestAppLockHeldMarkDoesNotHoldBackOtherRequests(t *testing.T) {
	s, wa, _ := newTestServer(t)
	g := makeGroup(t, s, "@1")
	w := newHoldWA(wa)
	s.wa = w
	done := startHeld(t, s, w, wire.Request{Cmd: "markunread", To: g, Text: "m1"})

	if r := answerSoon(t, s, wire.Request{Cmd: "status"}); !r.OK || r.Status != "linked" {
		t.Fatalf("status behind a held mark: %+v", r)
	}
	if r := answerSoon(t, s, wire.Request{Cmd: "send", To: g, Text: "hi"}); !r.OK {
		t.Fatalf("send behind a held mark: %+v", r)
	}
	// A group walkie did not make is turned away at once, not after the held mark.
	if r := answerSoon(t, s, wire.Request{Cmd: "markunread", To: "120363999999999999@g.us", Text: "m2"}); r.OK || r.Error != "not a group walkie made" {
		t.Fatalf("mark on a stranger group: %+v", r)
	}

	close(w.release)
	if r := <-done; !r.OK {
		t.Fatalf("held mark: %+v", r)
	}
}

func TestAppLockOneAppStateCallAtATime(t *testing.T) {
	s, wa, _ := newTestServer(t)
	g := makeGroup(t, s, "@1")
	w := newHoldWA(wa)
	s.wa = w
	done := startHeld(t, s, w, wire.Request{Cmd: "markunread", To: g, Text: "m1"})

	// The second mark has to wait for the first. Its time runs out while it waits, so it
	// gives up with a clear error and never reaches WhatsApp.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	r := s.handleCtx(ctx, wire.Request{Cmd: "markunread", To: g, Text: "m2"})
	if r.OK || r.Error != "timed out waiting for the app state lock" {
		t.Fatalf("second mark while the first is held: %+v", r)
	}

	close(w.release)
	if r := <-done; !r.OK {
		t.Fatalf("held mark: %+v", r)
	}
	if len(w.started) != 0 {
		t.Fatalf("the waiting mark reached WhatsApp: %q", <-w.started)
	}
	w.countMu.Lock()
	defer w.countMu.Unlock()
	if w.most != 1 {
		t.Fatalf("%d app state calls ran at once", w.most)
	}
}

func TestAppLockRecoverDoesNotHoldBackOtherRequests(t *testing.T) {
	s, wa, _ := newTestServer(t)
	g := makeGroup(t, s, "@1")
	w := newHoldWA(wa)
	s.wa = w
	done := startHeld(t, s, w, wire.Request{Cmd: "recover"})

	if r := answerSoon(t, s, wire.Request{Cmd: "status"}); !r.OK {
		t.Fatalf("status behind a held recovery: %+v", r)
	}
	if r := answerSoon(t, s, wire.Request{Cmd: "send", To: g, Text: "hi"}); !r.OK {
		t.Fatalf("send behind a held recovery: %+v", r)
	}

	close(w.release)
	want := string(appstate.WAPatchRegularHigh) + " recovered; " + string(appstate.WAPatchRegularLow) + " recovered"
	if r := <-done; !r.OK || r.Status != want {
		t.Fatalf("held recovery: %+v", r)
	}
}

func TestAppLockLeaveDeleteDoesNotHoldBackOtherRequests(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := makeGroup(t, s, "@1")
	keep := makeGroup(t, s, "@2")
	w := newHoldWA(wa)
	s.wa = w
	done := startHeld(t, s, w, wire.Request{Cmd: "leave", To: g})

	if r := answerSoon(t, s, wire.Request{Cmd: "status"}); !r.OK {
		t.Fatalf("status behind a held chat delete: %+v", r)
	}
	if r := answerSoon(t, s, wire.Request{Cmd: "send", To: keep, Text: "hi"}); !r.OK {
		t.Fatalf("send behind a held chat delete: %+v", r)
	}
	// The leave itself was done and saved before its chat delete started.
	if got := leftGroups(t, dir); got != g {
		t.Fatalf("left-groups while the delete is held = %q", got)
	}

	close(w.release)
	if r := <-done; !r.OK {
		t.Fatalf("held leave: %+v", r)
	}
}

func TestAppLockLateDeleteDoesNotHoldBackOtherRequests(t *testing.T) {
	s, wa, _ := newTestServer(t)
	g := makeGroup(t, s, "@1")
	w := newHoldWA(wa)
	s.wa = w
	s.deleteAgain = 0
	go s.deleteAgainLater(g)
	if what := waitHeld(t, w); what != "delete "+g {
		t.Fatalf("held call = %q", what)
	}

	if r := answerSoon(t, s, wire.Request{Cmd: "status"}); !r.OK {
		t.Fatalf("status behind a held late delete: %+v", r)
	}
	if r := answerSoon(t, s, wire.Request{Cmd: "send", To: g, Text: "hi"}); !r.OK {
		t.Fatalf("send behind a held late delete: %+v", r)
	}
	close(w.release)
}

// The dropped link forgets the session while a request may still read who is linked.
func TestLoggedOutDoesNotRaceARequest(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.exit = func(int) {}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			s.handle(wire.Request{Cmd: "status"})
		}
	}()
	s.onLoggedOut()
	<-done
}
