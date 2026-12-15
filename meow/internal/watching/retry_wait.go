package watching

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
)

// Waits between two tries after a walkie-side failure: RetryWait first, doubled each time,
// never more than RetryWaitCap. They are variables so a test never waits for real.
var (
	RetryWait    = time.Second
	RetryWaitCap = time.Minute
)

// RetryAlarmAfter is how long failures in a row last before the user gets one emergency push.
var RetryAlarmAfter = 2 * time.Minute

// RetryPause is how the foreground watcher waits between two tries. A stop mark ends the
// pause early. A test replaces it.
var RetryPause = func(ctx context.Context, c *clienv.Env, n int, d time.Duration) {
	PauseUnlessStopped(c, ctx, n, d)
}

// WatchStartDaemon starts the daemon of the state folder and does not wait for it to answer.
// It goes through the lifecycle lock, so two watchers never start two daemons. A test
// replaces it.
var WatchStartDaemon = func(ctx context.Context, c *clienv.Env) error {
	l := platform.NewLifecycle(c.Dir)
	unlock, err := l.LockFile(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if l.Alive(ctx) {
		return nil
	}
	return l.Start(ctx)
}

// PauseUnlessStopped sleeps for d, and wakes early when the session's stop mark appears or
// the context ends, so a stop never waits out a long pause.
func PauseUnlessStopped(c *clienv.Env, ctx context.Context, n int, d time.Duration) {
	stopFile := filepath.Join(c.SessionDir(n), "stop")
	timer := time.NewTimer(d)
	defer timer.Stop()
	tick := time.NewTicker(WatchPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case <-tick.C:
			if _, err := os.Stat(stopFile); err == nil {
				return
			}
		}
	}
}

// RetryState is one run of failures in a row. A batch that reaches the daemon clears it.
type RetryState struct {
	// Delay is the pause before the next try.
	Delay time.Duration
	// Since is when the run began; the zero time means no run is going.
	Since time.Time
	// Alarmed says the emergency push of this run went out.
	Alarmed bool
	// StartTold says a failed daemon start of this run was told on stderr.
	StartTold bool
}

// Quiet is a copy of c with its output thrown away: a notice must never print where the agent
// reads the watcher's output.
func Quiet(c *clienv.Env) *clienv.Env {
	return &clienv.Env{Dir: c.Dir, In: c.In, Out: io.Discard, Err: io.Discard}
}

type reachedKey struct{}

// WithReached gives a batch the function to call when the daemon first answers it.
func WithReached(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, reachedKey{}, fn)
}

// ReachedFrom is that function, or one that does nothing when the caller gave none.
func ReachedFrom(ctx context.Context) func() {
	if fn, ok := ctx.Value(reachedKey{}).(func()); ok {
		return fn
	}
	return func() {}
}
