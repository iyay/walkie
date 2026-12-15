package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"walkie/internal/push"
	"walkie/internal/statedir"
)

// The lid hold keeps a Mac awake with its lid closed, but only on the charger while a
// session is watched. caffeinate cannot do that, so walkie turns on the system setting
// disablesleep through a sudoers rule, and turns it off again as soon as it is not needed.

// LidHeldFile is the record that walkie set disablesleep. Only a value walkie set is ever
// cleared, so a user's own setting is never undone.
const LidHeldFile = "sleep-lid.held"

// LidReasonFile holds one line saying whether the lid is held and why not. A command that
// runs apart from the daemon reads it, since only the daemon knows these facts.
const LidReasonFile = "sleep-lid.reason"

// LidNotWanted is the reason line for a hold the caller does not want. Reconcile is told
// only that, so walkie sleep status works out which part is missing.
const LidNotWanted = "not held: not wanted"

// LidGrace is how long no watched session must last before the hold ends. A watcher that
// exits on each reply and is started again leaves a gap of a few seconds; the hold rides
// through it instead of turning disablesleep off and on for every reply.
const LidGrace = time.Minute

// LidPowerTTL is how long a power source reading is trusted while the pslog child is down.
// Reading it less often keeps the daemon light; only then may the Mac stay awake this long
// after the charger is pulled.
const LidPowerTTL = 5 * time.Minute

// LidSupported is false off macOS, where the lid hold does nothing and runs no command.
var LidSupported = runtime.GOOS == "darwin"

// LidPowerSource returns what pmset says about the power source. A variable, so a test
// never reads the machine it runs on.
var LidPowerSource = func() (string, error) {
	out, err := exec.Command("pmset", "-g", "batt").Output()
	return string(out), err
}

// LidPmset turns disablesleep on (1) or off (0) through the sudoers rule. -n makes sudo fail
// at once instead of asking for a password nobody is there to type. A variable, so a test
// never changes a power setting.
var LidPmset = func(value int) error {
	args, err := LidPmsetArgs(value)
	if err != nil {
		return err
	}
	if out, err := exec.Command("sudo", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// LidPmsetArgs is the exact sudo command line. The sudoers rule allows only these words, so
// any other value is refused here before sudo is asked.
func LidPmsetArgs(value int) ([]string, error) {
	if value != 0 && value != 1 {
		return nil, fmt.Errorf("disablesleep must be 0 or 1, not %d", value)
	}
	return []string{"-n", "/usr/bin/pmset", "-a", "disablesleep", fmt.Sprint(value)}, nil
}

// LidSleepDisabled says whether disablesleep is on right now, whoever set it. A variable, so
// a test never reads the machine it runs on.
var LidSleepDisabled = func() (bool, error) {
	out, err := exec.Command("pmset", "-g").Output()
	if err != nil {
		return false, err
	}
	return SleepDisabledIn(string(out)), nil
}

// SleepDisabledIn reads the SleepDisabled line of pmset -g. macOS leaves the line out while
// the setting is off.
func SleepDisabledIn(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "SleepDisabled" {
			return fields[1] == "1"
		}
	}
	return false
}

// LidPush tells the phone the lid hold ended. It goes to the topic even while a session's
// pushes are off, since a Mac about to sleep is worth knowing about. A variable, so a test
// sends nothing.
var LidPush = func(dir, text string) error { return push.Ntfy(dir, "walkie", text, "", true) }

// LidHolder decides the lid hold on every sleep tick.
type LidHolder struct {
	// mu keeps the daemon's last call at stop from running between the steps of a tick, and
	// guards the fields the pslog child's goroutine writes.
	mu sync.Mutex
	// Now is the clock, a seam so a test can step past the power cache and the retry wait.
	Now  func() time.Time
	Logf func(format string, args ...any)
	// ReadAt is when the power source was last read; the zero time means never.
	ReadAt time.Time
	// onAC is the cached answer of that read.
	onAC bool
	// failedAt is when the last sudo call failed; the next try waits StartRetry after it.
	failedAt time.Time
	// failure is that call's error, kept for the reason file while the wait runs.
	failure error
	// logged holds the sudo errors already reported since the last call that worked.
	logged map[string]bool
	// child stops the running pslog child; nil while none runs.
	child func()
	// childID tells a running child's exit apart from one already stopped.
	childID int
	// childDownAt is when the last child died or failed to start; the next start waits.
	childDownAt time.Time
	// Pulled is set by a pslog line that found the charger gone, for the next tick's push.
	Pulled bool
	// unwantedSince is when the caller first stopped wanting the hold; zero while it wants it.
	unwantedSince time.Time
}

// NewLidHolder is the real one, logging to the daemon's error output.
func NewLidHolder() *LidHolder {
	return &LidHolder{
		Now:  time.Now,
		Logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, "walkie: "+format+"\n", args...) },
	}
}

// Reconcile holds or releases the lid for one state folder. want is the caller's part: sleep
// is on, the lid switch is on, and at least one session is watched.
func (h *LidHolder) Reconcile(dir string, want bool) {
	if !LidSupported {
		return
	}
	text := h.reconcileLocked(dir, want)
	if text == "" {
		return
	}
	// The phone hears it before the clear, so the user can plug back in or stay near. The
	// push can wait for its whole timeout, so it goes out with h.mu let go. Otherwise
	// lid.Stop at shutdown would wait behind it.
	LidPush(dir, text)
	h.mu.Lock()
	defer h.mu.Unlock()
	record := filepath.Join(dir, LidHeldFile)
	// lid.Stop may have cleared the hold, and written its own reason, while the push waited.
	if !statedir.FileExists(record) {
		return
	}
	h.release(record)
	statedir.WriteFile(filepath.Join(dir, LidReasonFile), h.reason(record, want, false)+"\n")
}

