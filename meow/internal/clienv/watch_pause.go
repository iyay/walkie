package clienv

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// PauseLockPath is where a paused watcher holds its lock.
func PauseLockPath(c *Env, n int) string {
	return filepath.Join(c.SessionDir(n), "pause.lock")
}

// WaiterBackPath is the file a waiter stamps when it comes back. The daemon reads it to tell a
// waiter that came back from one that ended, since a watcher that hands an order over lets go
// of watch.lock again at once.
func WaiterBackPath(c *Env, n int) string {
	return filepath.Join(c.SessionDir(n), "waiter-back")
}

// PauseHeld says whether a live process waits paused for session n. The lock dies with its
// process, so a file left behind by a crash never counts.
func PauseHeld(c *Env, n int) bool {
	lock, err := os.Open(PauseLockPath(c, n))
	if err != nil {
		return false
	}
	defer lock.Close()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		return false
	}
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
