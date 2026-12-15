package watching

import (
	"fmt"
	"os"
	"syscall"
	"time"

	"walkie/internal/clienv"
)

// PausePoll is how often a paused watcher looks at its marks. A mark is a plain file stat, so
// this can be quick. A test makes it short.
var PausePoll = 200 * time.Millisecond

// OwnerPoll is how often a paused watcher asks whether its harness still runs. That check can
// start a ps process, so it runs far less often than the marks. A test makes it short.
var OwnerPoll = 10 * time.Second

// HoldPause makes this process the paused waiter of session n. The returned function lets go.
// A second waiter for the same session gets an error, so two never share one.
func HoldPause(c *clienv.Env, n int) (func(), error) {
	lock, err := os.OpenFile(clienv.PauseLockPath(c, n), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the pause lock: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("cannot take the pause lock: %v", err)
	}
	return func() {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		lock.Close()
	}, nil
}

// PauseResult is how a pause ended for the watcher.
type PauseResult int

const (
	// PauseSkipped means the watcher could not pause, so it ends the way it did before.
	PauseSkipped PauseResult = iota
	// PauseBack means the pause is over and the watcher waits for orders again.
	PauseBack
	// PauseQuiet means the watcher ends with nothing printed, so the agent is not woken.
	PauseQuiet
	// PauseRearm means a stream's time ran out while it was paused. The pause stays.
	PauseRearm
)

// lockTries and LockTryGap let a pause or a come-back wait out a check that holds a lock for
// a moment, like walkie ls or the daemon looking at pause.lock.
const (
	lockTries  = 10
	LockTryGap = 10 * time.Millisecond
)

// RetryLock runs take until it works or the tries run out, and returns its last result.
func RetryLock[T any](take func() (T, error)) (T, error) {
	var v T
	var err error
	for i := 0; i < lockTries; i++ {
		if v, err = take(); err == nil {
			return v, nil
		}
		time.Sleep(LockTryGap)
	}
	return v, err
}
