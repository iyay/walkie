package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"walkie/internal/daemonapi"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// A takeover moves a session to a new agent. The old one must be gone first, so this request
// stops it through the session's own pane record and waits until its process has ended.
// The workspace launch record and its wsops.EndSession stay out of it: the session keeps its
// number, its group and its role.

// takeoverStop handles Cmd "takeoverstop": Parts {"session": "<n>", "token": "<claim>"}. Only the
// takeover running on that claim gets a stop, and never while an order is open. It answers OK
// only when the old harness process recorded in harness-pid is gone. The stop and the wait run outside s.mu,
// since the wait of wsops.StopOldAgent can run its full length.
func (s *server) takeoverStop(ctx context.Context, r wire.Request) daemonapi.Response {
	n, err := strconv.Atoi(strings.TrimSpace(r.Parts["session"]))
	if err != nil || n <= 0 || len(r.Parts["session"]) > 4 {
		return daemonapi.Fail("takeoverstop needs a session number")
	}
	// Only the takeover under way may end an agent: a late start after its time ran out, or one
	// on another claim, gets no stop.
	if token := r.Parts["token"]; token == "" || s.takeovers.Token(n) != token {
		return daemonapi.Fail(fmt.Sprintf("no takeover of #%d waits on that claim", n))
	}
	// The old agent may have got an order after the takeover was asked for. Then it is busy,
	// and it keeps the session.
	if len(s.orders.Open(s.dir, n)) > 0 {
		return daemonapi.Fail("the old agent is busy now: an order is open")
	}
	// The old agent goes, so its answered work never sees a turn end: it gets its ✅ now.
	s.closeHeld(n, "✅")
	return daemonapi.Response{After: func() daemonapi.Response { return wsops.StopOldAgent(ctx, s.dir, n) }}
}
