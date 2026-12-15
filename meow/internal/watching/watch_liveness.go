package watching

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// The watcher writes a lease while it waits, so anything that needs to know whether a session
// is really watched (sleep prevention, the ask guard, the list) reads one small file instead
// of trusting a pid that a crash may have left behind.
const (
	// leaseBeat is how often a waiting watcher refreshes its lease.
	leaseBeat = 10 * time.Second
)

// WriteLease records that this process waits for session n.
func WriteLease(c *clienv.Env, n int) error {
	pid := os.Getpid()
	start, _ := clienv.LeaseIdentity(pid)
	lease := clienv.WatchLease{Pid: pid, Start: start, Beat: platform.LeaseNow().Unix()}
	data, err := json.Marshal(lease)
	if err != nil {
		return err
	}
	return statedir.WriteFile(clienv.LeasePath(c, n), string(data)+"\n")
}

// ClearLease removes the lease only while it still names this process, so a watcher that lost
// its place never erases the lease of the one that holds it now.
func ClearLease(c *clienv.Env, n int) {
	if lease, err := clienv.ReadLease(c, n); err == nil && lease.Pid == os.Getpid() {
		os.Remove(clienv.LeasePath(c, n))
	}
}

// WatchedSessions counts the sessions with a live watcher, lowest number first.
func WatchedSessions(c *clienv.Env) []int {
	var out []int
	for n := 1; n <= statedir.MaxSession; n++ {
		if clienv.Watched(c, n) {
			out = append(out, n)
		}
	}
	return out
}

// heartbeatLease keeps session n's lease fresh until the channel is closed.
func heartbeatLease(c *clienv.Env, n int, stop <-chan struct{}) {
	tick := time.NewTicker(leaseBeat)
	defer tick.Stop()
	failed := false
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			BeatLease(c, n, &failed)
		}
	}
}

// BeatLease is one heartbeat write. A failing write is told once per run of failures, so a
// full disk shows up on stderr without one line every ten seconds.
func BeatLease(c *clienv.Env, n int, failed *bool) {
	if err := WriteLease(c, n); err != nil {
		if !*failed {
			fmt.Fprintf(c.Err, "walkie: cannot refresh the watch lease for session %d: %v\n", n, err)
		}
		*failed = true
		return
	}
	*failed = false
}
