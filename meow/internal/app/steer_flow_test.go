package app

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/wire"

	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// steerRig is the /new fixture with a pane whose screen shows work until an Esc lands, unless
// stuck keeps the work on screen, as a turn that starts again at once does.
type steerRig struct {
	*newCatch
	busy  string
	stuck bool
	escs  int
}

var steerBusy = claudeScreen([]string{"✽ Pondering… (4s · ↓ 10 tokens)"}, reset+grey+"❯ "+reset)

func newSteerRig(t *testing.T) *steerRig {
	t.Helper()
	r := &steerRig{newCatch: newCatchFixture(t), busy: steerBusy}
	idle := claudeScreen(claudeDone, "❯ "+reset)
	inner := terminals.RealTermRun
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		if len(argv) > 2 && argv[2] == "capture-pane" {
			if r.busy == "" || (r.escs > 0 && !r.stuck) {
				return idle, nil
			}
			return r.busy, nil
		}
		if argv[len(argv)-1] == "Escape" {
			r.escs++
			if r.fail != nil {
				return "", r.fail
			}
		}
		return inner(ctx, argv, dir)
	}
	return r
}

func (r *steerRig) steerReplies() []string {
	var out []string
	for _, line := range r.wa.sent {
		if strings.Contains(line, "*walkie:*") && strings.Contains(line, "steer:") {
			out = append(out, line)
		}
	}
	return out
}

// hands counts the ✋ reactions the fake holds, after the reaction worker caught up.
func (r *steerRig) hands(t *testing.T, want int) int {
	n := 0
	for _, line := range reactionsSoon(t, r.wa, want) {
		if strings.HasSuffix(line, " ✋") {
			n++
		}
	}
	return n
}

// A working Claude Code pane gets one Esc, the order goes in marked as a steer with the word
// cut off, and the user sees a ✋ and no reply.
func TestSteerCutsAWorkingTurn(t *testing.T) {
	r := newSteerRig(t)
	r.send("steer stop and run the tests")
	if r.escs != 1 {
		t.Fatalf("pressed Esc %d times, want 1", r.escs)
	}
	q := readQueue(t, r.dir, 1)
	if len(q) != 1 || !q[0].Steer || q[0].Text != "stop and run the tests" {
		t.Fatalf("queue = %+v, want one steer with the text after the word", q)
	}
	if got := r.hands(t, 1); got != 1 {
		t.Fatalf("✋ reactions = %d, want 1", got)
	}
	if rep := r.steerReplies(); len(rep) != 0 {
		t.Fatalf("replies %q, want none", rep)
	}
}

// The watcher often holds the steer before the Esc, so Claude Code starts a new turn at once
// and the screen never goes idle. A sent Esc is still the cut: ✋ and no fallback reply.
func TestSteerCountsASentEscAsTheCutWhenANewTurnStartsAtOnce(t *testing.T) {
	r := newSteerRig(t)
	r.stuck = true
	r.send("steer stop")
	if r.escs != 1 {
		t.Fatalf("pressed Esc %d times, want 1", r.escs)
	}
	if got := r.hands(t, 1); got != 1 {
		t.Fatalf("✋ reactions = %d, want 1", got)
	}
	if rep := r.steerReplies(); len(rep) != 0 {
		t.Fatalf("replies %q, want none", rep)
	}
}

// A pane with no work gets no Esc and no reply: the steer goes out like a normal order, first.
func TestSteerOnAnIdlePaneSendsNoEsc(t *testing.T) {
	r := newSteerRig(t)
	r.busy = ""
	r.send("steer: stop")
	if r.escs != 0 {
		t.Fatalf("pressed Esc %d times on an idle pane", r.escs)
	}
	if q := readQueue(t, r.dir, 1); len(q) != 1 || !q[0].Steer || q[0].Text != "stop" {
		t.Fatalf("queue = %+v, want one steer", q)
	}
	if rep := r.steerReplies(); len(rep) != 0 {
		t.Fatalf("replies %q, want none", rep)
	}
}

