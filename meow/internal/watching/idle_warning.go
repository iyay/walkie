package watching

import (
	"context"
	"sync"
	"time"

	"walkie/internal/clienv"
)

// idleWarned remembers which idle window already got its warning, so the warning goes out
// once per window and not once per wait.
type idleWarned struct {
	mu  sync.Mutex
	end time.Time
	// grace is when a window whose stop went by unseen really stops: one warning time after
	// the late warning. Zero means the window got its warning in time.
	grace time.Time
	// shared says every wait of one watcher reads this memory. Only then can a grace be
	// given, since a fresh memory per call would warn and wait again for ever.
	shared bool
}

// WithIdleWarned gives every wait of one watcher the same memory of its warning.
func WithIdleWarned(ctx context.Context) context.Context {
	return context.WithValue(ctx, IdleWarnedKey{}, &idleWarned{shared: true})
}

// IdleWarnedFrom is that memory, or a fresh one for a caller that gave none, which then warns
// once per call.
func IdleWarnedFrom(ctx context.Context) *idleWarned {
	if w, ok := ctx.Value(IdleWarnedKey{}).(*idleWarned); ok {
		return w
	}
	return &idleWarned{}
}

// Once sends the idle warning unless the window, named by the time its stop is due, already
// got it. The send runs on the side, so it never holds up the caller.
func (w *idleWarned) Once(c *clienv.Env, n int, due time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.end.Equal(due) {
		return
	}
	w.end, w.grace = due, time.Time{}
	// A watcher that pauses on the idle stop loses nothing, so it gives no warning.
	if WaitsPaused(c, n) {
		return
	}
	go IdleWarn(c, n)
}

// StopAt is when the idle window named by due really stops. Call it once due has passed. A
// window whose stop went by with no warning, as when the machine slept through it, gets the
// warning now and one more warning time, once, so no watcher stops on idle unwarned.
func (w *idleWarned) StopAt(c *clienv.Env, n int, due, now time.Time) time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.end.Equal(due) {
		if w.grace.After(due) {
			return w.grace
		}
		return due
	}
	// A watcher that pauses on the idle stop loses nothing, so it gives no warning.
	if !w.shared || WaitsPaused(c, n) {
		return due
	}
	w.end, w.grace = due, now.Add(WatchWarnBefore)
	go IdleWarn(c, n)
	return w.grace
}

// IdleOver says whether the idle time has run out. On the way it sends the idle warning,
// once per window, when the stop is close. A watcher that retries uses it, since it never
// gets as far as a wait.
func IdleOver(c *clienv.Env, ctx context.Context, n int) bool {
	due := IdleSince(c, n).Add(WatchIdleAfter)
	now := clienv.RetryNow()
	if now.After(due) {
		return now.After(IdleWarnedFrom(ctx).StopAt(c, n, due, now))
	}
	if now.After(due.Add(-WatchWarnBefore)) {
		IdleWarnedFrom(ctx).Once(c, n, due)
	}
	return false
}
