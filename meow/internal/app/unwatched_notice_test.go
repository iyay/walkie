package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/watching"
	"walkie/internal/wire"

	"walkie/internal/delivery"
	"walkie/internal/peers"
	"walkie/internal/statedir"
)

// unwatchedRig is a daemon with session 1 in its own group and no watcher. The clock and the
// two-minute timer are held by the test: a timer only runs when the test fires it.
type unwatchedRig struct {
	t      *testing.T
	s      *server
	wa     *fakeWA
	dir    string
	group  string
	sock   string
	mu     sync.Mutex
	clock  time.Time
	delays []time.Duration
	due    []func()
}

func newUnwatchedRig(t *testing.T) *unwatchedRig {
	t.Helper()
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.wake = func(int) {}
	r := &unwatchedRig{t: t, s: s, wa: wa, dir: dir, group: g, clock: time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)}
	r.sock = serveTest(t, s, dir)
	s.unwatchedTimer = func(d time.Duration, f func()) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.delays = append(r.delays, d)
		r.due = append(r.due, f)
	}
	oldNow := platform.LeaseNow
	platform.LeaseNow = r.now
	t.Cleanup(func() { platform.LeaseNow = oldNow })
	return r
}

func (r *unwatchedRig) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clock
}

func (r *unwatchedRig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = r.clock.Add(d)
}

// fire runs every check that is waiting, the way the timers would after two minutes.
func (r *unwatchedRig) fire() {
	r.mu.Lock()
	due := r.due
	r.due = nil
	r.mu.Unlock()
	for _, f := range due {
		f()
	}
}

func (r *unwatchedRig) order(id string) {
	r.t.Helper()
	r.s.onMessage(wire.InMsg{Chat: r.group, ID: id, Text: "do " + id})
}

func (r *unwatchedRig) notices() int { return sentTo(r.wa, r.group, unwatchedNoticeText) }

func (r *unwatchedRig) wantNotices(want int) {
	r.t.Helper()
	if got := r.notices(); got != want {
		r.t.Fatalf("sent %q, want %d notices", r.wa.sent, want)
	}
}

// takeAndAck is a watcher that waits, takes what is queued and acks it, then ends.
func (r *unwatchedRig) takeAndAck() {
	r.t.Helper()
	c, rd := waitConn(r.t, r.sock, "wait", 1)
	if got := nextLine(r.t, c, rd); !got.OK || len(got.Items) == 0 {
		r.t.Fatalf("wait %+v", got)
	}
	json.NewEncoder(c).Encode(wire.Request{Cmd: "ack"})
	if got := nextLine(r.t, c, rd); !got.OK {
		r.t.Fatalf("ack %+v", got)
	}
	c.Close()
	r.waitClosed()
}

// waitClosed blocks until the daemon holds no wait for session 1.
func (r *unwatchedRig) waitClosed() {
	r.t.Helper()
	waitWithin(r.t, 3*time.Second, "the daemon wait to close", func() bool {
		r.s.q.Mu.Lock()
		defer r.s.q.Mu.Unlock()
		return !r.s.q.Waiting[1]
	})
}

func (r *unwatchedRig) wantQueue(ids string) {
	r.t.Helper()
	if got := queueIDs(r.t, r.dir, 1); got != ids {
		r.t.Fatalf("queue holds %q, want %q", got, ids)
	}
}

func TestOrderToAnUnreadSessionGetsOneNoticeAfterTwoMinutes(t *testing.T) {
	photo := func(context.Context) ([]byte, error) { return []byte("jpg"), nil }
	for name, send := range map[string]func(r *unwatchedRig){
		"text order": func(r *unwatchedRig) { r.order("X1") },
		"media order": func(r *unwatchedRig) {
			r.s.onMessage(wire.InMsg{Chat: r.group, ID: "X1", Text: "look", Attachment: &wire.Attachment{Kind: "document", Name: "plan.txt", MIME: "text/plain"}, Media: photo})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnwatchedRig(t)
			send(r)
			if len(r.delays) != 1 || r.delays[0] != 2*time.Minute {
				t.Fatalf("timers %v, want one of two minutes", r.delays)
			}
			r.wantNotices(0)
			r.advance(2 * time.Minute)
			r.fire()
			r.wantNotices(1)
			r.wantQueue("X1")
		})
	}
}

