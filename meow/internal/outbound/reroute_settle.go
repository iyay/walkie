package outbound

import (
	"fmt"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
)

// RerouteRun and RerouteAlive are the two outside facts a handoff needs: the queue call in a
// chosen Codex home, and whether a thread's writer is alive. Tests replace them.
var (
	RerouteRun   = harnessrt.RunInCodexHome
	RerouteAlive = harnessrt.ThreadWriterAlive
)

// RerouteMarkOrigin keeps the origin's delivery record in step with the reroute record, so
// walkie replies and the watcher read the same outcome. A reply with no delivery record has
// nothing to keep in step.
func RerouteMarkOrigin(c *clienv.Env, it delivery.RerouteItem, state delivery.Admission, why string) {
	store := delivery.NewStore(c.Dir)
	if _, err := store.Load(it.Origin.Session, it.Source); err != nil {
		return
	}
	if err := store.Mark(it.Origin.Session, it.Source, state, why); err != nil {
		Warnf(c, "walkie: the origin's record of %s was not updated: %v\n", it.ID, err)
	}
}

// RerouteUncertain records that nobody can say whether the reply landed. It is never retried
// on its own: a person settles it with walkie replies.
func RerouteUncertain(c *clienv.Env, finish func(delivery.RerouteState, string) error, it delivery.RerouteItem, why string) int {
	if err := finish(delivery.RerouteUncertain, "uncertain: "+why); err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: cannot record the result: %v\n", err)
	}
	RerouteMarkOrigin(c, it, delivery.AdmissionUncertain, "rerouted, outcome unclear: "+why)
	fmt.Fprintf(c.Err, "walkie reroute: %s may or may not have been handed over (%s); settle it with walkie replies %d accepted|retry %s\n", it.ID, why, it.Origin.Session, it.Source)
	return 1
}

// RerouteList prints every held reply and where it stands.
func RerouteList(c *clienv.Env) int {
	items, err := delivery.NewRerouteStore(c.Dir).List()
	for _, it := range items {
		offers := it.ActiveOffers()
		offer := "-"
		if len(offers) > 0 {
			offer = offers[len(offers)-1].ID
		}
		fmt.Fprintf(c.Out, "%s · %s · from session #%d · offer %s · %s\n", it.ID, it.State, it.Origin.Session, offer, OneLine(it.Payload.Text))
	}
	if err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: %v\n", err)
		return 1
	}
	if len(items) == 0 {
		fmt.Fprintln(c.Out, "no held replies")
	}
	return 0
}

// rerouteRecover settles a reroute attempt nobody could confirm. It answers true when the
// source has a reroute record, so walkie replies does not also touch the origin's queue:
// a retry goes back to the user's choice, never to the session that stopped.
func rerouteRecover(c *clienv.Env, n int, source, action string) (bool, int) {
	rs := delivery.NewRerouteStore(c.Dir)
	if it, err := rs.Load(source); err != nil || it.Origin.Session != n {
		return false, 0
	}
	// The same claim a handoff holds, so a settle never races a handoff still waiting on Codex.
	release, err := delivery.NewStore(c.Dir).Claim(n, source)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie replies: %s is being handed over elsewhere; try again when it is done\n", source)
		return true, 1
	}
	defer release()
	it, err := rs.Load(source)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
		return true, 1
	}
	if it.State == delivery.RerouteHeld {
		// A watcher cut off while holding it can leave the delivery record unclear; the reply
		// is still held, so the record says so again and nothing is sent anywhere.
		if err := delivery.NewStore(c.Dir).Mark(n, source, delivery.AdmissionHeld, "still held for another session"); err != nil {
			fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
			return true, 1
		}
		fmt.Fprintf(c.Out, "session #%d: %s is held for another session; see walkie reroute list\n", n, source)
		return true, 0
	}
	if it.State != delivery.RerouteAttempting && it.State != delivery.RerouteUncertain {
		fmt.Fprintf(c.Err, "walkie replies: %s is %s, nothing to settle\n", source, it.State)
		return true, 1
	}
	next := it
	next.Attempts = append([]delivery.RerouteAttempt(nil), it.Attempts...)
	last := &next.Attempts[len(next.Attempts)-1]
	switch action {
	case "accepted":
		next.State = delivery.RerouteDone
		last.Outcome = "confirmed by hand"
		next.Payload = delivery.Routed{N: it.Payload.N, Kind: it.Payload.Kind, ID: it.Payload.ID, Time: it.Payload.Time}
	case "retry":
		next.State = delivery.RerouteHeld
		last.Outcome = "retry allowed by hand: " + last.Outcome
	default:
		return false, 0
	}
	if err := rs.Save(next); err != nil {
		fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
		return true, 1
	}
	if action == "accepted" {
		RerouteMarkOrigin(c, next, delivery.AdmissionConfirmed, fmt.Sprintf("rerouted to session #%d, accepted by hand", last.Target.Session))
		fmt.Fprintf(c.Out, "session #%d: %s accepted at session #%d\n", n, source, last.Target.Session)
	} else {
		RerouteMarkOrigin(c, next, delivery.AdmissionHeld, "held again after a retry by hand")
		fmt.Fprintf(c.Out, "session #%d: %s can be moved again; it may already be with session #%d, so a new handoff may deliver a duplicate\n", n, source, last.Target.Session)
	}
	return true, 0
}

// Warnf reports a problem that does not stop the work, when this run has somewhere to say it.
func Warnf(c *clienv.Env, format string, args ...any) {
	if c.Err != nil {
		fmt.Fprintf(c.Err, format, args...)
	}
}
