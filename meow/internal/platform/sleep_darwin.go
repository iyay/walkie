//go:build darwin

package platform

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// IdleInhibitorArgs is the macOS inhibitor: caffeinate holds idle sleep off with -i, and
// nothing else. -d would keep the display awake. -s holds system sleep only on AC, and even
// then the Mac still sleeps when the lid closes. Neither belongs to a messaging daemon.
func IdleInhibitorArgs() (string, []string) {
	// -w takes a process id, and it is this daemon's: caffeinate exits with its target, so a
	// killed daemon never leaves sleep held off.
	return "caffeinate", []string{"-i", "-w", strconv.Itoa(os.Getpid())}
}

// inhibitorProcAttr puts caffeinate in its own group, so stopping it cannot reach the
// daemon's own group. Its -w already ends it with this process.
func inhibitorProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// StartIdleInhibitor starts one caffeinate for this state folder and returns the stop that
// ends it. caffeinate exits with the process it waits for, so a killed daemon never leaves
// sleep held off.
func StartIdleInhibitor(dir string) (func(), string, error) {
	name, args := IdleInhibitorArgs()
	stop, detail, err := StartInhibitor(dir, name, args...)
	if err != nil {
		return nil, "", fmt.Errorf("caffeinate did not start: %w", err)
	}
	return stop, detail, nil
}
