package platform

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"walkie/internal/statedir"
)

// StartRetry is how long a failed start waits before the next try, so the ticks do not
// start and stop a helper every few seconds.
const StartRetry = time.Minute

// SleepKill ends one process. A variable, so a test never signals the machine it runs on.
var SleepKill = func(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

// StartInhibitor is the shared shape of both platform starters: run the command, record its
// pid, and hand back a stop that ends it. The pid file is what a status command reads.
func StartInhibitor(dir, name string, args ...string) (func(), string, error) {
	// With no state folder no pid file is ever written, so nothing could find the helper
	// again, not even the next daemon that reaps a stale one.
	if dir == "" {
		return nil, "", errors.New("no state folder to record the helper in")
	}
	cmd := exec.Command(name, args...)
	// Its own process group, so stopping the inhibitor also ends the command it supervises
	// on Linux; the platform adds the tie that ends the child with this daemon.
	cmd.SysProcAttr = inhibitorProcAttr()
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	pid := cmd.Process.Pid
	pidFile := filepath.Join(dir, "sleep.pid")
	// Written before the wait below starts, so a helper that exits at once still has its
	// pid file removed by that wait.
	writeErr := statedir.WriteFile(pidFile, strconv.Itoa(pid)+"\n")
	// removeOwnPid deletes the pid file only while it still names this inhibitor: a late wait
	// from a previous one must never erase the one that runs now.
	removeOwnPid := func() {
		if statedir.ReadPID(pidFile) == pid {
			os.Remove(pidFile)
		}
	}
	// exited turns true once the wait has reaped the helper. From then on its pid can belong
	// to any new process, so stop must not signal it.
	var mu sync.Mutex
	exited := false
	var once sync.Once
	stop := func() {
		once.Do(func() {
			mu.Lock()
			if !exited {
				SleepKill(-pid, syscall.SIGTERM)
				cmd.Process.Kill()
			}
			mu.Unlock()
			removeOwnPid()
		})
	}
	go func() {
		cmd.Wait()
		mu.Lock()
		exited = true
		mu.Unlock()
		removeOwnPid()
	}()
	// A helper with no pid file looks dead to every tick, and each tick would start another.
	if writeErr != nil {
		stop()
		return nil, "", fmt.Errorf("its pid file could not be written: %w", writeErr)
	}
	return stop, name + " pid " + strconv.Itoa(pid), nil
}
