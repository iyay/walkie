package outbound

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// Reroute hands one held reply to the live session the user chose:
//
//	walkie reroute <item-id> --offer <offer-id> --to <n>
//	walkie reroute list
//
// It checks the exact offer, claims the item, checks the target is still the same live
// thread, records the attempt, queues it, checks again, and only then consumes the reply. A
// result it cannot be sure of stays uncertain for `walkie replies` to settle; it never retries
// on its own.
func Reroute(c *clienv.Env, args []string) int {
	if len(args) == 1 && args[0] == "list" {
		return RerouteList(c)
	}
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie reroute <item-id> --offer <offer-id> --to <n> | walkie reroute list\n")
		return 2
	}
	if len(args) != 5 {
		return usage()
	}
	id, flags := args[0], args[1:]
	var offerID, to string
	for i := 0; i < len(flags); i += 2 {
		switch {
		case flags[i] == "--offer" && offerID == "":
			offerID = flags[i+1]
		case flags[i] == "--to" && to == "":
			to = flags[i+1]
		default:
			return usage()
		}
	}
	n, ok := statedir.ParseSession(to)
	if offerID == "" || !ok || delivery.CheckSourceID(id) != nil {
		return usage()
	}
	rs := delivery.NewRerouteStore(c.Dir)
	it, err := rs.Load(id)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: %v\n", err)
		return 1
	}
	// One attempt at a time: the claim is the same one the watcher takes for this reply.
	release, err := delivery.NewStore(c.Dir).Claim(it.Origin.Session, it.Source)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: %s is being handed over elsewhere\n", id)
		return 1
	}
	defer release()
	// Read it again under the claim: another reply may have finished it meanwhile.
	if it, err = rs.Load(id); err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: %v\n", err)
		return 1
	}
	switch it.State {
	case delivery.RerouteDone:
		last := it.Attempts[len(it.Attempts)-1]
		fmt.Fprintf(c.Out, "%s was already handed to session #%d; nothing was sent again\n", id, last.Target.Session)
		return 0
	case delivery.RerouteAttempting, delivery.RerouteUncertain:
		fmt.Fprintf(c.Err, "walkie reroute: %s may already be with a session; settle it with walkie replies %d accepted|retry %s\n", id, it.Origin.Session, it.Source)
		return 1
	}
	offer, ok := it.FindOffer(offerID)
	if !ok || offer.Superseded {
		// A late reply to an older offer never picks from the newer list; it is pointed at
		// the offer that counts now, or asked about again when there is none.
		if active := it.ActiveOffers(); len(active) > 0 {
			fmt.Fprintf(c.Err, "walkie reroute: offer %s is not the current offer for %s; the current one is %s, ask the user which session\n", offerID, id, active[len(active)-1].ID)
			return 1
		}
		return rerouteAskAgain(c, rs, it, fmt.Sprintf("offer %s is not the current offer", offerID))
	}
	var target delivery.RerouteCandidate
	found := false
	for _, cand := range offer.Candidates {
		if cand.Session == n {
			target, found = cand, true
		}
	}
	if !found {
		return rerouteAskAgain(c, rs, it, fmt.Sprintf("session #%d was not offered", n))
	}
	if why := rerouteTargetProblem(c, target); why != "" {
		return rerouteAskAgain(c, rs, it, why)
	}
	return rerouteHandoff(c, rs, it, offer, target)
}

// rerouteAskAgain refuses a choice and asks again with the sessions alive now, so the reply
// is never left with no offer anyone can use. The caller holds the item's claim.
func rerouteAskAgain(c *clienv.Env, rs *delivery.RerouteStore, it delivery.RerouteItem, why string) int {
	offer, to, err := rerouteOfferAgain(c, rs, it)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: %s; %s stays held: %v\n", why, it.ID, err)
		return 1
	}
	fmt.Fprintf(c.Err, "walkie reroute: %s; %s stays held, asked again in session #%d with offer %s\n", why, it.ID, to, offer.ID)
	return 1
}

