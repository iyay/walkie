package orderbook

import (
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// ProgressWindow is how long a chat waits after an agent's text before it takes another
// routine one. The user approved five minutes: start and final results go at once, and the
// updates between them only when they say something new.
const ProgressWindow = 5 * time.Minute

// ProgressClock reads the time the cadence compares against. A test moves it, so a boundary
// costs no wait.
var ProgressClock = time.Now

// AgentText says whether a request is the agent's own text, which the cadence governs.
// Walkie's notices and the permission prompt are not progress, and never wait.
func AgentText(r wire.Request) bool {
	return r.Cmd == "send" && r.Parts["progress"] == "move"
}

// ProgressExempt says whether an agent text skips the five-minute window: a question, an
// answer, a blocker, an emergency, or the caption of a file the user asked for. --notify alone
// does not skip it; only these flags and media do. A start report is gated apart, so a message
// that also answers the user still goes.
func ProgressExempt(r wire.Request) bool {
	return r.Parts["ask"] == "1" || r.Parts["close"] != "" || r.Parts["blocker"] == "1" ||
		r.Parts["emergency"] == "1" || r.Parts["media"] == "1"
}

// SuppressedProgress is the answer to progress the cadence holds back. It is a success: nothing
// was sent, queued, marked or charged, so the agent must not retry or relabel it.
func SuppressedProgress(reason string, wait time.Duration, now time.Time) daemonapi.Response {
	parts := map[string]string{"reason": reason}
	if wait > 0 {
		// The local clock, like the queued send's ETA and the next progress time of a send.
		parts["next"] = now.Add(wait).Format("15:04")
	}
	return daemonapi.Response{OK: true, Status: "suppressed", Parts: parts}
}

// WithNextProgress is resp with the time the next routine update may go, in the local clock
// the held-back answer uses too.
func WithNextProgress(resp daemonapi.Response, at time.Time) daemonapi.Response {
	parts := make(map[string]string, len(resp.Parts)+1)
	for k, v := range resp.Parts {
		parts[k] = v
	}
	parts["next"] = at.Format("15:04")
	resp.Parts = parts
	return resp
}
