package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"walkie/internal/whatsapp"
)

// The errors whatsmeow gives when the app state no longer matches the server's (seen live on
// 2026-10-26), next to errors that a recovery cannot fix.
var (
	lthashErr = fmt.Errorf("failed to decode app state regular_high patches: failed to verify patch v73: %w", appstate.ErrMismatchingLTHash)
	conflict  = fmt.Errorf("%w (regular_high): <error code=\"409\" text=\"conflict\"/>", whatsmeow.ErrAppStateUpdate)
	serverErr = fmt.Errorf("%w (regular_low): <error code=\"500\" text=\"internal-server-error\"/>", whatsmeow.ErrAppStateUpdate)
	badReq    = fmt.Errorf("%w (regular_low): <error code=\"400\" text=\"bad-request\"/>", whatsmeow.ErrAppStateUpdate)
	plainErr  = errors.New("connection closed")
)

func TestNeedsRecovery(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{lthashErr, true},
		{conflict, true},
		{fmt.Errorf("%w (also, applying patches failed: %w)", conflict, lthashErr), true},
		{serverErr, false},
		{badReq, false},
		{plainErr, false},
		{errors.New(`text that says code="409" but is no app state error`), false},
		// A rate limit passes once the server's wait is over. Asking the phone would not help.
		{fmt.Errorf("failed to fetch app state after sending update: %w", fmt.Errorf("%w: not fetching regular_low until later", whatsmeow.ErrAppStateRateLimited)), false},
		{nil, false},
	} {
		if got := needsRecovery(c.err); got != c.want {
			t.Errorf("needsRecovery(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// stderrOf runs f and returns what it wrote to stderr.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	f()
	os.Stderr = old
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// versionIs stands for the local store, which holds version v of every collection.
func versionIs(v uint64) func(context.Context, appstate.WAPatchName) (uint64, error) {
	return func(context.Context, appstate.WAPatchName) (uint64, error) { return v, nil }
}

func TestSendWithRecovery(t *testing.T) {
	timedOut := errors.New("timed out")
	cases := []struct {
		name       string
		sends      []error
		recoverErr error
		want       error
		wantSends  int
		wantRecs   int
		// wantLog is the one stderr line the write leaves.
		wantLog string
	}{
		{"first send works", []error{nil}, nil, nil, 1, 0,
			"walkie: app state write regular_high base v7: ok"},
		{"broken state recovers and sends again", []error{lthashErr, nil}, nil, nil, 2, 1,
			"walkie: app state write regular_high base v7: ok after a phone recovery"},
		{"conflict recovers and sends again", []error{conflict, nil}, nil, nil, 2, 1,
			"walkie: app state write regular_high base v7: ok after a phone recovery"},
		{"still refused after recovery", []error{conflict, conflict}, nil, conflict, 2, 1,
			"walkie: app state write regular_high base v7: conflict after a phone recovery"},
		{"no recovery answer for a conflict", []error{conflict}, timedOut, conflict, 1, 1,
			"walkie: app state write regular_high base v7: no recovery answer"},
		{"no recovery answer for broken state", []error{lthashErr}, timedOut, lthashErr, 1, 1,
			"walkie: app state write regular_high base v7: no recovery answer"},
		{"server error asks for no recovery", []error{serverErr}, nil, serverErr, 1, 0,
			`walkie: app state write regular_high base v7: error: server returned error updating app state (regular_low): <error code="500" text="internal-server-error"/>`},
		{"plain error asks for no recovery", []error{plainErr}, nil, plainErr, 1, 0,
			"walkie: app state write regular_high base v7: error: connection closed"},
		// The fake is the gate here: it says the collection still waits, so the phone is not asked.
		{"a collection that waits gets no recovery", []error{conflict}, recoveryWaits{until: waitsUntil}, conflict, 1, 1,
			"walkie: app state write regular_high base v7: no recovery answer, next ask after 14:35"},
	}
	for _, c := range cases {
		sends, recs := 0, 0
		send := func() error { err := c.sends[sends]; sends++; return err }
		rec := func(context.Context, appstate.WAPatchName) error { recs++; return c.recoverErr }
		var got error
		log := stderrOf(t, func() {
			got = sendWithRecovery(withRecoveryBudget(context.Background()), appstate.WAPatchRegularHigh, send, rec, versionIs(7), noFill)
		})
		if !errors.Is(got, c.want) || (c.want == nil) != (got == nil) || sends != c.wantSends || recs != c.wantRecs {
			t.Errorf("%s: err=%v sends=%d recoveries=%d", c.name, got, sends, recs)
		}
		if strings.TrimSpace(log) != c.wantLog {
			t.Errorf("%s: logged %q, want %q", c.name, log, c.wantLog)
		}
	}
}

// Every app state write leaves one line with the collection, the local version it was based on
// and how it ended, so the next broken collection can be tied to the write that broke it.
func TestAppStateWriteLogLine(t *testing.T) {
	timedOut := errors.New("timed out")
	storeErr := errors.New("database is locked")
	both := fmt.Errorf("%w (also, applying patches failed: %w)", conflict, lthashErr)
	long := errors.New(strings.Repeat("x", 130))
	wide := errors.New(strings.Repeat("é", 125))
	cases := []struct {
		name       string
		version    func(context.Context, appstate.WAPatchName) (uint64, error)
		sends      []error
		recoverErr error
		want       error
		wantLine   string
	}{
		{"ok", versionIs(10678), []error{nil}, nil, nil,
			"walkie: app state write regular_low base v10678: ok"},
		{"ok after a phone recovery", versionIs(3), []error{conflict, nil}, nil, nil,
			"walkie: app state write regular_low base v3: ok after a phone recovery"},
		{"conflict after a phone recovery", versionIs(3), []error{conflict, conflict}, nil, conflict,
			"walkie: app state write regular_low base v3: conflict after a phone recovery"},
		{"mismatching hash after a phone recovery", versionIs(3), []error{lthashErr, lthashErr}, nil, lthashErr,
			"walkie: app state write regular_low base v3: mismatching hash after a phone recovery"},
		{"other error after a phone recovery", versionIs(3), []error{conflict, plainErr}, nil, plainErr,
			"walkie: app state write regular_low base v3: error: connection closed after a phone recovery"},
		// The server said 409 first; the bad hash came from the patches fetched after it.
		{"a conflict that also failed to apply", versionIs(3), []error{conflict, both}, nil, both,
			"walkie: app state write regular_low base v3: conflict after a phone recovery"},
		{"no recovery answer", versionIs(3), []error{lthashErr}, timedOut, lthashErr,
			"walkie: app state write regular_low base v3: no recovery answer"},
		{"no recovery answer while the collection waits", versionIs(3), []error{lthashErr}, recoveryWaits{until: waitsUntil}, lthashErr,
			"walkie: app state write regular_low base v3: no recovery answer, next ask after 14:35"},
		{"base unknown, the write still goes", func(context.Context, appstate.WAPatchName) (uint64, error) { return 9, storeErr },
			[]error{nil}, nil, nil, "walkie: app state write regular_low base unknown: ok"},
		{"only the first line of an error", versionIs(5), []error{errors.New("send failed\nsecond line")}, nil, nil,
			"walkie: app state write regular_low base v5: error: send failed"},
		{"no chat id in an error", versionIs(5), []error{errors.New("send to 12345-678@g.us failed")}, nil, nil,
			"walkie: app state write regular_low base v5: error: send to"},
		{"an error that starts with a chat id", versionIs(5), []error{errors.New("12345@s.whatsapp.net: gone")}, nil, nil,
			"walkie: app state write regular_low base v5: error:"},
		{"a long error is cut at 120 characters", versionIs(5), []error{long}, nil, nil,
			"walkie: app state write regular_low base v5: error: " + strings.Repeat("x", 120)},
		{"a wide error is cut at 120 letters", versionIs(5), []error{wide}, nil, nil,
			"walkie: app state write regular_low base v5: error: " + strings.Repeat("é", 120)},
		{"an empty error", versionIs(5), []error{errors.New("")}, nil, nil,
			"walkie: app state write regular_low base v5: error:"},
	}
	for _, c := range cases {
		// Errors that are not the expected kind still come back as they were sent.
		if c.want == nil && c.sends[len(c.sends)-1] != nil {
			c.want = c.sends[len(c.sends)-1]
		}
		sends := 0
		send := func() error { err := c.sends[sends]; sends++; return err }
		rec := func(context.Context, appstate.WAPatchName) error { return c.recoverErr }
		var got error
		log := stderrOf(t, func() {
			got = sendWithRecovery(withRecoveryBudget(context.Background()), appstate.WAPatchRegularLow, send, rec, c.version, noFill)
		})
		if got != c.want || sends != len(c.sends) {
			t.Errorf("%s: err=%v sends=%d", c.name, got, sends)
		}
		if log != c.wantLine+"\n" {
			t.Errorf("%s: logged %q, want %q", c.name, log, c.wantLine)
		}
	}
}

// A write that is refused at once, because an earlier write of its collection failed in the
// same request, still leaves its own line.
func TestAppStateWriteLogLineForASkippedWrite(t *testing.T) {
	ctx := withRecoveryBudget(context.Background())
	noAnswer := func(context.Context, appstate.WAPatchName) error { return errors.New("timed out") }
	log := stderrOf(t, func() {
		sendWithRecovery(ctx, appstate.WAPatchRegularLow, func() error { return conflict }, noAnswer, versionIs(4), noFill)
		sendWithRecovery(ctx, appstate.WAPatchRegularLow, func() error { return nil }, noAnswer, versionIs(4), noFill)
	})
	want := "walkie: app state write regular_low base v4: no recovery answer\n" +
		"walkie: app state write regular_low base v4: skipped, the collection failed earlier in this request\n"
	if log != want {
		t.Fatalf("logged %q, want %q", log, want)
	}
}

// One request asks for each collection's recovery at most once: deleteleft over 17 groups on a
// broken collection must not wait 17 times.
func TestRecoveryBudgetIsOncePerCollection(t *testing.T) {
	ctx := withRecoveryBudget(context.Background())
	recs := map[appstate.WAPatchName]int{}
	counting := func(_ context.Context, name appstate.WAPatchName) error { recs[name]++; return errors.New("timed out") }
	sends := 0
	broken := func() error { sends++; return lthashErr }
	stderrOf(t, func() {
		for range 3 {
			if err := sendWithRecovery(ctx, appstate.WAPatchRegularHigh, broken, counting, versionIs(1), noFill); !errors.Is(err, lthashErr) {
				t.Errorf("err %v", err)
			}
		}
		// Another collection in the same request still gets its own try.
		sendWithRecovery(ctx, appstate.WAPatchRegularLow, func() error { return conflict }, counting, versionIs(1), noFill)
	})
	if recs[appstate.WAPatchRegularHigh] != 1 || recs[appstate.WAPatchRegularLow] != 1 {
		t.Fatalf("recoveries %v", recs)
	}
	// After a failed recovery, later sends for that collection fail at once, without sending.
	if sends != 1 {
		t.Fatalf("sends after a failed recovery: %d", sends)
	}

	// After a good recovery a later refusal asks for no second one.
	ctx = withRecoveryBudget(context.Background())
	n := 0
	ok := func(context.Context, appstate.WAPatchName) error { n++; return nil }
	sendWithRecovery(ctx, appstate.WAPatchRegularHigh, func() error { return conflict }, ok, versionIs(1), noFill)
	sendWithRecovery(ctx, appstate.WAPatchRegularHigh, func() error { return conflict }, ok, versionIs(1), noFill)
	if n != 1 {
		t.Fatalf("recoveries after a good one: %d", n)
	}

	// A new request has a new budget.
	ctx = withRecoveryBudget(context.Background())
	sendWithRecovery(ctx, appstate.WAPatchRegularHigh, func() error { return conflict }, ok, versionIs(1), noFill)
	if n != 2 {
		t.Fatalf("a new request got no recovery: %d", n)
	}
}

// noFill stands for the fill in tests where the local version is never 0, so it must never run.
func noFill(context.Context, appstate.WAPatchName) error {
	panic("a fill ran for a collection that is not empty")
}

// A collection whose local copy is empty is filled from the server copy and the write goes once
// more, without asking the phone. Any other version, or one that cannot be read, asks the phone
// as before.
func TestSendWithRecoveryFillsAnEmptyCollection(t *testing.T) {
	unreadable := func(context.Context, appstate.WAPatchName) (uint64, error) {
		return 0, errors.New("invalid saved app state version 0")
	}
	cases := []struct {
		name      string
		version   func(context.Context, appstate.WAPatchName) (uint64, error)
		sends     []error
		fillErr   error
		want      error
		wantFills int
		wantRecs  int
		wantLine  string
	}{
		{"a conflict on an empty collection fills and sends again", versionIs(0), []error{conflict, nil}, nil, nil, 1, 0,
			"walkie: app state write regular_low base v0: ok after a fill from the server"},
		{"a broken hash on an empty collection fills too", versionIs(0), []error{lthashErr, nil}, nil, nil, 1, 0,
			"walkie: app state write regular_low base v0: ok after a fill from the server"},
		{"still refused after a fill", versionIs(0), []error{conflict, conflict}, nil, conflict, 1, 0,
			"walkie: app state write regular_low base v0: conflict after a fill from the server"},
		{"other error after a fill", versionIs(0), []error{conflict, plainErr}, nil, plainErr, 1, 0,
			"walkie: app state write regular_low base v0: error: connection closed after a fill from the server"},
		{"a fill the server copy refuses", versionIs(0), []error{conflict}, whatsapp.ErrFillPatchRefused, conflict, 1, 0,
			"walkie: app state write regular_low base v0: no fill, patch refused"},
		{"a fill with a key missing", versionIs(0), []error{conflict}, whatsapp.ErrFillKeyMissing, conflict, 1, 0,
			"walkie: app state write regular_low base v0: no fill, key missing"},
		{"a fill the server rate limits", versionIs(0), []error{conflict}, whatsapp.ErrFillRateLimited, conflict, 1, 0,
			"walkie: app state write regular_low base v0: no fill, rate limited"},
		{"a fill the store refuses", versionIs(0), []error{conflict}, whatsapp.ErrFillStore, conflict, 1, 0,
			"walkie: app state write regular_low base v0: no fill, store failed"},
		{"a fill that finds the collection filled meanwhile", versionIs(0), []error{conflict}, whatsapp.ErrFillNoLongerEmpty, conflict, 1, 0,
			"walkie: app state write regular_low base v0: no fill, no longer empty"},
		{"a fill whose time ran out", versionIs(0), []error{conflict}, whatsapp.ErrFillTimedOut, conflict, 1, 0,
			"walkie: app state write regular_low base v0: no fill, timed out"},
		// Server text never reaches the line, only a fixed word.
		{"a fill with an odd error", versionIs(0), []error{conflict}, errors.New("odd 12345@g.us"), conflict, 1, 0,
			"walkie: app state write regular_low base v0: no fill, other"},
		{"a fill that failed earlier in the run asks the phone", versionIs(0), []error{conflict, nil}, whatsapp.ErrFillTriedBefore, nil, 1, 1,
			"walkie: app state write regular_low base v0: ok after a phone recovery"},
		{"a collection above 0 asks the phone and never fills", versionIs(4), []error{conflict, nil}, nil, nil, 0, 1,
			"walkie: app state write regular_low base v4: ok after a phone recovery"},
		{"a version that cannot be read asks the phone", unreadable, []error{conflict, nil}, nil, nil, 0, 1,
			"walkie: app state write regular_low base unknown: ok after a phone recovery"},
		{"an empty collection whose write works needs no fill", versionIs(0), []error{nil}, nil, nil, 0, 0,
			"walkie: app state write regular_low base v0: ok"},
		{"a server error on an empty collection needs no fill", versionIs(0), []error{serverErr}, nil, serverErr, 0, 0,
			`walkie: app state write regular_low base v0: error: server returned error updating app state (regular_low): <error code="500" text="internal-server-error"/>`},
	}
	for _, c := range cases {
		sends, fills, recs := 0, 0, 0
		send := func() error { err := c.sends[sends]; sends++; return err }
		rec := func(context.Context, appstate.WAPatchName) error { recs++; return nil }
		fill := func(context.Context, appstate.WAPatchName) error { fills++; return c.fillErr }
		var got error
		log := stderrOf(t, func() {
			got = sendWithRecovery(withRecoveryBudget(context.Background()), appstate.WAPatchRegularLow, send, rec, c.version, fill)
		})
		if got != c.want || sends != len(c.sends) || fills != c.wantFills || recs != c.wantRecs {
			t.Errorf("%s: err=%v sends=%d fills=%d recoveries=%d", c.name, got, sends, fills, recs)
		}
		if log != c.wantLine+"\n" {
			t.Errorf("%s: logged %q, want %q", c.name, log, c.wantLine)
		}
	}
}

// A request fills a collection at most once, like it asks the phone at most once.
func TestSendWithRecoveryFillsOncePerRequest(t *testing.T) {
	noAsk := func(context.Context, appstate.WAPatchName) error { t.Error("the phone was asked"); return nil }
	ctx := withRecoveryBudget(context.Background())
	fills := 0
	failing := func(context.Context, appstate.WAPatchName) error { fills++; return whatsapp.ErrFillPatchRefused }
	sends := 0
	refused := func() error { sends++; return conflict }
	stderrOf(t, func() {
		for range 3 {
			if err := sendWithRecovery(ctx, appstate.WAPatchRegularLow, refused, noAsk, versionIs(0), failing); err != conflict {
				t.Errorf("err %v", err)
			}
		}
	})
	if fills != 1 || sends != 1 {
		t.Fatalf("after a failed fill: fills %d, sends %d", fills, sends)
	}

	ctx = withRecoveryBudget(context.Background())
	fills = 0
	good := func(context.Context, appstate.WAPatchName) error { fills++; return nil }
	stderrOf(t, func() {
		sendWithRecovery(ctx, appstate.WAPatchRegularLow, func() error { return conflict }, noAsk, versionIs(0), good)
		sendWithRecovery(ctx, appstate.WAPatchRegularLow, func() error { return conflict }, noAsk, versionIs(0), good)
	})
	if fills != 1 {
		t.Fatalf("fills after a good one: %d", fills)
	}
}

// A fill that failed is not tried again in this daemon run: later writes of that collection
// ask the phone. A fill cut short by the end of its request is no verdict on the server copy,
// so a later write may fill again. Each write here is its own request.
func TestSendWithRecoveryDoesNotFillAgainAfterAFailure(t *testing.T) {
	marks := whatsapp.NewFillMarks()
	tries := map[appstate.WAPatchName]int{}
	var result error
	fill := func(ctx context.Context, name appstate.WAPatchName) error {
		return marks.Once(ctx, name, func(context.Context) error { tries[name]++; return result })
	}
	recs := 0
	rec := func(context.Context, appstate.WAPatchName) error { recs++; return errors.New("timed out") }
	write := func(ctx context.Context, name appstate.WAPatchName) string {
		return strings.TrimSpace(stderrOf(t, func() {
			sendWithRecovery(withRecoveryBudget(ctx), name, func() error { return conflict }, rec, versionIs(0), fill)
		}))
	}
	low, high := appstate.WAPatchRegularLow, appstate.WAPatchRegularHigh

	result = whatsapp.ErrFillFetch
	if got := write(ended(context.Background()), low); got != "walkie: app state write regular_low base v0: no fill, timed out" {
		t.Fatalf("a fill cut short: %q", got)
	}
	if got := write(context.Background(), low); got != "walkie: app state write regular_low base v0: no fill, fetch failed" || tries[low] != 2 {
		t.Fatalf("after a fill cut short, tries %d: %q", tries[low], got)
	}
	if got := write(context.Background(), low); got != "walkie: app state write regular_low base v0: no recovery answer" || tries[low] != 2 || recs != 1 {
		t.Fatalf("after a failed fill, tries %d, phone asks %d: %q", tries[low], recs, got)
	}
	// Another collection is not held back by the first one's failure.
	result = nil
	if got := write(context.Background(), high); got != "walkie: app state write regular_high base v0: conflict after a fill from the server" || tries[high] != 1 {
		t.Fatalf("other collection, tries %d: %q", tries[high], got)
	}
}

// waitsUntil is the next allowed ask in rows where a collection still waits. It is in local
// time, the time the log line shows.
var waitsUntil = time.Date(2026, 11, 26, 14, 35, 0, 0, time.Local)

// fakePhone stands for the phone behind a recoveries. tries counts every try to send a request,
// asks the ones that went out. A silent phone never answers, and the wait for it ends at once
// instead of after 15 s.
type fakePhone struct {
	r       *recoveries
	tries   int
	asks    int
	answers bool
	sendErr error
}

func (p *fakePhone) request(name appstate.WAPatchName) func() error {
	return func() error {
		p.tries++
		if p.sendErr != nil {
			return p.sendErr
		}
		p.asks++
		if p.answers {
			p.r.done(name)
		}
		return nil
	}
}

// ended is a context whose wait is already over, so a silent phone counts as no answer.
func ended(ctx context.Context) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

// write is one write from a new request, the way the five write callers ask for a recovery.
func (p *fakePhone) write(t *testing.T, name appstate.WAPatchName) (string, error) {
	t.Helper()
	ask := func(ctx context.Context, n appstate.WAPatchName) error { return p.r.ask(ended(ctx), n, p.request(n)) }
	var err error
	log := stderrOf(t, func() {
		err = sendWithRecovery(withRecoveryBudget(context.Background()), name, func() error { return conflict }, ask, versionIs(2), noFill)
	})
	return strings.TrimSpace(log), err
}

// daemonRecover is the daemon request recover, which asks whatever the wait says.
func (p *fakePhone) daemonRecover(name appstate.WAPatchName) error {
	return p.r.wait(ended(context.Background()), name, p.request(name))
}

// A collection the phone left unanswered waits before a write asks again: 5 minutes, 30
// minutes, 2 hours, then 6 hours for every later ask. Each new write comes from a new request,
// so the request budget does not hide a second ask.
func TestRecoveriesWaitBetweenAsks(t *testing.T) {
	high, low := appstate.WAPatchRegularHigh, appstate.WAPatchRegularLow
	clock := time.Date(2026, 11, 26, 9, 0, 0, 0, time.Local)
	r := newRecoveries()
	r.now = func() time.Time { return clock }
	p := &fakePhone{r: r}

	if log, err := p.write(t, high); !errors.Is(err, conflict) || p.asks != 1 || log != "walkie: app state write regular_high base v2: no recovery answer" {
		t.Fatalf("first write: err=%v asks=%d log=%q", err, p.asks, log)
	}
	// A second write right away, from a new request, does not ask.
	if _, err := p.write(t, high); !errors.Is(err, conflict) || p.asks != 1 {
		t.Fatalf("second write inside the wait: err=%v asks=%d", err, p.asks)
	}
	missed := clock
	for i, step := range []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour, 6 * time.Hour} {
		next := missed.Add(step)
		clock = next.Add(-time.Second)
		log, err := p.write(t, high)
		want := "walkie: app state write regular_high base v2: no recovery answer, next ask after " + next.Format("15:04")
		if !errors.Is(err, conflict) || p.asks != i+1 || log != want {
			t.Fatalf("step %d, one second early: err=%v asks=%d log=%q, want %q", i, err, p.asks, log, want)
		}
		clock = next
		if _, err := p.write(t, high); !errors.Is(err, conflict) || p.asks != i+2 {
			t.Fatalf("step %d, on time: err=%v asks=%d", i, err, p.asks)
		}
		missed = clock
	}

	// One collection waiting never holds back another.
	before := p.asks
	if p.write(t, low); p.asks != before+1 {
		t.Fatalf("regular_low was held back by regular_high: asks=%d", p.asks)
	}

	// An answer that comes after the 15 s wait still counts: the next write asks at once, and
	// a later silence starts again from the first step.
	r.done(high)
	before = p.asks
	if p.write(t, high); p.asks != before+1 {
		t.Fatalf("a late answer did not clear the wait: asks=%d", p.asks)
	}
	clock = clock.Add(5 * time.Minute)
	if p.write(t, high); p.asks != before+2 {
		t.Fatalf("after a late answer the wait did not start at 5 minutes: asks=%d", p.asks)
	}

	// The daemon request recover asks during a wait (the 30 minute one), and its silence grows
	// the wait to 2 hours.
	if err := p.daemonRecover(high); err == nil || p.asks != before+3 {
		t.Fatalf("recover during a wait: err=%v asks=%d", err, p.asks)
	}
	clock = clock.Add(30 * time.Minute)
	if p.write(t, high); p.asks != before+3 {
		t.Fatalf("recover without an answer did not grow the wait: asks=%d", p.asks)
	}
	// An answered recover clears the wait.
	p.answers = true
	if err := p.daemonRecover(high); err != nil || p.asks != before+4 {
		t.Fatalf("answered recover: err=%v asks=%d", err, p.asks)
	}
	if log, err := p.write(t, high); !errors.Is(err, conflict) || p.asks != before+5 || log != "walkie: app state write regular_high base v2: conflict after a phone recovery" {
		t.Fatalf("an answer did not clear the wait: err=%v asks=%d log=%q", err, p.asks, log)
	}

	// A request that could not be sent is not a silent phone: it starts no wait, so the next
	// write tries again at once.
	failing := &fakePhone{r: newRecoveries(), sendErr: plainErr}
	failing.r.now = r.now
	failing.write(t, high)
	failing.write(t, high)
	if failing.tries != 2 || failing.asks != 0 {
		t.Fatalf("a failed send started a wait: tries=%d asks=%d", failing.tries, failing.asks)
	}
}

// Recover waits for the phone's answer for its own collection, at most until the context ends.
func TestRecoveriesWaitForTheirCollection(t *testing.T) {
	r := newRecoveries()
	got := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		got <- r.wait(ctx, appstate.WAPatchRegularHigh, func() error { return nil })
	}()
	time.Sleep(50 * time.Millisecond)
	r.done(appstate.WAPatchRegularLow) // another collection does not end the wait
	select {
	case err := <-got:
		t.Fatalf("wait ended on another collection: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	r.done(appstate.WAPatchRegularHigh)
	if err := <-got; err != nil {
		t.Fatalf("wait: %v", err)
	}

	// No answer: the wait ends with the context.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := r.wait(ctx, appstate.WAPatchRegularLow, func() error { return nil }); err == nil {
		t.Fatal("wait without an answer did not fail")
	}
	// A request that cannot be sent fails at once.
	if err := r.wait(context.Background(), appstate.WAPatchRegularLow, func() error { return plainErr }); !errors.Is(err, plainErr) {
		t.Fatalf("failed request: %v", err)
	}
}

// The event handler hands messages to one worker, so it never waits for the server lock that a
// request holds through a recovery wait, and messages keep their order.
func TestInboundNeverBlocksTheHandler(t *testing.T) {
	var mu sync.Mutex
	in := newInbound()
	var got []int
	mu.Lock() // a request holds the lock, waiting for a recovery
	start := time.Now()
	for i := 1; i <= 3; i++ {
		in.put(func() { mu.Lock(); got = append(got, i); mu.Unlock() })
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("handing over a message waited %v for the lock", d)
	}
	mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(got) != "[1 2 3]" {
		t.Fatalf("messages handled %v, want in arrival order", got)
	}
}
