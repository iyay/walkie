package clienv

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// WatchedByOther says whether a live watcher other than this process holds the session.
func WatchedByOther(c *Env, n int) bool {
	if !Watched(c, n) {
		return false
	}
	lease, err := ReadLease(c, n)
	return err == nil && lease.Pid != os.Getpid()
}

// LeaseExpiry is how old a heartbeat may be before the lease counts as dead.
const LeaseExpiry = 30 * time.Second

// WatchLease is one session's claim that a watcher is waiting for it.
type WatchLease struct {
	Pid int `json:"pid"`
	// Start is the owner process's start identity, so a reused pid is never taken for the
	// watcher that wrote the lease.
	Start string `json:"start,omitempty"`
	Beat  int64  `json:"beat"`
}

// LeaseIdentity and platform.LeaseNow are the two outside facts a liveness check needs. A test
// replaces both, so no test waits ten seconds or reads the real process table.
var LeaseIdentity = platform.ProcessStartIdentity

// LeasePath is where one session's watcher lease lives. It is private sidecar data: the old
// application never reads it, and no legacy session file changes.
func LeasePath(c *Env, n int) string {
	return filepath.Join(c.SessionDir(n), "watch.lease")
}

// ReadLease reads one session's lease, refusing a corrupt one.
func ReadLease(c *Env, n int) (WatchLease, error) {
	var lease WatchLease
	data, err := os.ReadFile(LeasePath(c, n))
	if err != nil {
		return lease, err
	}
	if len(data) > 1024 {
		return lease, errors.New("watch lease is too long")
	}
	if err := json.Unmarshal(data, &lease); err != nil {
		return lease, fmt.Errorf("watch lease is unreadable: %v", err)
	}
	if lease.Pid <= 0 {
		return lease, errors.New("watch lease has no owner")
	}
	return lease, nil
}

// Watched reports whether session n has a live watcher: a lease whose process still exists
// with the identity that wrote it, and a heartbeat younger than the expiry. A dead, reused,
// corrupt or expired lease is cleared here, so a session never stays "watched" by itself.
func Watched(c *Env, n int) bool {
	lease, err := ReadLease(c, n)
	if err != nil {
		if info, statErr := os.Stat(LeasePath(c, n)); statErr == nil && platform.LeaseNow().Sub(info.ModTime()) > LeaseExpiry {
			// An old corrupt lease is no watcher, and it would keep saying otherwise. A fresh
			// one may be a writer in the middle of its work, so it stays.
			os.Remove(LeasePath(c, n))
		}
		return false
	}
	if platform.LeaseNow().Sub(time.Unix(lease.Beat, 0)) > LeaseExpiry {
		dropStaleLease(c, n, lease)
		return false
	}
	if !statedir.ProcessAlive(lease.Pid) {
		dropStaleLease(c, n, lease)
		return false
	}
	if lease.Start != "" {
		if start, ok := LeaseIdentity(lease.Pid); !ok || start != lease.Start {
			// The pid was reused by another program: this is not the watcher that wrote it.
			dropStaleLease(c, n, lease)
			return false
		}
	}
	return true
}

// dropStaleLease removes a lease that names no live watcher, unless a live watcher has
// already replaced it.
func dropStaleLease(c *Env, n int, stale WatchLease) {
	if current, err := ReadLease(c, n); err == nil && current.Pid == stale.Pid && current.Beat == stale.Beat {
		os.Remove(LeasePath(c, n))
	}
}
