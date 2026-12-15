package upkeep

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// isInhibitorCommand says whether a command line is one of the inhibitors this release
// starts, so a reused pid is never signalled.
func isInhibitorCommand(command string) bool {
	for _, field := range strings.Fields(command) {
		switch filepath.Base(field) {
		case "caffeinate", "systemd-inhibit":
			return true
		}
	}
	return false
}

// ReapStaleInhibitor ends an inhibitor a dead daemon left behind. It only ever kills the pid
// recorded in this state folder's own pid file, which belongs to walkie by construction.
func ReapStaleInhibitor(dir string) {
	if dir == "" {
		return
	}
	pidFile := filepath.Join(dir, "sleep.pid")
	pid := statedir.ReadPID(pidFile)
	if pid <= 0 {
		return
	}
	// A pid is reused after its process ends, so only a pid whose command line is still an
	// inhibitor may be signalled.
	if statedir.ProcessAlive(pid) && isInhibitorCommand(platform.ProcessCommand(pid)) {
		platform.SleepKill(pid, syscall.SIGTERM)
	}
	os.Remove(pidFile)
}

// LeaseTick is how often the daemon re-checks whether an inhibitor should be running.
const LeaseTick = 5 * time.Second

// SleepPreference is the switch the user sets. Its absence means off.
func SleepPreference(c *clienv.Env) bool {
	_, err := os.Stat(filepath.Join(c.Dir, "sleep-prevention"))
	return err == nil
}

// SetSleepPreference turns the option on or off. The setting and what is actually running
// are separate facts: a machine whose inhibitor cannot start still has the option on.
func SetSleepPreference(c *clienv.Env, on bool) error {
	path := filepath.Join(c.Dir, "sleep-prevention")
	if !on {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(c.Dir, 0700); err != nil {
		return err
	}
	return statedir.WriteFile(path, "on\n")
}

// SleepUsage names every sleep command, the lid switch too.
func SleepUsage(c *clienv.Env) int {
	fmt.Fprint(c.Err, "usage: walkie sleep on | off | status | lid on | lid off | lid status\n")
	return 2
}

// LidUndecided is the reason while the daemon's next tick has yet to decide the hold.
const LidUndecided = "not held: not decided yet"

// JoinInts is the session list on one line.
func JoinInts(nums []int) string {
	out := ""
	for i, n := range nums {
		if i > 0 {
			out += ", "
		}
		out += strconv.Itoa(n)
	}
	return out
}

// Sleep runs the sleep option of one machine: on, off, status, or the lid switch.
func Sleep(c *clienv.Env, args []string) int {
	usage := func() int { return SleepUsage(c) }
	if len(args) >= 1 && args[0] == "lid" {
		return SleepLid(c, args[1:])
	}
	if len(args) != 1 {
		return usage()
	}
	switch args[0] {
	case "on":
		if err := SetSleepPreference(c, true); err != nil {
			fmt.Fprintf(c.Err, "walkie sleep: %v\n", err)
			return 1
		}
		fmt.Fprintln(c.Out, "sleep prevention: on")
		fmt.Fprintln(c.Out, "It holds sleep off only while a session is watched, and it costs battery.")
		if LidPreference(c) {
			fmt.Fprintln(c.Out, "With the lid closed it stays awake only on the charger while a session is watched.")
		} else {
			fmt.Fprintln(c.Out, "It does not keep the machine awake with the lid closed.")
		}
		return 0
	case "off":
		if err := SetSleepPreference(c, false); err != nil {
			fmt.Fprintf(c.Err, "walkie sleep: %v\n", err)
			return 1
		}
		fmt.Fprintln(c.Out, "sleep prevention: off")
		return 0
	case "status":
		return sleepStatus(c)
	}
	return usage()
}

// sleepStatus prints the option, what is running, and which sessions hold it on.
func sleepStatus(c *clienv.Env) int {
	enabled := SleepPreference(c)
	watched := watching.WatchedSessions(c)
	fmt.Fprintf(c.Out, "sleep prevention: %s\n", brief.OnOff(enabled))
	if pid := statedir.ReadPID(filepath.Join(c.Dir, "sleep.pid")); pid > 0 && statedir.ProcessAlive(pid) {
		fmt.Fprintf(c.Out, "  active: inhibitor pid %d\n", pid)
	} else if enabled && len(watched) > 0 {
		fmt.Fprintln(c.Out, "  inactive right now: no inhibitor is running; the daemon starts one while a session is watched")
	}
	if len(watched) == 0 {
		fmt.Fprintln(c.Out, "  no session is watched, so nothing is held awake")
	} else {
		fmt.Fprintf(c.Out, "  watched sessions: %s\n", JoinInts(watched))
	}
	fmt.Fprintf(c.Out, "  lid: %s\n", lidStatus(c))
	return 0
}

// lidStatus is the lid part of sleep status. Only the daemon knows the power source and its
// last sudo result, so the line reads the reason the daemon wrote.
func lidStatus(c *clienv.Env) string {
	running := DaemonAnswers(c)
	line := "off"
	if LidPreference(c) {
		reason := platform.ReadLidReason(c.Dir)
		switch reason {
		case platform.LidNotWanted:
			reason = lidNotWantedWhy(c)
		case "":
			// A daemon that has just started has not written its first reason yet.
			reason = LidUndecided
		}
		// The reason file outlives the daemon that wrote it, so it means nothing once that
		// daemon is gone.
		if !running {
			reason = "not held: the daemon is not running"
		}
		line = "on, " + reason
	}
	// With no daemon left, a record means a dead daemon set disablesleep and never cleared
	// it. Clear it here, so the Mac can sleep again.
	if !running && statedir.FileExists(filepath.Join(c.Dir, platform.LidHeldFile)) {
		if err := platform.ReleaseStaleLid(c.Dir); err != nil {
			line += fmt.Sprintf("; clearing a stale hold failed: %v", err)
		} else {
			line += "; a stale hold was cleared"
		}
	}
	return line
}

// lidNotWantedWhy names the part the hold is missing. The daemon only says it does not want
// the hold; the sleep switch and the watched sessions say why.
func lidNotWantedWhy(c *clienv.Env) string {
	switch {
	case !SleepPreference(c):
		return "not held: sleep prevention is off"
	case len(watching.WatchedSessions(c)) == 0:
		return "not held: no session is watched"
	}
	// Both parts are there now, so they came after the daemon's last tick.
	return LidUndecided
}
