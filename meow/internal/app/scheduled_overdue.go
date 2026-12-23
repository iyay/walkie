package app

import (
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"

	"walkie/internal/delivery"
)

const (
	// scheduledTick is how often the daemon looks for a message that is late.
	scheduledTick = 30 * time.Second
	// scheduledGrace is how long WhatsApp gets to say that a message was posted or taken back,
	// before the daemon goes on without its word.
	scheduledGrace = 2 * time.Minute
	// scheduledSleep is a gap between two looks that means the machine slept.
	scheduledSleep = time.Minute
)

// linkWatch is what WhatsApp's events say about the connection. The client itself still says it
// is logged in after the connection drops.
type linkWatch struct {
	// down is set from a drop until the next connect.
	down atomic.Bool
	// silent is set while WhatsApp answers no ping. After a sleep a dead connection can look
	// open for minutes.
	silent atomic.Bool
	// again is set by each connect, until the next look.
	again atomic.Bool
}

func (l *linkWatch) observe(e interface{}) {
	switch e.(type) {
	case *events.Disconnected:
		l.down.Store(true)
	case *events.KeepAliveTimeout:
		l.silent.Store(true)
	case *events.KeepAliveRestored:
		l.silent.Store(false)
	case *events.Connected:
		l.down.Store(false)
		l.silent.Store(false)
		l.again.Store(true)
	}
}

// runScheduled hands on the scheduled messages WhatsApp said nothing about, for as long as the
// daemon runs. The machine may have been off at that time, and then no report came. The user
// may also have taken the message back meanwhile, so WhatsApp first gets the time to say so.
func (s *server) runScheduled(cli *whatsmeow.Client, in *inbound, ticks <-chan time.Time) {
	// since is when WhatsApp came in reach, and zero while it is not.
	var last, since time.Time
	for {
		select {
		case <-s.quit:
			return
		case tick := <-ticks:
			// Round(0) keeps only the wall clock. Go's other clock can stand still in a sleep.
			now := tick.Round(0)
			slept := now.Sub(last) > scheduledSleep
			last = now
			again := s.link.again.Swap(false)
			if !s.wa.Connected() || s.link.down.Load() || s.link.silent.Load() {
				since = time.Time{}
				continue
			}
			if slept || again || since.IsZero() {
				since = now
			}
			if now.Sub(since) >= scheduledGrace {
				s.releaseOverdue(cli, in, now)
			}
		}
	}
}

// releaseOverdue hands on each message that should have been posted by now. The release runs
// with the other events of its chat and looks again there, so a report or a take back that came
// first wins.
func (s *server) releaseOverdue(cli *whatsmeow.Client, in *inbound, now time.Time) {
	for _, late := range delivery.HeldScheduled(s.dir, now) {
		if now.Sub(time.Unix(late.Due, 0)) < scheduledGrace {
			continue
		}
		in.putChat(late.Chat, true, func() {
			if held, ok := s.heldScheduled(late.Chat, sameID(late.ID)); ok {
				s.releaseScheduled(cli, held)
			}
		})
	}
}
