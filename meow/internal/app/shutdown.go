package app

import (
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// exitBudget is how long a daemon exit may wait for work in flight. Every wait shares it, so
// no exit is held up for longer.
const exitBudget = 4 * time.Second

// daemonExit is the one way the daemon ends. Every way in (a stop signal, the pairing expiry,
// the wrong account, the logout, the quit request and an error return) goes through it, so
// none can leave the lid hold or the sleep inhibitor behind, and none drops a message that is
// still waiting for the inbound worker.
type daemonExit struct {
	budget time.Duration
	// closeIntake stops new requests: it closes the listener and the quit channel.
	closeIntake func()
	in          *inbound
	posts       *sync.WaitGroup
	// cleanup runs in order once the waiting is done.
	cleanup []func()
	exit    func(int)
	once    sync.Once
	// exiting says a quit owns the exit, so its code is the one the process ends with.
	exiting atomic.Bool
}

// stop does everything an exit does except the exit itself. fromWorker says the caller is the
// inbound worker, which then cannot be waited for.
func (d *daemonExit) stop(fromWorker bool) {
	d.once.Do(func() {
		d.closeIntake()
		deadline := time.Now().Add(d.budget)
		d.in.finish(deadline, fromWorker)
		waitUntil(d.posts, deadline)
		for _, step := range d.cleanup {
			step()
		}
	})
}

// waitUntil waits for wg, but never past deadline: a push that hangs must not keep the daemon
// up.
func waitUntil(wg *sync.WaitGroup, deadline time.Time) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// quit stops and then exits with code.
func (d *daemonExit) quit(code int, fromWorker bool) {
	d.exiting.Store(true)
	d.stop(fromWorker)
	d.exit(code)
}

// afterServe is the quit return and the error returns of the daemon: the cleanup runs, and the
// caller still turns the result into the exit code, as before.
func (d *daemonExit) afterServe(err error) error {
	d.stop(false)
	if d.exiting.Load() {
		// The quit closed the listener, which is why serve returned. Returning now would let
		// the daemon end with 0 before the quit ends it with its own code, and launchd would
		// not start it again after a logout. The quit ends the process.
		select {}
	}
	return err
}

// wireExits hooks the ways the daemon can end to d. The server's exit runs on the inbound
// worker (the wrong-account and logout exits). A stop signal comes from outside it.
func wireExits(s *server, d *daemonExit, signals <-chan os.Signal) {
	s.exit = func(code int) { d.quit(code, true) }
	go func() {
		<-signals
		d.quit(1, false)
	}()
}

// watchPairing ends the daemon when a pairing code runs out before the phone used it. The
// login socket closes after a few minutes, so launchd then starts a fresh daemon with a fresh
// code.
func (d *daemonExit) watchPairing(paired <-chan struct{}, expired <-chan time.Time, onPaired, onExpired func()) {
	go func() {
		select {
		case <-paired:
			onPaired()
		case <-expired:
			onExpired()
			d.quit(1, false)
		}
	}()
}