// reconcileLocked is one tick under h.mu. It says what to push when the charger was pulled;
// the clear then waits for Reconcile to send that push first.
func (h *LidHolder) reconcileLocked(dir string, want bool) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	pulled := h.readPower()
	record := filepath.Join(dir, LidHeldFile)
	userSet := false
	// A failed sudo call waits, so the ticks do not run sudo every few seconds.
	waiting := !h.failedAt.IsZero() && h.Now().Sub(h.failedAt) < StartRetry
	if want {
		h.unwantedSince = time.Time{}
	} else if h.unwantedSince.IsZero() {
		h.unwantedSince = h.Now()
	}
	switch {
	case want && h.onAC:
		if !statedir.FileExists(record) && !waiting {
			userSet = h.hold(record)
		}
	case statedir.FileExists(record) && !waiting:
		if pulled {
			return "charger pulled; the Mac will sleep with the lid closed"
		} else if !want && h.Now().Sub(h.unwantedSince) < LidGrace {
			// Only a missing session is waited out; a pulled charger never is.
			break
		}
		h.release(record)
	}
	statedir.WriteFile(filepath.Join(dir, LidReasonFile), h.reason(record, want, userSet)+"\n")
	return ""
}

// readPower refreshes the cached power source. Only a clear 'AC Power' counts as the
// charger: a failed read, a UPS or an answer this code does not know all count as battery,
// so the Mac is never kept awake by mistake. It says true when a new read finds the charger
// gone after the last read found it. While the pslog child runs it reports every change, so
// only the first answer is read here.
func (h *LidHolder) readPower() bool {
	pulled := h.Pulled
	h.Pulled = false
	if h.child != nil && !h.ReadAt.IsZero() {
		return pulled
	}
	if !h.ReadAt.IsZero() && h.Now().Sub(h.ReadAt) < LidPowerTTL {
		return pulled
	}
	out, err := LidPowerSource()
	wasAC := h.onAC
	h.ReadAt = h.Now()
	h.onAC = err == nil && strings.Contains(out, "'AC Power'")
	return pulled || (wasAC && !h.onAC)
}

// hold turns disablesleep on. It says true when the user had already set it, which walkie
// then leaves alone.
func (h *LidHolder) hold(record string) bool {
	if on, err := LidSleepDisabled(); err == nil && on {
		return true
	}
	// The record goes first: a daemon that dies right after the set still leaves a record,
	// so the next one knows to clear the value.
	if err := statedir.WriteFile(record, "held\n"); err != nil {
		h.failed(err)
		return false
	}
	if err := LidPmset(1); err != nil {
		os.Remove(record)
		h.failed(err)
		return false
	}
	h.worked()
	return false
}

// release turns disablesleep off, but only the value walkie set.
func (h *LidHolder) release(record string) {
	if err := LidPmset(0); err != nil {
		h.failed(err)
		return
	}
	os.Remove(record)
	h.worked()
}

// failed notes a failed call and starts the wait. A tick repeats every few seconds; one line
// per distinct failure is enough.
func (h *LidHolder) failed(err error) {
	if !h.logged[err.Error()] {
		h.Logf("lid hold is inactive: %v", err)
	}
	if h.logged == nil {
		h.logged = map[string]bool{}
	}
	h.logged[err.Error()] = true
	h.failure = err
	h.failedAt = h.Now()
}

// worked ends the wait and forgets the reported errors, so a later one is logged again.
func (h *LidHolder) worked() {
	h.failure = nil
	h.failedAt = time.Time{}
	h.logged = nil
}

// reason is the one line the reason file holds after this tick.
func (h *LidHolder) reason(record string, want, userSet bool) string {
	switch {
	case statedir.FileExists(record):
		return "held"
	case !want:
		return LidNotWanted
	case !h.onAC:
		return "not held: on battery"
	case userSet:
		return "not held: SleepDisabled set outside walkie"
	case h.failure != nil:
		// sudo may answer on several lines, and the file holds one.
		return "not held: sudoers rule missing: " + strings.Join(strings.Fields(h.failure.Error()), " ")
	}
	return "not held"
}

// Stop ends the hold at once when the daemon stops, with no grace: no process may keep the
// Mac awake after the daemon that asked for it is gone. The pslog child stops too.
func (h *LidHolder) Stop(dir string) {
	if !LidSupported {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopChild()
	record := filepath.Join(dir, LidHeldFile)
	if statedir.FileExists(record) {
		h.release(record)
	}
	statedir.WriteFile(filepath.Join(dir, LidReasonFile), LidNotWanted+"\n")
}

// ReleaseStaleLid clears a value an earlier daemon set and never cleared. The record stays
// when pmset fails, so a later try still knows the value is walkie's.
func ReleaseStaleLid(dir string) error {
	if !LidSupported {
		return nil
	}
	record := filepath.Join(dir, LidHeldFile)
	if !statedir.FileExists(record) {
		return nil
	}
	if err := LidPmset(0); err != nil {
		return err
	}
	// The stopping daemon may clear its own hold and remove the record first. The value is
	// cleared either way, so a missing record is no error.
	if err := os.Remove(record); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ReadLidReason is the daemon's last lid line, or "" when no daemon wrote one.
func ReadLidReason(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, LidReasonFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
