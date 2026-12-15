package statedir

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// lockLaunchRetry is how often a waiter asks for a held launch lock again. Short, so a caller
// that gives up does so close to its own deadline.
const lockLaunchRetry = 25 * time.Millisecond

// LockPathCtx takes the lock file at path and stops waiting when ctx ends. what names the
// thing the lock guards in an error.
func LockPathCtx(ctx context.Context, path, what string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the lock of %s: %w", what, err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("cannot take the lock of %s: %w", what, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(lockLaunchRetry):
		}
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
