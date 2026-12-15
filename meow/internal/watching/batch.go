package watching

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
)

// WatchBatch is one wait, one handoff and the answer. It takes no lease: the caller holds it.
// It never acks a batch with a reply the agent has not confirmed; only the detached watcher
// parks such a reply first (WatchBatchMode).
func WatchBatch(c *clienv.Env, ctx context.Context, n int, once bool, adapterOf func(int) harnesskit.Adapter) WatchOutcome {
	return WatchBatchMode(c, ctx, n, once, false, adapterOf)
}

// WatchBatchMode is WatchBatch with a choice: when park is set (the detached watcher), a
// reply that needs a person is set aside in the delivery store and the batch is acked
// anyway, so one problem reply never holds back the replies after it.
func WatchBatchMode(c *clienv.Env, ctx context.Context, n int, once, park bool, adapterOf func(int) harnesskit.Adapter) WatchOutcome {
	w, err := OpenWait(c, ctx, n, once)
	if err != nil {
		o := ErrorOutcome("%v", err)
		o.NotStarted = true
		o.Retry = IsWalkieSideFailure(err)
		return o
	}
	defer w.Close()
	items, err := WaitItems(c, ctx, w, n, park)
	switch {
	case errors.Is(err, ErrWatchStopped):
		return WatchOutcome{Kind: WatchStopped}
	case errors.Is(err, ErrWatchIdle):
		MarkIdle(c, n)
		return WatchOutcome{Kind: WatchIdle}
	case err != nil:
		o := ErrorOutcome("%v", err)
		o.Retry = IsWalkieSideFailure(err)
		return o
	}
	if len(items) == 0 {
		return WatchOutcome{Kind: WatchNoItems}
	}
	w.Holding = true
	o, delivered, err := Deliver(c, ctx, n, items, adapterOf(n), park)
	if errors.Is(err, harnessrt.ErrCodexResetPending) {
		o.Kind = WatchClaimed
		return o
	}
	if errors.Is(err, ErrWatchStopped) {
		o.Kind = WatchStopped
		return o
	}
	if err != nil {
		// The queue still holds every item: the next watch picks them up again.
		eo := ErrorOutcome("%v", err)
		eo.Parked = o.Parked
		return eo
	}
	if park {
		// Uncertain and held replies are parked, so they no longer hold the batch. A reply
		// still to be retried or being handed over elsewhere does: its item must come back.
		switch {
		case len(o.Refused) > 0:
			o.Kind = WatchRefused
			return o
		case len(o.Claimed) > 0:
			o.Kind = WatchClaimed
			return o
		}
	} else if o.HasUnconfirmed() {
		// Confirmed replies stay in the queue on purpose: dropping them now would drop the
		// unconfirmed ones with them.
		o.Kind = o.BatchKind()
		return o
	}
	if err := w.Ack(o.Kept...); err != nil {
		// The queue still holds the batch, and the replies already confirmed are skipped on
		// the next one, so a lost line here is retried and nothing is handed over twice.
		eo := ErrorOutcome("ack not confirmed: %v", err)
		eo.Retry = IsWalkieSideFailure(err)
		// The replies set aside in this run are on disk already and will be skipped when the
		// batch comes back, so the user must hear of them now.
		eo.Parked = o.Parked
		return eo
	}
	o.Kind = WatchAcked
	if delivered == 0 {
		// Every reply was confirmed in an earlier run: only the queue was finished.
		o.Kind = WatchNoItems
	}
	return o
}

// WaitItems waits for the next batch, or for the session's stop flag (ErrWatchStopped), or
// for the six hours that end a watch nobody answered (ErrWatchIdle). When park is set (the
// detached watcher) it also ends with no items as soon as a parked reply is retried, so the
// run can hand that reply over first. A batch it drops that way comes back on the next wait:
// the daemon frees what a closed connection held without an ack.
func WaitItems(c *clienv.Env, ctx context.Context, w *QueueWaiter, n int, park bool) ([]delivery.Routed, error) {
	type answer struct {
		resp daemonapi.Response
		err  error
	}
	answers := make(chan answer, 1)
	go func() {
		// One answer only: the ack reads the next frame itself, and one decoder must never
		// be read by two goroutines.
		// A daemon that sends nothing, not even a keepalive, for WatchSilenceAfter is gone.
		resp, err := w.Next(WatchSilenceAfter)
		answers <- answer{resp, err}
	}()
	stopFile := filepath.Join(c.SessionDir(n), "stop")
	tick := time.NewTicker(WatchPoll)
	defer tick.Stop()
	// The first good answer from the daemon, even a keepalive, ends a run of failures.
	reached := ReachedFrom(ctx)
	giveUp := IdleSince(c, n).Add(WatchIdleAfter)
	warnAt := giveUp.Add(-WatchWarnBefore)
	warned := IdleWarnedFrom(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-w.Frame:
			reached()
		case a := <-answers:
			select {
			case <-w.Frame:
				reached()
			default:
			}
			if a.err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNoAnswer, a.err)
			}
			if !a.resp.OK {
				return nil, errors.New(a.resp.Error)
			}
			// The retried reply is older than any item that woke the wait, so it goes first.
			// The items go back to the queue when this wait closes, and close waits for that.
			if park && len(a.resp.Items) > 0 && RetryWaiting(c, n) {
				w.Holding = true
				return nil, nil
			}
			// An item that reached the session starts the idle window over, and last-item keeps
			// the time for the push rules. Only a user item moves last-item: a peer item is
			// another agent talking, and must not close the --done window or spend the
			// --notify budget the user's own message opened.
			if len(a.resp.Items) > 0 {
				TouchIdleSince(c, n)
				if HasUserItem(a.resp.Items) {
					TouchStamp(c, n, "last-item")
				}
			}
			return a.resp.Items, nil
		case <-tick.C:
			if _, err := os.Stat(stopFile); err == nil {
				return nil, ErrWatchStopped
			}
			// Only a stream has a rearm time; for every other watcher this never fires.
			if RearmDue(ctx) {
				return nil, ErrStreamRearm
			}
			// A retried reply has no queue item, so nothing from the daemon would wake this
			// wait for it. Looking once a tick is one directory read.
			if park && RetryWaiting(c, n) {
				return nil, nil
			}
			now := clienv.RetryNow()
			if now.After(giveUp) && now.After(warned.StopAt(c, n, giveUp, now)) {
				return nil, ErrWatchIdle
			}
			// The warning is sent on the side: a slow send must not hold back a reply or the
			// stop. Only a warning that came too late moves the deadline, through StopAt.
			if now.After(warnAt) {
				warned.Once(c, n, giveUp)
			}
		}
	}
}
