package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types/events"

	"walkie/internal/wsops"
)

// overdueRig is a scheduled rig whose clock is moved by hand. at is the time of the last look,
// counted from the moment the message is due.
type overdueRig struct {
	*scheduledRig
	ticks chan time.Time
	at    time.Duration
}

// newOverdueRig is a daemon that just started, holds one message and has not looked yet.
func newOverdueRig(t *testing.T) *overdueRig {
	t.Helper()
	r := newScheduledRig(t)
	r.fire(t, r.envelope(t, "S1", words("lanjut")))
	o := &overdueRig{scheduledRig: r, ticks: make(chan time.Time)}
	done := make(chan struct{})
	go func() { r.s.runScheduled(nil, r.in, o.ticks); close(done) }()
	t.Cleanup(func() { r.s.closeIntake(); <-done })
	return o
}

// jump makes the daemon look once, at this time.
func (o *overdueRig) jump(t *testing.T, at time.Duration) {
	t.Helper()
	o.at = at
	// The loop takes the second tick only when it is done with the first.
	for range 2 {
		o.ticks <- o.due.Add(at)
	}
	waitIdle(t, o.in)
}

// until makes the daemon look at its normal pace up to this time.
func (o *overdueRig) until(t *testing.T, end time.Duration) {
	t.Helper()
	for o.at < end {
		o.jump(t, min(o.at+scheduledTick, end))
	}
}

// orders fails unless the agent has this many orders now.
func (o *overdueRig) orders(t *testing.T, want int) {
	t.Helper()
	q := readQueue(t, o.dir, 1)
	if len(q) != want {
		t.Fatalf("%v after it was due the agent has %+v, want %d", o.at, q, want)
	}
	if want == 1 && (q[0].ID != "S1" || q[0].Time != o.due.Unix()) {
		t.Fatalf("queue %+v, want S1 at its scheduled time", q)
	}
}

// settle waits for the work a connect started on its own. That work takes one lock, so this run
// ends after it, and nothing writes in the folder while the test cleans it up.
func (o *overdueRig) settle() { wsops.AfterConnect(o.s.wa, o.dir) }

func (o *overdueRig) offline(off bool) {
	o.wa.mu.Lock()
	defer o.wa.mu.Unlock()
	o.wa.offline = off
}

// When WhatsApp's report does not come, the message still goes out. It first waits long enough
// for WhatsApp to say that the user took it back.
func TestScheduledOverdue(t *testing.T) {
	const almost = 2*time.Minute - time.Second
	t.Run("two minutes after its time", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, -10*time.Minute)
		o.until(t, almost)
		o.orders(t, 0)
		o.jump(t, 2*time.Minute)
		o.orders(t, 1)
		o.fire(t, o.posted("S1", "SUCCESS"))
		o.until(t, 10*time.Minute)
		o.orders(t, 1)
	})
	t.Run("two minutes after the connection is back", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, -10*time.Minute)
		o.offline(true)
		o.until(t, 10*time.Minute)
		o.orders(t, 0)
		o.offline(false)
		// The second look of the last jump may already see the connection, so the wait starts
		// at that look or at the next one.
		o.until(t, 10*time.Minute+almost)
		o.orders(t, 0)
		o.until(t, 12*time.Minute+scheduledTick)
		o.orders(t, 1)
	})
	t.Run("two minutes after the machine woke up", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, -10*time.Minute)
		o.jump(t, 3*time.Hour)
		o.until(t, 3*time.Hour+almost)
		o.orders(t, 0)
		o.until(t, 3*time.Hour+2*time.Minute)
		o.orders(t, 1)
	})
	t.Run("a connection that died in the sleep does not count", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, -10*time.Minute)
		o.jump(t, 3*time.Hour)
		o.fire(t, &events.KeepAliveTimeout{ErrorCount: 1})
		o.until(t, 3*time.Hour+10*time.Minute)
		o.orders(t, 0)
		o.fire(t, &events.Connected{})
		o.fire(t, o.unschedule("S1"))
		o.until(t, 4*time.Hour)
		o.orders(t, 0)
		o.settle()
	})
	for name, back := range map[string]interface{}{
		"a connection that answers again counts": &events.KeepAliveRestored{},
		"a new connection counts":                &events.Connected{},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOverdueRig(t)
			o.jump(t, -10*time.Minute)
			o.fire(t, &events.KeepAliveTimeout{ErrorCount: 1})
			o.until(t, 10*time.Minute)
			o.orders(t, 0)
			o.fire(t, back)
			o.until(t, 13*time.Minute)
			o.orders(t, 1)
			o.settle()
		})
	}
	// The client still says it is logged in after the connection drops.
	t.Run("a connection that dropped does not count", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, -10*time.Minute)
		o.fire(t, &events.KeepAliveTimeout{ErrorCount: 1})
		o.fire(t, &events.Disconnected{})
		// A ping that was on its way when the connection dropped can look answered.
		o.fire(t, &events.KeepAliveRestored{})
		o.until(t, 10*time.Minute)
		o.orders(t, 0)
		o.fire(t, &events.Connected{})
		o.until(t, 13*time.Minute)
		o.orders(t, 1)
		o.settle()
	})
	t.Run("a short drop between two looks starts the wait again", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, -10*time.Minute)
		o.until(t, time.Minute+scheduledTick)
		o.fire(t, &events.Disconnected{})
		o.fire(t, &events.Connected{})
		o.until(t, 3*time.Minute)
		o.orders(t, 0)
		o.until(t, 4*time.Minute)
		o.orders(t, 1)
		o.settle()
	})
	t.Run("a daemon that was off", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, time.Hour)
		o.until(t, time.Hour+almost)
		o.orders(t, 0)
		o.until(t, time.Hour+2*time.Minute)
		o.orders(t, 1)
	})
	t.Run("taken back while the daemon was off", func(t *testing.T) {
		o := newOverdueRig(t)
		o.jump(t, time.Hour)
		o.until(t, time.Hour+time.Minute)
		o.fire(t, o.unschedule("S1"))
		o.until(t, 2*time.Hour)
		o.orders(t, 0)
	})
	t.Run("a damaged file next to it", func(t *testing.T) {
		o := newOverdueRig(t)
		if err := os.WriteFile(filepath.Join(o.dir, "scheduled", "cut.json"), []byte(`{"id":`), 0o600); err != nil {
			t.Fatal(err)
		}
		o.jump(t, -time.Minute)
		o.until(t, 2*time.Minute)
		o.orders(t, 1)
	})
}
