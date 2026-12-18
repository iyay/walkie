package lifecycle

import (
	"bytes"
	"context"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/orderbook"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// AnnouncementExitCheck runs the checks every exit in the Announcement takes, in order: the
// dispatcher's queue, its screen and its open orders, then any bound session at work on screen.
// It gives the dispatcher's exit plan, or the refusal to send, which names its own cause.
func AnnouncementExitCheck(dir string, orders *orderbook.OrderBook, q *queue.Queues, n int, ws workspaces.Workspace) (ExitPlan, string) {
	if q.Busy(dir, n) {
		return ExitPlan{}, BusyNote("exit")
	}
	plan, busy := PlanExit(statedir.SessionDir(dir, n))
	if busy != "" {
		return ExitPlan{}, ScreenNote("exit", busy)
	}
	if open := orders.Open(dir, n); len(open) > 0 {
		if !plan.Idle {
			return ExitPlan{}, UnseenNote("exit", len(open), plan.Why)
		}
		// An idle dispatcher with open orders is still refused with the busy line, as before.
		return ExitPlan{}, BusyNote("exit")
	}
	var out bytes.Buffer
	c := &clienv.Env{Dir: dir, Out: &out, Err: &out}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	// No caller is left out, so the dispatcher's own screen counts too.
	if active := wsops.ActiveSessions(c, ctx, wsops.BoundSessions(c, ws.ID), 0); len(active) > 0 {
		return ExitPlan{}, strings.Join(active, "\n") + "\nNothing removed."
	}
	return plan, ""
}
