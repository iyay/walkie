package watching

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/wire"
)

// DeliverItems hands over each reply that is not already confirmed. It gives each item's id
// under the state it ended in, and how many replies this run handed over. The outcome's Kind
// is left for the caller, who knows whether an ack followed.
func DeliverItems(c *clienv.Env, ctx context.Context, n int, items []delivery.Routed, a harnesskit.Adapter) (WatchOutcome, int, error) {
	return Deliver(c, ctx, n, items, a, false)
}

// Deliver is DeliverItems with a choice. When park is set (the detached watcher), a reply
// that needs a person is marked parked in its record and listed in the outcome's Parked once,
// and a record parked before is skipped without a word, because the caller will ack its item.
func Deliver(c *clienv.Env, ctx context.Context, n int, items []delivery.Routed, a harnesskit.Adapter, park bool) (WatchOutcome, int, error) {
	if harnessrt.SessionIdentity(c, n).Name == "Codex" {
		unlock, err := harnessrt.CodexHandoffLock(c.SessionDir(n), false)
		if err != nil {
			return WatchOutcome{}, 0, err
		}
		defer unlock()
		if harnessrt.CodexResetPending(c.SessionDir(n)) {
			return WatchOutcome{}, 0, harnessrt.ErrCodexResetPending
		}
	}
	store := delivery.NewStore(c.Dir)
	var o WatchOutcome
	delivered := 0
	// A stream's adapter sets the pace, ends the batch when its reader is gone and names why
	// a printed line counts as read. The other adapters have none of that.
	gate, _ := a.(HandoffGate)
	confirmNote := "the harness took it"
	if gate != nil {
		confirmNote = gate.ConfirmNote()
	}
	// The daemon looks these up in the queue, so they must be told before any ack drops them.
	// An order is told when the caller is about to ack or park its item: handed over, maybe
	// handed over, parked now, or confirmed by an earlier run that may have died before it told
	// the daemon. One refused and left in the queue, one held for another session and one
	// claimed elsewhere are not told. An order is told once per record: when the daemon said
	// yes, the record keeps that, and a batch that comes back is not told again. The deferred
	// call also covers an early return: orders reached still count.
	var handedOrders []string
	tell := func(item delivery.Routed, rec delivery.Record) {
		// These are the kinds the daemon records and marks with 💭. A "?" waits for an answer
		// too, so it is told like an order.
		if (item.Kind == "ORDER" || item.Kind == wire.KindOrderVia || item.Kind == "STATUS" || item.Kind == "REACTION") && !rec.Told {
			handedOrders = append(handedOrders, item.ID)
		}
	}
	defer func() {
		if !ReportDelivered(c, n, handedOrders) {
			return
		}
		for _, id := range handedOrders {
			if err := store.Told(n, id); err != nil {
				fmt.Fprintf(c.Err, "session #%d: could not note that %s was told: %v\n", n, id, err)
			}
		}
	}()
	// A harness that takes each reply as a message of its own would spend a turn on a quiet
	// item. Such an item rides in the message of the first reply this run hands over instead.
	// It gets no record, no claim and no tell, so it may leave the queue only together with a
	// message that was handed over: every other rider is kept in the queue by the ack.
	carrier, _ := a.(harnesskit.QuietCarrier)
	var riders, carried []delivery.Routed
	if carrier != nil && carrier.CarriesQuiet() {
		items, riders = splitRiders(store, n, items)
	}
	offered := false
	for i, item := range items {
		rec, err := store.Load(n, item.ID)
		known := err == nil
		switch {
		case known && rec.State == delivery.AdmissionConfirmed:
			// Handed over before a crash or a restart: only the queue needs finishing. The
			// earlier run may have stopped before it told the daemon, so it is told here.
			o.Confirmed = append(o.Confirmed, item.ID)
			tell(item, rec)
			continue
		case known && (rec.State == delivery.AdmissionUncertain || rec.State == delivery.AdmissionInflight):
			// A record left inflight means the submission was interrupted: the harness may have
			// it, so it is uncertain now and only a person may retry it. A record already
			// uncertain but not parked (an older watcher or a foreground run left it, with its
			// queue item still in the queue) must be parked too when the caller is about to
			// drop that item, or a retry could never hand the reply over again.
			if rec.State == delivery.AdmissionInflight || (park && !rec.Parked) {
				why := "interrupted while submitting"
				if rec.State == delivery.AdmissionUncertain {
					why = "set aside before its queue item was dropped"
				}
				if err := SetAside(store, park, n, item.ID, delivery.AdmissionUncertain, why); err != nil {
					return o, delivered, err
				}
				if park {
					o.Parked.Uncertain = append(o.Parked.Uncertain, item.ID)
				}
			}
			// Somebody has to say what happened; a blind retry could deliver it twice.
			fmt.Fprintf(c.Out, "%s is uncertain; resolve it with walkie replies %d accepted|retry %s\n", item.ID, n, item.ID)
			// The line above stays as it is, because the omp extension matches it. The text goes
			// on its own line, and its two leading spaces keep it from passing for an item line.
			fmt.Fprintf(c.Out, "  said: %s\n", QuotedReply(rec.Text))
			o.Uncertain = append(o.Uncertain, item.ID)
			// One parked in an earlier run was told then and has its warning; telling it again
			// would bring the 💭 back.
			if !(park && rec.Parked) {
				tell(item, rec)
			}
			continue
		case known && rec.State == delivery.AdmissionRefused:
			fmt.Fprintf(c.Out, "%s was refused earlier; resolve it with walkie replies %d accepted|retry %s\n", item.ID, n, item.ID)
			if !park {
				// The foreground watcher must go on waiting for a person.
				o.Refused = append(o.Refused, WatchRefusal{ID: item.ID, Reason: "refused earlier"})
			} else if !rec.Parked {
				// Not parked yet, so the user was never told and a retry could not hand it
				// over once its queue item is dropped. A reply parked earlier stays quiet.
				if err := store.Park(n, item.ID, delivery.AdmissionRefused, "set aside before its queue item was dropped"); err != nil {
					return o, delivered, err
				}
				o.Parked.Refused = append(o.Parked.Refused, WatchRefusal{ID: item.ID, Reason: "refused earlier"})
				// Its item is acked now, so the order ends here with its warning.
				tell(item, rec)
			}
			continue
		case known && park && rec.State == delivery.AdmissionHeld:
			// Parked earlier, with its own reroute record. Asking the user again each time the
			// batch comes back would only repeat the offer.
			fmt.Fprintf(c.Out, "%s is held for another session; see walkie reroute list\n", item.ID)
			o.Held = append(o.Held, item.ID)
			continue
		}
		if _, err := os.Stat(filepath.Join(c.SessionDir(n), "stop")); err == nil {
			return o, delivered, ErrWatchStopped
		}
		if gate != nil {
			if err := gate.BeforeAdmit(ctx, len(items)-i); err != nil {
				return o, delivered, err
			}
		}
		release, err := store.Claim(n, item.ID)
		if err != nil && !errors.Is(err, delivery.ErrClaimed) {
			// A claim that cannot be made is no handover. Ending the run says it once; the
			// queue still holds the reply.
			return o, delivered, fmt.Errorf("cannot claim %s: %w", item.ID, err)
		}
		if err != nil {
			o.Claimed = append(o.Claimed, item.ID)
			fmt.Fprintf(c.Out, "%s is being handed over elsewhere\n", item.ID)
			continue
		}
		if !known {
			// The text lives in the record's Text, so the copy of the item does not keep it twice.
			// A voice note is transcribed here, once: a redelivery reuses this record.
			kept := item
			kept.Text = ""
			text, err := FitOrderText(c, n, item, PreparedOrderText(c.Dir, item))
			if err != nil {
				// The order stays queued, whole, for the next run.
				release()
				return o, delivered, err
			}
			if err := store.Begin(delivery.Record{Session: n, Source: item.ID, Group: clienv.SessionGroup(c, n), Harness: harnessrt.SessionIdentity(c, n).Name, HarnessID: harnessrt.SessionIdentity(c, n).ID, Text: text, Item: &kept}); err != nil {
				release()
				return o, delivered, err
			}
			rec, _ = store.Load(n, item.ID)
		}
		if err := store.Mark(n, item.ID, delivery.AdmissionInflight, "submitting"); err != nil {
			release()
			return o, delivered, err
		}
		var state delivery.Admission
		var aboard []delivery.Routed
		// Only a reply that goes to the harness now takes riders. One held for another
		// session is settled by its reroute record, and no message of it goes out here.
		if len(riders) > 0 && !offered && rec.State == delivery.AdmissionQueued {
			offered = true
			var lines []string
			aboard, lines = fitRiders(item, rec, riders)
			state, err = carrier.AdmitCarrying(ctx, item, rec, lines)
		} else {
			state, err = a.Admit(ctx, item, rec)
		}
		release()
		// A reply held for another session stays in the queue and is never handed to the
		// stopped thread; the reroute record decides what happens next.
		if state == delivery.AdmissionHeld {
			why := "held for another session"
			if err != nil {
				why = "held, but " + err.Error()
				fmt.Fprintf(c.Out, "%s is held, but %v\n", item.ID, err)
			}
			if err := SetAside(store, park, n, item.ID, delivery.AdmissionHeld, why); err != nil {
				return o, delivered, err
			}
			o.Held = append(o.Held, item.ID)
			if park {
				o.Parked.Held = append(o.Parked.Held, item.ID)
			}
			continue
		}
		// The state is read before the error: a timeout or a killed process comes back as
		// uncertain with an error, and the harness may already hold that reply.
		if err != nil && state != delivery.AdmissionUncertain {
			// A refusal delivered nothing, so the reply stays queued: the next watch tries it
			// again, and the history keeps the line that says why it failed.
			refusals, serr := store.Refuse(n, item.ID, err.Error())
			if serr != nil {
				return o, delivered, serr
			}
			fmt.Fprintf(c.Out, "%s was not handed over: %v\n", item.ID, err)
			// The detached watcher gives a reply a fixed number of tries (the first one and
			// one after each pause), then sets it aside so the replies after it can go on.
			if park && refusals > len(RefusedWaits) {
				why := fmt.Sprintf("refused %d times in a row: %v", refusals, err)
				if err := store.Park(n, item.ID, delivery.AdmissionRefused, why); err != nil {
					return o, delivered, err
				}
				o.Parked.Refused = append(o.Parked.Refused, WatchRefusal{ID: item.ID, Reason: err.Error()})
				tell(item, rec)
				continue
			}
			o.Refused = append(o.Refused, WatchRefusal{ID: item.ID, Reason: err.Error()})
			continue
		}
		if state != delivery.AdmissionConfirmed {
			why := "waiting for the agent's confirmation"
			if err != nil {
				why = "no clear answer: " + err.Error()
				fmt.Fprintf(c.Out, "%s may or may not have been handed over: %v\n", item.ID, err)
			}
			if err := SetAside(store, park, n, item.ID, delivery.AdmissionUncertain, why); err != nil {
				return o, delivered, err
			}
			o.Uncertain = append(o.Uncertain, item.ID)
			if _, printed := a.(StdoutAdapter); printed && err == nil {
				o.Printed = append(o.Printed, item.ID)
			}
			if park {
				o.Parked.Uncertain = append(o.Parked.Uncertain, item.ID)
			}
			// With no error (a printing watcher) the line is on the agent's screen. With one,
			// the harness may hold it. Either way the order is told, so a park turns it to a
			// warning instead of finding nothing.
			tell(item, rec)
			continue
		}
		// The confirmed record must be on disk before the queue may drop the item: a drop the
		// record does not know about would lose the reply on the next handoff.
		if err := store.Mark(n, item.ID, delivery.AdmissionConfirmed, confirmNote); err != nil {
			return o, delivered, err
		}
		o.Confirmed = append(o.Confirmed, item.ID)
		delivered++
		// Only the reply that took the riders adds to this; any other reply adds nothing.
		carried = append(carried, aboard...)
		tell(item, rec)
	}
	// The riders carried are always the first ones, so the rest are the ones to keep.
	for _, r := range riders[len(carried):] {
		o.Kept = append(o.Kept, r.ID)
	}
	// A line that never reached the reader must keep its queue item: the caller acks only when
	// this returns no error.
	if gate != nil {
		if err := gate.Finish(); err != nil {
			return o, delivered, err
		}
	}
	return o, delivered, nil
}

