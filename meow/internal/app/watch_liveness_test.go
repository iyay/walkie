package app

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// fakeClock is a clock a test moves by hand, and a process table it describes.
type fakeClock struct{ at time.Time }

func (f *fakeClock) now() time.Time { return f.at }

// liveLease writes a lease for this test process and points the identity seam at it.
func liveLease(t *testing.T, c *cli, n int) *fakeClock {
	t.Helper()
	clock := &fakeClock{at: time.Now()}
	oldNow, oldIdentity := platform.LeaseNow, clienv.LeaseIdentity
	platform.LeaseNow = clock.now
	clienv.LeaseIdentity = func(pid int) (string, bool) {
		if pid == os.Getpid() {
			return "start-A", true
		}
		return "", false
	}
	t.Cleanup(func() { platform.LeaseNow, clienv.LeaseIdentity = oldNow, oldIdentity })
	if err := watching.WriteLease(&c.Env, n); err != nil {
		t.Fatal(err)
	}
	return clock
}

func livenessTestSession(t *testing.T) (*cli, string) {
	t.Helper()
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0700); err != nil {
		t.Fatal(err)
	}
	return &cli{Env: clienv.Env{Dir: dir}}, dir
}

// ageLease makes a lease file look older than the expiry.
func ageLease(t *testing.T, c *cli, n int) {
	t.Helper()
	old := time.Now().Add(-2 * clienv.LeaseExpiry)
	if err := os.Chtimes(clienv.LeasePath(&c.Env, n), old, old); err != nil {
		t.Fatal(err)
	}
}

func TestWatcherLivenessNeedsALiveOwner(t *testing.T) {
	c, _ := livenessTestSession(t)
	clock := liveLease(t, c, 1)
	if !clienv.Watched(&c.Env, 1) {
		t.Fatal("a fresh lease from a live process must count")
	}
	// A heartbeat keeps it alive past the expiry, one ago does not.
	clock.at = clock.at.Add(clienv.LeaseExpiry - time.Second)
	if !clienv.Watched(&c.Env, 1) {
		t.Fatal("a lease younger than the expiry must count")
	}
	clock.at = clock.at.Add(2 * time.Second)
	if clienv.Watched(&c.Env, 1) {
		t.Fatal("an expired heartbeat must not count")
	}
	if _, err := os.Stat(clienv.LeasePath(&c.Env, 1)); !os.IsNotExist(err) {
		t.Fatalf("an expired lease should be cleared: %v", err)
	}
}

func TestWatcherLivenessTellsAReusedPID(t *testing.T) {
	c, _ := livenessTestSession(t)
	clock := liveLease(t, c, 1)
	if !clienv.Watched(&c.Env, 1) {
		t.Fatal("lease should be live first")
	}
	// The process is gone, or its pid now belongs to another program.
	clienv.LeaseIdentity = func(int) (string, bool) { return "start-B", false }
	clock.at = clock.at.Add(time.Second)
	if clienv.Watched(&c.Env, 1) {
		t.Fatal("a reused pid is not the watcher")
	}
	// A platform that reports no start time falls back to the pid alone, so a live pid with
	// no identity still counts: the alternative would distrust every lease there.
	clienv.LeaseIdentity = func(int) (string, bool) { return "", false }
	if err := watching.WriteLease(&c.Env, 1); err != nil {
		t.Fatal(err)
	}
	clock.at = clock.at.Add(time.Second)
	if !clienv.Watched(&c.Env, 1) {
		t.Fatal("a lease without a start identity and a live pid must count")
	}
	// A process that no longer exists is not a watcher, whatever the lease says.
	old := statedir.ProcessAliveFunc
	statedir.ProcessAliveFunc = func(int) bool { return false }
	t.Cleanup(func() { statedir.ProcessAliveFunc = old })
	if clienv.Watched(&c.Env, 1) {
		t.Fatal("a lease whose process is gone is not live")
	}
	// A clear only removes the lease that names this process.
	if err := statedir.WriteFile(clienv.LeasePath(&c.Env, 1), `{"pid":`+strconv.Itoa(os.Getpid()+1)+`,"beat":1}`); err != nil {
		t.Fatal(err)
	}
	watching.ClearLease(&c.Env, 1)
	if _, err := os.Stat(clienv.LeasePath(&c.Env, 1)); err != nil {
		t.Fatal("a clear must not remove another watcher's lease")
	}
}

func TestWatchedKeepsFreshBadLease(t *testing.T) {
	c, _ := livenessTestSession(t)
	// Valid: a live lease counts and stays.
	liveLease(t, c, 1)
	if !clienv.Watched(&c.Env, 1) {
		t.Fatal("a valid lease must count")
	}
	// Fresh unreadable: a half-written file may be a writer in the middle of its work.
	if err := statedir.WriteFile(clienv.LeasePath(&c.Env, 1), "{not json"); err != nil {
		t.Fatal(err)
	}
	if clienv.Watched(&c.Env, 1) {
		t.Fatal("an unreadable lease must not count")
	}
	if _, err := os.Stat(clienv.LeasePath(&c.Env, 1)); err != nil {
		t.Fatalf("a fresh unreadable lease must stay on disk: %v", err)
	}
	// Old unreadable: nobody is writing it any more, so it goes.
	ageLease(t, c, 1)
	if clienv.Watched(&c.Env, 1) {
		t.Fatal("an old unreadable lease must not count")
	}
	if _, err := os.Stat(clienv.LeasePath(&c.Env, 1)); !os.IsNotExist(err) {
		t.Fatalf("an old unreadable lease should be cleared: %v", err)
	}
	// Missing: nothing to read, nothing to remove.
	if clienv.Watched(&c.Env, 1) {
		t.Fatal("a missing lease must not count")
	}
}
