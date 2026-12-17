package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

func TestStartPinQueuesAndGoesUpOnce(t *testing.T) {
	s, _, g := repoPinServer(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := status(s, map[string]string{"repo": "skills"}); !r.OK || r.Status != "queued" {
		t.Fatalf("first status: %+v, want the pin queued", r)
	}
	if stored(t, s.dir, "id") != "" {
		t.Fatal("status-id written before the pin went up")
	}
	// A second start pin for the same session does not queue again.
	if r := status(s, map[string]string{"repo": "skills"}); !r.OK {
		t.Fatalf("second status: %+v", r)
	}
	items, _ := s.out.Items(g)
	if len(items) != 1 || items[0].Kind != delivery.OutboxPin {
		t.Fatalf("outbox %+v, want one pin", items)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := s.sendNext(time.Now()); !did {
		t.Fatal("the pin did not go")
	}
	if stored(t, s.dir, "id") == "" {
		t.Fatal("status-id not written when the pin went up")
	}
	if s.out.Count(g) != 0 {
		t.Fatal("the pin stayed queued")
	}
}

func TestAnnouncementPinQueuesAndGoesUpLater(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	got := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}})
	if !got.OK || got.Parts["pin_status"] != "queued" || got.Parts["pin_warning"] != "" {
		t.Fatalf("bind: %+v, want the pin queued", got)
	}
	// The pin is not up yet, so nothing records it; a rebind while it waits queues no second one.
	if saved, _ := workspaces.LoadIn(dir, ws.ID); saved.AnnouncementPin != 0 {
		t.Fatal("the attempt was recorded while the pin only waits")
	}
	if again := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}}); again.Parts["pin_status"] != "queued" || s.out.Count(ws.Announcement) != 1 {
		t.Fatalf("rebind: %+v, %d waiting", again, s.out.Count(ws.Announcement))
	}
	before := len(wa.sent)
	s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := s.sendNext(time.Now()); !did {
		t.Fatal("the Announcement pin did not go")
	}
	// The fake lists the pin call after the line it pins.
	if len(wa.sent) != before+2 || wa.sent[before] != annText(dir, ws.Announcement, ws.Name, 1) || !strings.HasPrefix(wa.sent[before+1], "pin "+ws.Announcement) {
		t.Fatalf("sent %q", wa.sent)
	}
	if s.out.Count(ws.Announcement) != 0 {
		t.Fatal("the pin stayed queued")
	}
	if saved, _ := workspaces.LoadIn(dir, ws.ID); saved.AnnouncementPin != 1 {
		t.Fatal("the pin went up but the attempt is not recorded")
	}
}

func TestASetAsideAnnouncementPinLetsARebindPin(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}})
	s.limit = delivery.NewLimiter(60, 60, 60)
	wa.sendErr = errors.New("refused")
	now := time.Now()
	for i := 0; i < outboxTries; i++ {
		s.sendNext(now)
		now = now.Add(time.Hour)
	}
	if s.out.Count(ws.Announcement) != 0 {
		t.Fatal("the refused pin still waits")
	}
	wa.sendErr = nil
	got := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}})
	if got.Parts["pin_status"] != "pinned" {
		t.Fatalf("rebind after a failed pin: %+v, want it pinned", got)
	}
	_ = dir
}

func TestATimedOutAnnouncementLineIsNotSentAgain(t *testing.T) {
	s, wa, _, ws := annPinRig(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}})
	s.limit = delivery.NewLimiter(60, 60, 60)
	old := outboxSendTimeout
	outboxSendTimeout = 10 * time.Millisecond
	t.Cleanup(func() { outboxSendTimeout = old })
	wa.hang = true
	s.sendNext(time.Now())
	if s.out.Count(ws.Announcement) != 0 {
		t.Fatal("a line that may have gone out still waits and would go twice")
	}
}

func TestAnItemSetAsideDuringItsUploadIsNotSent(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: "old chat"}); r.Status != "queued" {
		t.Fatalf("send: %+v", r)
	}
	items, _ := s.out.Items(group)
	// /new clears the chat while the picked item is on its way.
	s.mu.Lock()
	outbound.SetAsideGroup(s.dir, &s.orders, s.out, 1, group, "test")
	before := len(wa.sent)
	s.sendPicked(items[0], nil, "", time.Now())
	s.mu.Unlock()
	if len(wa.sent) != before {
		t.Fatalf("a set-aside item went out: %q", wa.sent[before:])
	}
	_ = dir
}