// rerouteTargetProblem says why a chosen session can no longer take the reply, or "" when it
// still is the same live thread in the same home the offer named.
func rerouteTargetProblem(c *clienv.Env, target delivery.RerouteCandidate) string {
	b, ok := harnessrt.CodexBindingFor(c, target.Session)
	if !ok || b.Thread != target.Thread || b.Home != target.Home {
		return fmt.Sprintf("session #%d is no longer the session that was offered", target.Session)
	}
	alive, err := RerouteAlive(target.Home, target.Thread)
	if err != nil {
		return fmt.Sprintf("session #%d cannot be checked: %v", target.Session, err)
	}
	if !alive {
		return fmt.Sprintf("session #%d has stopped", target.Session)
	}
	return ""
}

// rerouteHandoff records the attempt, queues the reply once and records what happened. The
// caller holds the item's claim for the whole call.
func rerouteHandoff(c *clienv.Env, rs *delivery.RerouteStore, it delivery.RerouteItem, offer delivery.RerouteOffer, target delivery.RerouteCandidate) int {
	attemptID, err := delivery.NewOfferID()
	if err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: %v\n", err)
		return 1
	}
	attempt := delivery.RerouteAttempt{ID: "a" + strings.TrimPrefix(attemptID, "o"), Offer: offer.ID, Target: target, Started: time.Now().UTC()}
	// The attempt and its destination are on disk before the call, so a crash in the middle
	// leaves an attempt a person can see, never a silent loss.
	pending := it
	pending.State = delivery.RerouteAttempting
	pending.Attempts = append(append([]delivery.RerouteAttempt(nil), it.Attempts...), attempt)
	if err := rs.Save(pending); err != nil {
		fmt.Fprintf(c.Err, "walkie reroute: cannot record the attempt: %v\n", err)
		return 1
	}
	message := fmt.Sprintf("WhatsApp, walkie session #%d, moved to this session:\n%s", it.Origin.Session, harnesskit.ReplyLine(it.Payload, delivery.Record{Source: it.Source, Text: it.Payload.Text}))
	ctx, cancel := context.WithTimeout(context.Background(), harnessrt.HarnessTimeout)
	defer cancel()
	out, runErr := RerouteRun(ctx, target.Home, "codex", "queue", "--thread", target.Thread, "--message="+message)

	finish := func(state delivery.RerouteState, outcome string) error {
		next := pending
		next.State = state
		next.Attempts = append([]delivery.RerouteAttempt(nil), pending.Attempts...)
		next.Attempts[len(next.Attempts)-1].Outcome = outcome
		if state == delivery.RerouteDone {
			// Only this item's words are dropped; the record stays to answer a repeated reply.
			next.Payload = delivery.Routed{N: it.Payload.N, Kind: it.Payload.Kind, ID: it.Payload.ID, Time: it.Payload.Time}
		}
		return rs.Save(next)
	}
	switch {
	case harnessrt.RefusalLine(out) != "":
		// Codex said it did not take it, so nothing was handed over: it may be chosen again.
		if err := finish(delivery.RerouteHeld, "refused: "+harnessrt.RefusalLine(out)); err != nil {
			fmt.Fprintf(c.Err, "walkie reroute: cannot record the refusal: %v\n", err)
		}
		fmt.Fprintf(c.Err, "walkie reroute: session #%d refused it: %s\n", target.Session, harnessrt.RefusalLine(out))
		return 1
	case runErr != nil && errors.Is(runErr, harnessrt.ErrNotStarted):
		if err := finish(delivery.RerouteHeld, "refused: "+runErr.Error()); err != nil {
			fmt.Fprintf(c.Err, "walkie reroute: cannot record the refusal: %v\n", err)
		}
		fmt.Fprintf(c.Err, "walkie reroute: codex did not start: %v\n", runErr)
		return 1
	case runErr != nil:
		return RerouteUncertain(c, finish, it, "no clear answer: "+runErr.Error())
	}
	// The same live thread must still be there, or the reply may sit unread.
	if why := rerouteTargetProblem(c, target); why != "" {
		return RerouteUncertain(c, finish, it, why)
	}
	if err := finish(delivery.RerouteDone, "confirmed"); err != nil {
		return RerouteUncertain(c, func(delivery.RerouteState, string) error { return err }, it, "queued, but the result could not be saved: "+err.Error())
	}
	RerouteMarkOrigin(c, it, delivery.AdmissionConfirmed, fmt.Sprintf("rerouted to session #%d", target.Session))
	fmt.Fprintf(c.Out, "%s handed to session #%d; that is not a promise it ran\n", it.ID, target.Session)
	return 0
}