// splitRiders takes the quiet items with no record out of the batch. A quiet item that has a
// record (an older watcher handed it over alone) goes through the loop like any reply.
func splitRiders(store *delivery.Store, n int, items []delivery.Routed) (rest, riders []delivery.Routed) {
	for _, item := range items {
		if _, err := store.Load(n, item.ID); item.Quiet && err != nil {
			riders = append(riders, item)
			continue
		}
		rest = append(rest, item)
	}
	return rest, riders
}

// fitRiders gives the riders that fit in one message with the reply, and their lines. The
// message stays within a record's size, which also keeps it under the argument limit of codex
// queue. The first rider that does not fit and all after it wait for a later batch, so the
// lines still come in the order the items came.
func fitRiders(item delivery.Routed, rec delivery.Record, riders []delivery.Routed) ([]delivery.Routed, []string) {
	room := delivery.MaxRecordBytes - len(harnesskit.ReplyLine(item, rec))
	var lines []string
	for i, r := range riders {
		line := harnesskit.ReplyLine(r, delivery.Record{Source: r.ID, Text: r.Text})
		if room -= len(line) + 1; room < 0 {
			return riders[:i], lines
		}
		lines = append(lines, line)
	}
	return riders, lines
}

// HandOverRetried gives the harness the parked replies a person set back to queued. Their
// queue items are gone, so the stored text is all there is, and they go through the same
// admission flow as a queue item. It says true when the run must end now so the loop can
// react (tell the user, wait, try again, stop); it says false when there was nothing to do or
// all went well, and the run may go on to wait.
func HandOverRetried(c *clienv.Env, ctx context.Context, n int, adapterOf func(int) harnesskit.Adapter) (WatchOutcome, bool) {
	recs, err := delivery.NewStore(c.Dir).List(n)
	if err != nil {
		return ErrorOutcome("cannot read the replies of session #%d: %v", n, err), true
	}
	var items []delivery.Routed
	for _, rec := range recs {
		if rec.State == delivery.AdmissionQueued && rec.Parked {
			items = append(items, StoredItem(n, rec))
		}
	}
	if len(items) == 0 {
		return WatchOutcome{}, false
	}
	o, _, err := Deliver(c, ctx, n, items, adapterOf(n), true)
	switch {
	case errors.Is(err, harnessrt.ErrCodexResetPending):
		o.Kind = WatchClaimed
		return o, true
	case errors.Is(err, ErrWatchStopped):
		o.Kind = WatchStopped
		return o, true
	case err != nil:
		eo := ErrorOutcome("%v", err)
		eo.Parked = o.Parked
		return eo, true
	case len(o.Claimed) > 0:
		o.Kind = WatchClaimed
		return o, true
	case o.Parked.Any():
		// Nothing was acked, but the loop must tell the user now, not after the next wait.
		o.Kind = WatchAcked
		return o, true
	}
	// A reply refused again stays queued and is counted. Its queue item is gone, so no new
	// message would ever wake the wait for it. The run ends as refused instead: the loop backs
	// off, tries it again and parks it on its fourth refusal.
	if len(o.Refused) > 0 {
		o.Kind = WatchRefused
		return o, true
	}
	return o, false
}
