package app

import (
	"fmt"
	"os"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types/events"
	"walkie/internal/platform"
)

// linkRefusal is the stop of a daemon run whose link WhatsApp refused. After StreamReplaced,
// TemporaryBan or ClientOutdated the library does not connect again, so a daemon that stayed
// up would fail every send and tell nobody. One handler serves one run, so a second refusal
// in the same run finds the stop already done.
type linkRefusal struct{ once sync.Once }

// stopFor gives the stop for an event that refuses the link, to run on the inbound worker.
func (r *linkRefusal) stopFor(s *server, e interface{}) func() {
	why, banFor := refusalOf(e)
	return func() { r.once.Do(func() { stopRefused(s, why, banFor, time.Now()) }) }
}

// refusalOf is the reason an event leaves in the off mark, and for a ban how long it lasts.
func refusalOf(e interface{}) (platform.OffReason, time.Duration) {
	switch v := e.(type) {
	case *events.TemporaryBan:
		// WhatsApp may leave the end out, and then Expire is zero.
		return platform.OffBanned, v.Expire
	case *events.ClientOutdated:
		return platform.OffOutdated, 0
	}
	// StreamReplaced, the one other event the handler sends here.
	return platform.OffReplaced, 0
}

// stopRefused turns the daemon off the way walkie daemon off does: the mark first, so no
// watcher or send starts it again, then one push with the reason and the next step, then exit
// 0, so the login agent does not start it again either.
func stopRefused(s *server, why platform.OffReason, banFor time.Duration, now time.Time) {
	st := platform.OffState{Reason: why, Stopped: now}
	if banFor > 0 {
		st.Until = now.Add(banFor)
	}
	line := st.Line(now)
	if err := platform.WriteOffMark(s.dir, st); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: the daemon stops, but", err)
		line += "; the off mark could not be written, so the next walkie command may start the daemon again"
	}
	fmt.Fprintln(os.Stderr, "walkie:", line)
	s.notify(line)
	s.exit(0)
}
