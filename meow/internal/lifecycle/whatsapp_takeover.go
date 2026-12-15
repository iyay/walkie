package lifecycle

import (
	"sync"
	"time"

	"walkie/internal/wsops"
)

// TakeoverJob is one takeover under way: the claim it waits on, and the stop of its timer.
type TakeoverJob struct {
	Token string
	Stop  func()
}

// takeoverTime is how long a takeover may take from its launch to the move. After it, the
// group hears the takeover did not finish, and the old agent stays as it was.
const takeoverTime = 3 * time.Minute

// TakeoverTimer runs f once d has passed and returns a stop. A test replaces it, so no test
// waits three minutes.
var TakeoverTimer = func(d time.Duration, f func()) func() {
	t := time.AfterFunc(d, f)
	return func() { t.Stop() }
}

// Takeovers holds the sessions a /takeover is moving now, each with its claim token. Its own
// lock guards the map. The zero value is ready to use.
type Takeovers struct {
	mu   sync.Mutex
	jobs map[int]*TakeoverJob
}

// Register marks a takeover of session n running on the claim token, with no clock yet.
func (t *Takeovers) Register(n int, token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.jobs == nil {
		t.jobs = map[int]*TakeoverJob{}
	}
	t.jobs[n] = &TakeoverJob{Token: token}
}

// StartClock starts the clock of the takeover that runs on claim. When it runs out first, the
// takeover ends, so its claim gets no stop any more, and timedOut tells the chat it was asked
// in that it did not finish.
func (t *Takeovers) StartClock(claim wsops.TakeoverClaim, timedOut func()) {
	stop := TakeoverTimer(takeoverTime, func() {
		if t.End(claim.Session, claim.Token) {
			timedOut()
		}
	})
	t.mu.Lock()
	defer t.mu.Unlock()
	if run := t.jobs[claim.Session]; run != nil && run.Token == claim.Token {
		run.Stop = stop
		return
	}
	// It ended before its clock could start, so the clock is not needed.
	stop()
}

// Token is the claim token of the takeover of session n under way, empty with none.
func (t *Takeovers) Token(n int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if run := t.jobs[n]; run != nil {
		return run.Token
	}
	return ""
}

// End ends the takeover of session n that waits on token, and says whether it was still
// running. A token of another takeover changes nothing.
func (t *Takeovers) End(n int, token string) bool {
	t.mu.Lock()
	run := t.jobs[n]
	if run == nil || run.Token != token {
		t.mu.Unlock()
		return false
	}
	delete(t.jobs, n)
	stop := run.Stop
	t.mu.Unlock()
	if stop != nil {
		stop()
	}
	return true
}

// Running says whether a /takeover of session n is under way.
func (t *Takeovers) Running(n int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.jobs[n] != nil
}

// Mark records a /takeover of session n as running with no clock, as a test sets up a
// takeover already under way.
func (t *Takeovers) Mark(n int, on bool) {
	if !on {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.jobs == nil {
		t.jobs = map[int]*TakeoverJob{}
	}
	t.jobs[n] = &TakeoverJob{}
}
