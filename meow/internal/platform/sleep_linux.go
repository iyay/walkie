//go:build linux

package platform

import (
	"fmt"
	"syscall"
)

// IdleInhibitorArgs is the Linux inhibitor: systemd-inhibit holds a user-scoped lock for the
// whole command it runs, and only for idle and sleep. Shutdown inhibition is the default of
// the tool and is refused here, because a messaging daemon must never block a shutdown.
func IdleInhibitorArgs() (string, []string) {
	return "systemd-inhibit", []string{
		"--what=idle:sleep",
		"--who=walkie",
		"--why=walkie holds sleep off while a session is watched",
		"--mode=block",
		"sleep", "infinity",
	}
}

// inhibitorProcAttr puts systemd-inhibit in its own group, and asks the kernel to send it a
// SIGTERM when this daemon dies: a killed daemon must never leave sleep held off.
func inhibitorProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}

// StartIdleInhibitor starts one systemd-inhibit for this state folder. It runs `sleep
// infinity` under the lock, so the lock lives exactly until this stop ends that process.
func StartIdleInhibitor(dir string) (func(), string, error) {
	name, args := IdleInhibitorArgs()
	stop, detail, err := StartInhibitor(dir, name, args...)
	if err != nil {
		return nil, "", fmt.Errorf("systemd-inhibit did not start: %w", err)
	}
	return stop, detail, nil
}