func TestNewSetsTheBacklogAsideAndPinsFirst(t *testing.T) {
	s, _, dir, group := sendTestSession(t)
	d := filepath.Join(dir, "sessions", "1")
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "old work"}})
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: "old answer", Parts: map[string]string{"close": "done"}}); r.Status != "queued" {
		t.Fatalf("send: %+v", r)
	}
	if _, err := s.out.Add(delivery.OutboxItem{ID: "OLDPIN", Kind: delivery.OutboxPin, Req: wire.Request{Cmd: "pin", To: group, Pin: "old pin"}}); err != nil {
		t.Fatal(err)
	}
	s.clearAndPin(1, d)
	items, _ := s.out.Items(group)
	if len(items) != 1 || items[0].Kind != delivery.OutboxPin || items[0].Req.Pin == "old pin" {
		t.Fatalf("outbox %+v, want only the new pin", items)
	}
	failed, _ := filepath.Glob(filepath.Join(dir, "outbox", group, delivery.FailedDir, "*.json"))
	if len(failed) != 2 {
		t.Fatalf("set aside %v, want the old answer and the old pin", failed)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].QueuedAnswer != "" {
		t.Fatalf("open orders %+v, want the queued answer mark gone", open)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := s.sendNext(time.Now()); !did {
		t.Fatal("the new pin did not go")
	}
	if s.out.Count(group) != 0 {
		t.Fatal("the new pin stayed queued")
	}
	if _, err := os.Stat(filepath.Join(d, "status-id")); err != nil {
		t.Fatalf("status-id: %v", err)
	}
}

// dispatcherLines names each dispatcher pin sent to the Announcement as "Dispatcher <n>", from
// the number on the pin's first line, so a test reads which session each pin was for.
func dispatcherLines(wa *fakeWA, ann string) []string {
	var out []string
	for _, x := range wa.sent {
		first, _, _ := strings.Cut(strings.TrimPrefix(x, "text "+ann+" "), "\n")
		if _, num, ok := strings.Cut(first, "] dispatcher #"); ok && strings.HasPrefix(x, "text "+ann+" [") {
			out = append(out, "Dispatcher "+num)
		}
	}
	return out
}

// annText is the send the fake records for session n's pin in announcement.
func annText(dir, announcement, workspaceName string, n int) string {
	return "text " + announcement + " " + wsops.AnnouncementPinBody(filepath.Join(dir, "sessions", strconv.Itoa(n)), workspaceName, n)
}

func drainOutbox(t *testing.T, s *server) {
	t.Helper()
	now := time.Now()
	for i := 0; i < 20; i++ {
		if did, _ := s.sendNext(now); !did {
			return
		}
	}
	t.Fatal("the outbox never drained")
}