// Every steer that is not cut still reaches the queue and gets the fallback reply once, with no
// ✋. Esc goes only where a cut was tried.
func TestSteerFallsBackWhenItCannotCut(t *testing.T) {
	dialog := screen(" Do you want to proceed?", " ❯ 1. Yes", "   2. Yes, and don't ask again", "   3. No")
	for name, tc := range map[string]struct {
		set  func(*steerRig)
		escs int
	}{
		"open choice": {func(r *steerRig) { r.busy = dialog }, 0},
		"no pane":     {func(r *steerRig) { statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "pane"), "") }, 0},
		"herdr pane": {func(r *steerRig) {
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "pane"), `{"backend":"herdr","pane":"p_1"}`+"\n")
		}, 0},
		"Codex harness": {func(r *steerRig) { statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness"), "Codex\n") }, 0},
		"OMP harness":   {func(r *steerRig) { statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness"), "OMP\n") }, 0},
		"Esc fails":     {func(r *steerRig) { r.fail = errors.New("pane is gone") }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSteerRig(t)
			tc.set(r)
			r.send("steer stop")
			if r.escs != tc.escs {
				t.Fatalf("pressed Esc %d times, want %d", r.escs, tc.escs)
			}
			if q := readQueue(t, r.dir, 1); len(q) != 1 || !q[0].Steer || q[0].Text != "stop" {
				t.Fatalf("queue = %+v, want the steer queued", q)
			}
			rep := r.steerReplies()
			if len(rep) != 1 || !strings.Contains(rep[0], steerFallback) {
				t.Fatalf("replies %q, want the fallback once", rep)
			}
			if got := r.hands(t, 0); got != 0 {
				t.Fatalf("✋ reactions = %d, want none", got)
			}
		})
	}
}

// An empty steer reaches nobody: the user hears how to use it.
func TestEmptySteerRepliesWithUsage(t *testing.T) {
	r := newSteerRig(t)
	r.send("/steer")
	if q := readQueue(t, r.dir, 1); len(q) != 0 {
		t.Fatalf("queue = %+v, want nothing", q)
	}
	if r.escs != 0 {
		t.Fatalf("pressed Esc %d times", r.escs)
	}
	if rep := r.steerReplies(); len(rep) != 1 || !strings.Contains(rep[0], queue.SteerUsage) {
		t.Fatalf("replies %q, want the usage once", rep)
	}
}

// A swipe-reply that starts with the word is a steer and keeps the message it quotes.
func TestSteerAsASwipeReplyKeepsTheQuote(t *testing.T) {
	r := newSteerRig(t)
	r.s.onMessage(wire.InMsg{Chat: r.group, ID: "IN-q", Text: "steer stop", Quoted: "OUT-1"})
	q := readQueue(t, r.dir, 1)
	if len(q) != 1 || !q[0].Steer || q[0].Text != "stop" || q[0].Quoted != "OUT-1" {
		t.Fatalf("queue = %+v, want one steer quoting OUT-1", q)
	}
	if r.escs != 1 {
		t.Fatalf("pressed Esc %d times, want 1", r.escs)
	}
}

// A steer sent while a hold is open goes out at once; the held messages stay held.
func TestSteerSkipsAnOpenHold(t *testing.T) {
	r := newSteerRig(t)
	// Each message gets its own id: a repeated id is a message the hold has seen already.
	for i, text := range []string{"hold", "first part", "steer stop"} {
		r.s.onMessage(wire.InMsg{Chat: r.group, ID: "IN-h" + strconv.Itoa(i), Text: text})
	}
	q := readQueue(t, r.dir, 1)
	if len(q) != 1 || !q[0].Steer || q[0].Text != "stop" {
		t.Fatalf("queue = %+v, want only the steer", q)
	}
	h, err := r.s.q.ReadHold(r.s.dir, r.group)
	if err != nil || !h.Active || len(h.Pending) != 1 {
		t.Fatalf("hold = %+v, %v; want it open with one held message", h, err)
	}
}
