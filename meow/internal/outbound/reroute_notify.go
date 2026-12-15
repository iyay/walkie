package outbound

import (
	"context"
	"fmt"
	"os"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// RerouteAdapter hands a Codex session's replies over the usual way while its thread is
// alive. When the thread stopped and another Codex session is alive, it keeps the reply back,
// asks the user in that live session which one should take it, and reports the reply as held.
// With no live session anywhere, it queues to the stopped thread once, so the reply is read
// when that thread opens again.
type RerouteAdapter struct {
	C     *clienv.Env
	N     int
	Inner harnesskit.Adapter
}

func (a RerouteAdapter) Admit(ctx context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error) {
	return a.AdmitCarrying(ctx, item, rec, nil)
}

// CarriesQuiet says what the adapter inside says: this one only picks where a reply goes.
func (a RerouteAdapter) CarriesQuiet() bool {
	inner, ok := a.Inner.(harnesskit.QuietCarrier)
	return ok && inner.CarriesQuiet()
}

// AdmitCarrying is Admit with lines for the adapter inside. Only a reply that goes to that
// adapter takes them; a reply held for another session goes on its own.
func (a RerouteAdapter) AdmitCarrying(ctx context.Context, item delivery.Routed, rec delivery.Record, lines []string) (delivery.Admission, error) {
	rs := delivery.NewRerouteStore(a.C.Dir)
	// A reply already held never goes back to the stopped thread, even after a restart.
	if it, err := rs.Load(item.ID); err == nil {
		if it.State == delivery.RerouteDone {
			return delivery.AdmissionConfirmed, nil
		}
		switch it.State {
		case delivery.RerouteAttempting, delivery.RerouteUncertain:
			// A handoff may have landed in another session: only a person can settle it.
			return delivery.AdmissionUncertain, fmt.Errorf("it may already be with another session; settle it with walkie replies %d accepted|retry %s", a.N, it.Source)
		case delivery.RerouteHeld:
			if err := rerouteKeepAsking(a.C, rs, it); err != nil {
				return delivery.AdmissionHeld, err
			}
		}
		return delivery.AdmissionHeld, nil
	} else if !os.IsNotExist(err) {
		return delivery.AdmissionHeld, fmt.Errorf("the held reply cannot be read: %w", err)
	}
	origin, bound := harnessrt.CodexBindingFor(a.C, a.N)
	if !bound {
		// A session from before homes were recorded cannot be checked, and nothing proves its
		// thread stopped, so its replies go to it the way they always did.
		return a.inner(ctx, item, rec, lines)
	}
	// A reply recorded before a takeover still names the old thread. The queue call runs in the
	// session's home now, so it must name the thread of that same binding.
	rec.HarnessID = origin.Thread
	alive, err := RerouteAlive(origin.Home, origin.Thread)
	if err == nil && alive {
		return a.inner(ctx, item, rec, lines)
	}
	if err != nil {
		Warnf(a.C, "cannot check session #%d's Codex thread: %v\n", a.N, err)
	}
	candidates := liveCodexSessions(a.C, a.N)
	if len(candidates) == 0 {
		// Nowhere else to go: queue it for when the thread opens again, once, the plain way.
		return a.inner(ctx, item, rec, lines)
	}
	label := strings.TrimSpace(statedir.SessionFile(a.C.SessionDir(a.N), "label"))
	// The watcher may have changed the text, like a voice note's transcript. Keep that text.
	held := item
	if rec.Text != "" {
		held.Text = rec.Text
	}
	it, err := rs.Hold(held, delivery.RerouteOrigin{Session: a.N, Thread: origin.Thread, Home: origin.Home, Label: label})
	if err != nil {
		// Not kept back, so nothing changed: the reply stays queued and the error is reported.
		return delivery.AdmissionQueued, fmt.Errorf("cannot hold the reply for another session: %w", err)
	}
	if _, _, err := RerouteOfferTo(a.C, rs, it, candidates); err != nil {
		return delivery.AdmissionHeld, err
	}
	return delivery.AdmissionHeld, nil
}

// inner hands the reply to the adapter inside, with the lines when that adapter takes them.
func (a RerouteAdapter) inner(ctx context.Context, item delivery.Routed, rec delivery.Record, lines []string) (delivery.Admission, error) {
	if c, ok := a.Inner.(harnesskit.QuietCarrier); ok {
		return c.AdmitCarrying(ctx, item, rec, lines)
	}
	return a.Inner.Admit(ctx, item, rec)
}