func TestQueuedAnnouncementPinsNameTheBoundDispatcher(t *testing.T) {
	// Only one live dispatcher may hold the Announcement, so the other one is stopped first,
	// the way a real handover goes.
	bind := func(s *server, ws workspaces.Workspace, n string) daemonapi.Response {
		other := map[string]string{"1": "2", "2": "1"}[n]
		os.Remove(filepath.Join(s.dir, "sessions", n, "stop"))
		os.WriteFile(filepath.Join(s.dir, "sessions", other, "stop"), nil, 0o600)
		got := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": n}})
		if !got.OK {
			t.Fatalf("bind %s: %+v", n, got)
		}
		return got
	}
	t.Run("two sessions queue in turn and the first is bound again", func(t *testing.T) {
		s, wa, _, ws := annPinRig(t)
		s.limit = delivery.NewLimiter(0, 0, 0)
		bind(s, ws, "1")
		bind(s, ws, "2")
		bind(s, ws, "1")
		s.limit = delivery.NewLimiter(60, 60, 60)
		drainOutbox(t, s)
		if got := dispatcherLines(wa, ws.Announcement); len(got) != 1 || got[0] != "Dispatcher 1" {
			t.Fatalf("lines %q, want only Dispatcher 1", got)
		}
	})
	t.Run("a pin for a session no longer bound is dropped", func(t *testing.T) {
		s, wa, _, ws := annPinRig(t)
		bind(s, ws, "1")
		s.limit = delivery.NewLimiter(0, 0, 0)
		bind(s, ws, "2")
		bind(s, ws, "1")
		s.limit = delivery.NewLimiter(60, 60, 60)
		drainOutbox(t, s)
		if got := dispatcherLines(wa, ws.Announcement); len(got) != 1 || got[0] != "Dispatcher 1" {
			t.Fatalf("lines %q, want only the first Dispatcher 1", got)
		}
	})
	t.Run("a dropped pin frees its record so a later bind pins", func(t *testing.T) {
		s, wa, dir, ws := annPinRig(t)
		s.limit = delivery.NewLimiter(0, 0, 0)
		bind(s, ws, "1")
		s.limit = delivery.NewLimiter(60, 60, 60)
		// The first try is refused after the record names session 1.
		wa.sendErr = errors.New("refused")
		s.sendNext(time.Now())
		wa.sendErr = nil
		// Session 2 takes over while that pin waits for its retry.
		workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 2 })
		s.sendNext(time.Now().Add(time.Hour))
		if s.out.Count(ws.Announcement) != 0 {
			t.Fatal("the pin for the unbound session still waits")
		}
		workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 0 })
		if got := bind(s, ws, "1"); got.Parts["pin_status"] != "pinned" {
			t.Fatalf("bind after the drop: %+v, want it pinned", got)
		}
	})
	t.Run("a retried pin after a refusal still sends", func(t *testing.T) {
		s, wa, _, ws := annPinRig(t)
		s.limit = delivery.NewLimiter(0, 0, 0)
		bind(s, ws, "1")
		s.limit = delivery.NewLimiter(60, 60, 60)
		wa.sendErr = errors.New("refused")
		s.sendNext(time.Now())
		wa.sendErr = nil
		if did, _ := s.sendNext(time.Now().Add(time.Hour)); !did {
			t.Fatal("the retry did not run")
		}
		if got := dispatcherLines(wa, ws.Announcement); len(got) != 2 || s.out.Count(ws.Announcement) != 0 {
			t.Fatalf("lines %q, want the refused try then the sent one", got)
		}
	})
}

// A pin that WhatsApp refused never went up, so it stays queued with one more try counted and
// goes up on the next turn. Only a pin whose deadline ran out may be up already.
func TestARefusedQueuedPinIsTriedAgain(t *testing.T) {
	s, wa, g := repoPinServer(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := status(s, map[string]string{"repo": "skills"}); !r.OK || r.Status != "queued" {
		t.Fatalf("status: %+v, want the pin queued", r)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	wa.mu.Lock()
	wa.sendErr = errors.New("refused")
	wa.mu.Unlock()
	now := time.Now()
	s.sendNext(now)
	items, _ := s.out.Items(g)
	if len(items) != 1 || items[0].Tries != 1 {
		t.Fatalf("outbox %+v, want the refused pin kept with one try", items)
	}
	wa.mu.Lock()
	wa.sendErr = nil
	wa.mu.Unlock()
	s.sendNext(now.Add(time.Hour))
	if s.out.Count(g) != 0 || stored(t, s.dir, "id") == "" {
		t.Fatalf("outbox %d, status-id %q, want the pin up on the next turn", s.out.Count(g), stored(t, s.dir, "id"))
	}
}

// A session pin whose deadline ran out may be up already, so it leaves the queue and is never
// sent again.
func TestATimedOutQueuedPinIsNotSentAgain(t *testing.T) {
	s, wa, g := repoPinServer(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	if r := status(s, map[string]string{"repo": "skills"}); !r.OK || r.Status != "queued" {
		t.Fatalf("status: %+v, want the pin queued", r)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	// The deadline ends once the send has started, as when WhatsApp never answers. A deadline
	// on the clock could end during the work before the send, and then nothing went out.
	var end context.CancelFunc
	s.sendCtx = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		end = cancel
		return ctx, cancel
	}
	wa.onSend = func(ctx context.Context) error {
		end()
		return ctx.Err()
	}
	// The work before the send is slow, as a slow disk sync can make it.
	wa.onNewID = func() { time.Sleep(20 * time.Millisecond) }
	s.sendNext(time.Now())
	if s.out.Count(g) != 0 {
		t.Fatal("a pin that may be up still waits and would go twice")
	}
	// WhatsApp answers again, so a second send would go out and show in wa.sent.
	wa.onSend = nil
	wa.mu.Lock()
	before := len(wa.sent)
	wa.mu.Unlock()
	s.sendNext(time.Now().Add(time.Hour))
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if len(wa.sent) != before {
		t.Fatalf("sends went from %d to %d, want no second pin", before, len(wa.sent))
	}
}
