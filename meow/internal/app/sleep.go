package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/watching"
)

// Sleep prevention keeps the machine from going to sleep while at least one session is
// watched. It is opt-in, it uses the platform's own inhibitor, and it never touches the
// user's power settings: the inhibitor lives exactly as long as this daemon holds it, and
// the display is never kept awake.

// inhibitorStart starts the platform's sleep inhibitor for one state folder. A variable, so a
// test runs without starting a process.
var inhibitorStart = platform.StartIdleInhibitor

// sleepInhibitor holds one inhibitor for this daemon: it starts when the option is on and a
// session is watched, and stops after the last watched session goes. The watched count is
// what keeps the machine awake, never the daemon alone.
type sleepInhibitor struct {
	mu      sync.Mutex
	running func()
	detail  string
	// watched is the seam a test drives instead of starting real watchers.
	watched func() int
	logf    func(format string, args ...any)
	// now is the clock, a seam so a test can step past the wait after a failed start.
	now func() time.Time
	// failedAt is when the last start failed; the next try waits platform.StartRetry after it.
	failedAt time.Time
	// logged holds the start errors already reported since the last start that worked.
	logged map[string]bool
}

// newSleepInhibitor is the real one, reading the daemon's state folder.
func newSleepInhibitor(c *cli) *sleepInhibitor {
	return &sleepInhibitor{
		watched: func() int { return len(watching.WatchedSessions(&c.Env)) },
		logf:    func(format string, args ...any) { fmt.Fprintf(os.Stderr, "walkie: "+format+"\n", args...) },
		now:     time.Now,
	}
}

// reconcileDir is reconcile for one state folder, which is where the platform starter keeps
// its pid file.
func (s *sleepInhibitor) reconcileDir(dir string, enabled bool) {
	s.mu.Lock()
	// A helper that died on its own took its pid file with it. Forget it, so the tick
	// below starts a new one instead of trusting a process that is gone.
	if s.running != nil && !inhibitorAlive(dir) {
		// Stop it anyway: the pid file may have been removed while the helper still runs,
		// and a live one must never be left running untracked. A helper that already
		// exited gets no signal.
		s.running()
		s.running = nil
		s.detail = ""
	}
	want := enabled && s.watched() > 0
	waiting := !s.failedAt.IsZero() && s.now().Sub(s.failedAt) < platform.StartRetry
	needStart := want && s.running == nil && !waiting
	needStop := !want && s.running != nil
	stop := s.running
	s.mu.Unlock()
	switch {
	case needStart:
		upkeep.ReapStaleInhibitor(dir)
		started, platform, err := inhibitorStart(dir)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			// A tick repeats every few seconds; one line per distinct failure is enough.
			if !s.logged[err.Error()] {
				s.logf("sleep prevention is inactive: %v", err)
			}
			if s.logged == nil {
				s.logged = map[string]bool{}
			}
			s.logged[err.Error()] = true
			s.detail = err.Error()
			s.failedAt = s.now()
			return
		}
		s.running = started
		s.detail = platform
		s.failedAt = time.Time{}
		s.logged = nil
	case needStop:
		stop()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.running = nil
		s.detail = ""
	}
}

// inhibitorAlive says whether the helper this folder records is still running. The starter
// removes the pid file when its helper exits, so a missing file means a dead helper.
func inhibitorAlive(dir string) bool {
	if dir == "" {
		return false
	}
	pid := statedir.ReadPID(filepath.Join(dir, "sleep.pid"))
	return pid > 0 && statedir.ProcessAlive(pid)
}

// status is what a command prints.
func (s *sleepInhibitor) status() (active bool, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running != nil, s.detail
}

// sleepInhibitorArgs is the command and flags this platform uses, with no side effect, so the
// flags we promise (idle sleep only, never the display, never shutdown) can be checked.
var sleepInhibitorArgs = platform.IdleInhibitorArgs
