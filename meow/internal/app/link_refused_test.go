package app

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types/events"
	"walkie/internal/platform"
)

// refusalRig is a test server behind the real event handler. Its push and exit are recorders,
// and every step lands in one log, in the order it ran.
type refusalRig struct {
	t      *testing.T
	dir    string
	in     *inbound
	handle func(interface{})
	mu     sync.Mutex
	steps  []string
}

func newRefusalRig(t *testing.T) *refusalRig {
	t.Helper()
	s, _, dir := newTestServer(t)
	r := &refusalRig{t: t, dir: dir, in: newInbound()}
	s.notify = func(text string) { r.note("push " + text) }
	s.exit = func(code int) {
		// What the mark holds at the exit is what every later start reads.
		st, off := platform.ReadOffMark(dir)
		r.note(fmt.Sprintf("exit %d, off %v, reason %q", code, off, st.Reason))
	}
	r.handle = eventHandler(s, nil, r.in, newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))
	return r
}

func (r *refusalRig) note(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, step)
}

func (r *refusalRig) record() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.steps...)
}

// drain waits until the inbound worker ran everything queued before this call.
func (r *refusalRig) drain() {
	r.t.Helper()
	done := make(chan struct{})
	r.in.put(func() { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		r.t.Fatal("the inbound worker never got to the end of its queue")
	}
}

// Each refusal turns the daemon off with its reason, behind the work already queued: the mark
// is on disk before the exit, one push names the reason, and the exit code is 0.
func TestLinkRefusalTurnsTheDaemonOff(t *testing.T) {
	rows := []struct {
		name   string
		event  interface{}
		reason platform.OffReason
		banFor time.Duration
	}{
		{"stream replaced", &events.StreamReplaced{}, platform.OffReplaced, 0},
		{"temporary ban with an end", &events.TemporaryBan{Code: events.TempBanBlockedByUsers, Expire: 2 * time.Hour}, platform.OffBanned, 2 * time.Hour},
		{"temporary ban with no end", &events.TemporaryBan{Code: events.TempBanBlockedByUsers}, platform.OffBanned, 0},
		{"client outdated", &events.ClientOutdated{}, platform.OffOutdated, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newRefusalRig(t)
			before := time.Now().Unix()
			r.in.put(func() { r.note("queued work") })
			r.handle(row.event)
			r.drain()
			after := time.Now().Unix()
			st, off := platform.ReadOffMark(r.dir)
			if !off || st.Reason != row.reason || st.Stopped.Unix() < before || st.Stopped.Unix() > after {
				t.Fatalf("mark = %+v, off %v; want %q stopped now", st, off, row.reason)
			}
			if row.banFor > 0 && st.Until.Sub(st.Stopped) != row.banFor || row.banFor == 0 && !st.Until.IsZero() {
				t.Fatalf("ban end = %v after the stop, want %v", st.Until.Sub(st.Stopped), row.banFor)
			}
			want := []string{
				"queued work",
				"push " + st.Line(st.Stopped),
				fmt.Sprintf("exit 0, off true, reason %q", row.reason),
			}
			if got := r.record(); !reflect.DeepEqual(got, want) {
				t.Fatalf("steps = %q\nwant %q", got, want)
			}
		})
	}
}

// A second refusal in the same run finds the daemon already stopping: no second push or exit.
func TestLinkRefusalStopsOnce(t *testing.T) {
	r := newRefusalRig(t)
	r.handle(&events.StreamReplaced{})
	r.handle(&events.ClientOutdated{})
	r.drain()
	steps := r.record()
	if len(steps) != 2 || !strings.HasPrefix(steps[0], "push ") || steps[1] != `exit 0, off true, reason "replaced"` {
		t.Fatalf("steps = %q, want one push and one exit for the first refusal", steps)
	}
}

// A mark that cannot be written still stops the daemon, and the push says a start may come back.
func TestLinkRefusalWithNoMarkSaysSo(t *testing.T) {
	r := newRefusalRig(t)
	if err := os.Chmod(r.dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(r.dir, 0700) })
	r.handle(&events.StreamReplaced{})
	r.drain()
	steps := r.record()
	if len(steps) != 2 || !strings.Contains(steps[0], "the off mark could not be written") || steps[1] != `exit 0, off false, reason ""` {
		t.Fatalf("steps = %q, want a push that names the failed mark, then exit 0", steps)
	}
}