func TestSecondOrderInTheSameGapGetsNoNotice(t *testing.T) {
	r := newUnwatchedRig(t)
	r.order("X1")
	r.advance(time.Minute)
	r.order("X2")
	r.advance(2 * time.Minute)
	r.fire()
	r.wantNotices(1)
	// A third order after the notice is still the same gap.
	r.order("X3")
	r.advance(2 * time.Minute)
	r.fire()
	r.wantNotices(1)
	r.wantQueue("X1,X2,X3")
}

func TestOrderAfterANewWaitOpenedAndClosedGetsANoticeAgain(t *testing.T) {
	r := newUnwatchedRig(t)
	r.order("X1")
	r.advance(2 * time.Minute)
	r.fire()
	r.wantNotices(1)
	r.advance(time.Minute)
	r.takeAndAck()
	r.advance(time.Minute)
	r.order("X2")
	r.advance(2 * time.Minute)
	r.fire()
	r.wantNotices(2)
	r.wantQueue("X2")
}

func TestNoNoticeWhenAWaitOpenedWithinTheTwoMinutes(t *testing.T) {
	r := newUnwatchedRig(t)
	r.order("X1")
	r.advance(30 * time.Second)
	// A watcher restarts after a batch: it takes the order, then lets go without an ack.
	c, rd := waitConn(t, r.sock, "wait", 1)
	if got := nextLine(t, c, rd); !got.OK || len(got.Items) != 1 {
		t.Fatalf("wait %+v", got)
	}
	c.Close()
	r.waitClosed()
	r.advance(90 * time.Second)
	r.fire()
	r.wantNotices(0)
	r.wantQueue("X1")
}

func TestNoNoticeWhileAWaitIsOpen(t *testing.T) {
	r := newUnwatchedRig(t)
	// A wait opened before the order and has not taken it yet, so only the open wait can
	// explain no notice.
	r.s.q.Mu.Lock()
	r.s.q.Waiting[1] = true
	r.s.q.Mu.Unlock()
	r.advance(time.Minute)
	r.order("X1")
	r.advance(2 * time.Minute)
	r.fire()
	r.wantNotices(0)
	r.wantQueue("X1")
}

func TestNoNoticeWhileTheWatchLeaseIsLive(t *testing.T) {
	r := newUnwatchedRig(t)
	if err := watching.WriteLease(&clienv.Env{Dir: r.dir}, 1); err != nil {
		t.Fatal(err)
	}
	r.order("X1")
	r.advance(25 * time.Second)
	r.fire()
	r.wantNotices(0)
	r.wantQueue("X1")
}

func TestNoticeComesWhenTheWatchLeaseHasGoneStale(t *testing.T) {
	r := newUnwatchedRig(t)
	if err := watching.WriteLease(&clienv.Env{Dir: r.dir}, 1); err != nil {
		t.Fatal(err)
	}
	r.order("X1")
	r.advance(2 * time.Minute)
	r.fire()
	r.wantNotices(1)
	r.wantQueue("X1")
}

func TestNoNoticeForAnOrderTakenBeforeTheCheck(t *testing.T) {
	r := newUnwatchedRig(t)
	r.order("X1")
	r.advance(30 * time.Second)
	r.takeAndAck()
	r.advance(2 * time.Minute)
	r.fire()
	r.wantNotices(0)
	r.wantQueue("")
}

func TestNoNoticeForAPausedSession(t *testing.T) {
	t.Run("paused before the order", func(t *testing.T) {
		r := newUnwatchedRig(t)
		setPauseMark(t, r.dir, 1, "stop")
		r.order("X1")
		r.advance(2 * time.Minute)
		r.fire()
		r.wantNotices(0)
		if got := sentTo(r.wa, r.group, pauseNoticeText); got != 1 {
			t.Fatalf("sent %q, want only the pause notice", r.wa.sent)
		}
	})
	t.Run("paused inside the two minutes", func(t *testing.T) {
		r := newUnwatchedRig(t)
		r.order("X1")
		setPauseMark(t, r.dir, 1, "idle")
		r.advance(2 * time.Minute)
		r.fire()
		r.wantNotices(0)
		r.wantQueue("X1")
	})
}

