package watching

import (
	"errors"
	"fmt"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// ErrWatchStopped says the user stopped this session while it waited.
var ErrWatchStopped = errors.New("this session was stopped")

// ErrWatchIdle says no message came for the whole idle time. Nobody asked for a stop, so a
// caller that restarts watchers must tell it apart from ErrWatchStopped.
var ErrWatchIdle = errors.New("this session saw no message for too long")

// WatchKind is how one watch run ended. A run has exactly one.
type WatchKind string

const (
	// WatchNoItems means the wait came back with nothing to hand over.
	WatchNoItems WatchKind = "no-items"
	// WatchAcked means every reply is confirmed and the queue dropped the batch.
	WatchAcked WatchKind = "acked"
	// WatchUncertain means the harness may hold a reply, so only a person can settle it.
	WatchUncertain WatchKind = "uncertain"
	// WatchRefused means a reply was refused and nothing was handed over for it.
	WatchRefused WatchKind = "refused"
	// WatchClaimed means another process is handing over a reply of the batch.
	WatchClaimed WatchKind = "claimed-elsewhere"
	// WatchHeld means a reply's Codex thread stopped and it waits for the user's choice.
	WatchHeld WatchKind = "held"
	// WatchStopped means the session's stop mark was set.
	WatchStopped WatchKind = "stopped"
	// WatchIdle means no message came for the whole idle time and no stop mark was set.
	WatchIdle WatchKind = "idle"
	// WatchError means the run failed; ErrLine says how.
	WatchError WatchKind = "error"
	// WatchQuiet means a paused watcher ended with nothing to say, so the agent is not woken.
	WatchQuiet WatchKind = "quiet"
)

// WatchRefusal is one reply the harness refused, with the reason it gave.
type WatchRefusal struct {
	ID     string
	Reason string
}

// WatchOutcome says how one watch run ended. When one batch ends in several ways the kind
// is the strongest: uncertain wins over refused, and refused wins over claimed elsewhere.
// Every id is still listed under its own state.
type WatchOutcome struct {
	Kind WatchKind
	// Confirmed are the replies the harness took, now or in an earlier run.
	Confirmed []string
	// Uncertain are the replies only a person can settle.
	Uncertain []string
	// Refused are the replies nothing was handed over for, with the reasons.
	Refused []WatchRefusal
	// Claimed are the replies another process is handing over.
	Claimed []string
	// Held are the replies kept back for another session because their thread stopped.
	Held []string
	// Kept are the quiet items no handed-over message carried. The ack leaves them in the
	// queue, where they wait for the next item that wakes the session.
	Kept []string
	// Parked are the replies this run set aside, so the user hears of each one once. A reply
	// parked by an earlier run is not listed again.
	Parked ParkedNow
	// ErrLine is the whole WATCHER ERROR line, set only when Kind is WatchError.
	ErrLine string
	// NotStarted says the run failed before it began to wait, so no watcher ever ran.
	NotStarted bool
	// Before says the run never held the session: another watcher already had it, or the
	// session is gone. Nothing of this run stopped, so it tells nobody.
	Before bool
	// Printed is the replies this run printed for the agent to read, with nothing else to
	// confirm them. The next direct watch accepts them (see AcceptLastBatch).
	Printed []string
	// Retry says the failure is walkie's own trouble, so a watcher tries again instead of
	// ending. ErrLine still holds the line it would end with.
	Retry bool
}

// ParkedNow are the replies a detached run set aside for a person, by the way each one is
// parked.
type ParkedNow struct {
	// Uncertain may already be with the harness.
	Uncertain []string
	// Refused were refused too many times in a row, with the last reason.
	Refused []WatchRefusal
	// Held wait in the reroute store for the user's choice of another session.
	Held []string
}

// Any says whether the run parked something.
func (p ParkedNow) Any() bool {
	return len(p.Uncertain)+len(p.Refused)+len(p.Held) > 0
}

// ErrorOutcome is a run that failed with the given WATCHER ERROR line.
func ErrorOutcome(format string, args ...any) WatchOutcome {
	return WatchOutcome{Kind: WatchError, ErrLine: "WATCHER ERROR: " + fmt.Sprintf(format, args...)}
}

// BatchKind picks the strongest way a batch ended without every reply confirmed. The caller
// has checked that the batch has some reply that is not confirmed.
func (o WatchOutcome) BatchKind() WatchKind {
	switch {
	case len(o.Uncertain) > 0:
		return WatchUncertain
	case len(o.Held) > 0:
		return WatchHeld
	case len(o.Refused) > 0:
		return WatchRefused
	default:
		return WatchClaimed
	}
}

// WatchStopNotice is the one line the group gets when its watcher stops by itself.
const WatchStopNotice = "This watcher stopped. Answers now come in the terminal; send /resume to wake it."

// HasUnconfirmed says whether some reply of the batch is not confirmed.
func (o WatchOutcome) HasUnconfirmed() bool {
	return len(o.Uncertain)+len(o.Refused)+len(o.Claimed)+len(o.Held) > 0
}

// WatchFlags is what a watch command line asked for.
type WatchFlags struct {
	N    int
	Once bool
	// Detach starts the watcher in the background; Child is that background process itself.
	Detach, Child bool
	// Resumed says walkie resume started this watcher, so a failure puts the pause back.
	Resumed bool
	// NoBatch says a program, like the omp extension, reads this watcher and confirms each reply
	// itself. It may fail to hand a printed reply in, so the batch is neither kept nor taken.
	NoBatch bool
	// Stream keeps the watcher running and prints each reply as its own line (WatchStream).
	Stream bool
}

// WatchArgs reads the session number and the flags. The three modes exclude each other.
func WatchArgs(c *clienv.Env, args []string) (WatchFlags, int) {
	usage := func() (WatchFlags, int) {
		fmt.Fprint(c.Err, "usage: walkie watch <n> [--once|--detach|--stream] [--no-batch]\n")
		return WatchFlags{}, 2
	}
	var f WatchFlags
	haveN := false
	for _, a := range args {
		switch {
		case a == "--once":
			f.Once = true
		case a == "--detach":
			f.Detach = true
		case a == "--detach-child":
			f.Child = true
		case a == "--resumed":
			f.Resumed = true
		case a == "--no-batch":
			f.NoBatch = true
		case a == "--stream":
			f.Stream = true
		case strings.HasPrefix(a, "--"):
			return usage()
		default:
			num, ok := statedir.ParseSession(a)
			if !ok || haveN {
				return usage()
			}
			f.N, haveN = num, true
		}
	}
	modes := 0
	for _, on := range []bool{f.Once, f.Detach, f.Child, f.Resumed} {
		if on {
			modes++
		}
	}
	// A stream never ends after a batch, so the one-pass, background and omp-extension modes make
	// no sense with it. Only a resume may start one.
	if !haveN || modes > 1 || f.Stream && (f.Once || f.Detach || f.Child || f.NoBatch) {
		return usage()
	}
	return f, 0
}