func TestNoNoticeForReactionStatusQuestionPeerItemOrRelayedOrder(t *testing.T) {
	cases := map[string]func(r *unwatchedRig){
		"status question": func(r *unwatchedRig) { r.s.onMessage(wire.InMsg{Chat: r.group, ID: "X1", Text: "?"}) },
		"reaction": func(r *unwatchedRig) {
			r.s.onReaction(wire.InMsg{Chat: r.group, ID: "X1", Text: "👍", Target: "SENT1"})
		},
		"forwarded text": func(r *unwatchedRig) {
			r.s.onMessage(wire.InMsg{Chat: r.group, ID: "X1", Text: "see this", Forwarded: true})
		},
		"peer item": func(r *unwatchedRig) {
			if err := r.s.q.AppendPeer(r.s.dir, delivery.Routed{N: 1, Kind: peers.KindPeer, ID: "P1", Time: time.Now().Unix(), Text: "from a peer"}); err != nil {
				r.t.Fatal(err)
			}
		},
		"relayed order": func(r *unwatchedRig) {
			if err := r.s.q.AppendPeer(r.s.dir, delivery.Routed{N: 1, Kind: wire.KindOrderVia, ID: "P1", Time: time.Now().Unix(), Text: "relayed"}); err != nil {
				r.t.Fatal(err)
			}
		},
	}
	for name, send := range cases {
		t.Run(name, func(t *testing.T) {
			r := newUnwatchedRig(t)
			send(r)
			r.advance(2 * time.Minute)
			r.fire()
			r.wantNotices(0)
			if len(readQueue(t, r.dir, 1)) != 1 {
				t.Fatalf("queue holds %d items, want the item kept", len(readQueue(t, r.dir, 1)))
			}
		})
	}
}

// A watcher that printed an order leaves a delivery record and then lets go of its wait. The
// agent holds the words by then, so a notice would be wrong. Each record state, in the open
// folder and in done/, must keep the notice away; an order with no record still gets it.
func TestNoNoticeForAnOrderWithADeliveryRecord(t *testing.T) {
	states := []delivery.Admission{delivery.AdmissionQueued, delivery.AdmissionInflight, delivery.AdmissionUncertain, delivery.AdmissionHeld, delivery.AdmissionRefused, delivery.AdmissionConfirmed}
	for _, state := range states {
		t.Run("open folder "+string(state), func(t *testing.T) {
			r := newUnwatchedRig(t)
			r.order("X1")
			rec := delivery.Record{Session: 1, Source: "X1", Group: r.group, State: state, Text: "do X1", At: platform.LeaseNow()}
			if state == delivery.AdmissionConfirmed {
				// save would move a confirmed record to done/; this case is the open folder.
				putRecord(t, delivery.NewStore(r.dir), rec, false, platform.LeaseNow())
			} else if err := delivery.NewStore(r.dir).Save(rec); err != nil {
				t.Fatal(err)
			}
			r.advance(2 * time.Minute)
			r.fire()
			r.wantNotices(0)
			r.wantQueue("X1")
		})
	}
	t.Run("done folder confirmed", func(t *testing.T) {
		r := newUnwatchedRig(t)
		r.order("X1")
		rec := delivery.Record{Session: 1, Source: "X1", Group: r.group, State: delivery.AdmissionConfirmed, Text: "do X1", At: platform.LeaseNow()}
		if err := delivery.NewStore(r.dir).Save(rec); err != nil {
			t.Fatal(err)
		}
		if !statedir.FileExists(delivery.NewStore(r.dir).DonePath(1, "X1")) {
			t.Fatal("record is not in done/")
		}
		r.advance(2 * time.Minute)
		r.fire()
		r.wantNotices(0)
		r.wantQueue("X1")
	})
	t.Run("record for another order does not hide this one", func(t *testing.T) {
		r := newUnwatchedRig(t)
		r.order("X1")
		rec := delivery.Record{Session: 1, Source: "X2", Group: r.group, State: delivery.AdmissionUncertain, Text: "do X2", At: platform.LeaseNow()}
		if err := delivery.NewStore(r.dir).Save(rec); err != nil {
			t.Fatal(err)
		}
		r.advance(2 * time.Minute)
		r.fire()
		r.wantNotices(1)
	})
}

// putRecord writes a record file by hand, in the open folder or in done/, with the given
// updated time (zero leaves the field out) and file mtime.
func putRecord(t *testing.T, s *delivery.Store, rec delivery.Record, inDone bool, mtime time.Time) string {
	t.Helper()
	path := s.Path(rec.Session, rec.Source)
	if inDone {
		path = s.DonePath(rec.Session, rec.Source)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}
