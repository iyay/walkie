package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/upkeep"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
)

func TestLifecycleSecondDaemonIsRefused(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "wm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	release, err := platform.DaemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// The daemon takes its own lock before it touches the store or WhatsApp, so a second
	// start is refused there and not after a second connection.
	err = ServeMain(dir, "62800000001")
	if err == nil || !strings.Contains(err.Error(), "another walkie daemon already serves") {
		t.Fatalf("a second daemon got %v, want a refusal", err)
	}
}

// holdLockFor takes the daemon lock of dir the way a running daemon does, until the test ends.
func holdLockFor(t *testing.T, dir string) {
	t.Helper()
	release, err := platform.DaemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// A daemon that is still exiting or still starting holds its lock while its socket is gone,
// so a command that needs it stopped reads the lock, not the socket.
func TestStoppedIsReadFromTheDaemonLock(t *testing.T) {
	quietSeams := upkeep.MigrationSeams{Now: time.Now, FreeSpace: func(string) (int64, error) { return 1 << 30, nil }, DaemonRunning: func(string) bool { return false }}
	t.Run("migrate with the lock held and no socket", func(t *testing.T) {
		dir := legacyState(t)
		holdLockFor(t, dir)
		if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, quietSeams, &clienv.Env{Dir: dir}); err == nil || !strings.Contains(err.Error(), "daemon is running") {
			t.Fatalf("migrate: %v, want a refusal", err)
		}
	})
	t.Run("migrate when the lock cannot be read", func(t *testing.T) {
		dir := legacyState(t)
		// A folder where the lock file belongs gives an error that is not "held".
		if err := os.Mkdir(filepath.Join(dir, "daemon.lock"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, quietSeams, &clienv.Env{Dir: dir}); err == nil || !errors.Is(err, upkeep.ErrMigrationRefused) {
			t.Fatalf("migrate: %v, want a refusal", err)
		}
	})
	t.Run("migrate holds the lock for its whole run", func(t *testing.T) {
		dir := legacyState(t)
		seams := quietSeams
		var during error
		seams.FreeSpace = func(string) (int64, error) {
			// A daemon that starts in the middle of the backup must not get the folder.
			release, err := platform.DaemonLock(dir)
			if err == nil {
				release()
			}
			during = err
			return 1 << 30, nil
		}
		if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &clienv.Env{Dir: dir}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if !errors.Is(during, platform.ErrAnotherDaemon) {
			t.Fatalf("a daemon start during migrate got %v, want platform.ErrAnotherDaemon", during)
		}
		// Done means let go: the next daemon starts.
		release, err := platform.DaemonLock(dir)
		if err != nil {
			t.Fatalf("lock after migrate: %v", err)
		}
		release()
	})
	t.Run("update with the lock held and no socket", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		clearHarnessEnv(t)
		holdLockFor(t, dir)
		seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
		c := &cli{Env: clienv.Env{Dir: dir}}
		if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, "1.0.0", releases.CurrentTarget()), Home: t.TempDir(), Dir: dir}, seams); err == nil || !strings.Contains(err.Error(), "still running") {
			t.Fatalf("update: %v, want a refusal", err)
		}
	})
}

func TestDaemonOffWaitsForTheDaemonLock(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "lock still held", false: "lock let go"}[held], func(t *testing.T) {
			dir := t.TempDir()
			calls := 0
			// The socket answers once, so off asks to quit, and then it is gone.
			switchSeams(t, func() bool { calls++; return calls == 1 }, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
			if held {
				holdLockFor(t, dir)
			}
			code, out, errOut := runTestCLI(t, dir, "daemon", "off")
			if held && (code != 1 || !strings.Contains(errOut, "has not exited")) {
				t.Fatalf("exit %d (%q %q), want a failure while the daemon still holds its lock", code, out, errOut)
			}
			if !held && code != 0 {
				t.Fatalf("exit %d (%q %q), want off", code, out, errOut)
			}
		})
	}
}

// A daemon that is still starting or already exiting has no socket but holds its lock, so
// daemon off must not call it off.
func TestDaemonOffWithNoSocketStillReadsTheLock(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "lock held", false: "lock free"}[held], func(t *testing.T) {
			dir := t.TempDir()
			asked := switchSeams(t, func() bool { return false }, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
			if held {
				holdLockFor(t, dir)
			}
			code, out, errOut := runTestCLI(t, dir, "daemon", "off")
			if held && (code != 1 || !strings.Contains(errOut, "has not exited")) {
				t.Fatalf("exit %d (%q %q), want a failure while a daemon holds its lock", code, out, errOut)
			}
			if !held && (code != 0 || !strings.Contains(out, "no daemon was running")) {
				t.Fatalf("exit %d (%q %q), want off with no daemon", code, out, errOut)
			}
			if len(*asked) != 0 {
				t.Fatalf("asked %v, want no quit to a daemon that never answered", *asked)
			}
		})
	}
}

// Recover, rollback and an update over a missing state folder read the lock too.
func TestRecoverRollbackAndMissingFolderReadTheLock(t *testing.T) {
	quietSeams := upkeep.MigrationSeams{Now: time.Now, FreeSpace: func(string) (int64, error) { return 1 << 30, nil }, DaemonRunning: func(string) bool { return false }}
	t.Run("recover with the lock held", func(t *testing.T) {
		dir := legacyState(t)
		c := &cli{Env: clienv.Env{Dir: dir}}
		if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, quietSeams, &c.Env); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		holdLockFor(t, dir)
		if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir}, quietSeams, &c.Env); err == nil || !strings.Contains(err.Error(), "daemon is running") {
			t.Fatalf("recover: %v, want a refusal", err)
		}
	})
	updateSeamsQuiet := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	t.Run("rollback with the lock held", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		clearHarnessEnv(t)
		home := t.TempDir()
		c := &cli{Env: clienv.Env{Dir: dir}}
		for _, v := range []string{"1.0.0", "2.0.0"} {
			if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, v, releases.CurrentTarget()), Home: home, Dir: dir}, updateSeamsQuiet); err != nil {
				t.Fatalf("update %s: %v", v, err)
			}
		}
		holdLockFor(t, dir)
		if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home, Dir: dir}, updateSeamsQuiet); err == nil || !strings.Contains(err.Error(), "still running") {
			t.Fatalf("rollback: %v, want a refusal", err)
		}
	})
	t.Run("update with no state folder", func(t *testing.T) {
		clearHarnessEnv(t)
		dir := filepath.Join(t.TempDir(), "never-made")
		c := &cli{Env: clienv.Env{Dir: dir}}
		if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, "1.0.0", releases.CurrentTarget()), Home: t.TempDir(), Dir: dir}, updateSeamsQuiet); err != nil {
			t.Fatalf("update with no state folder: %v", err)
		}
		if statedir.FileExists(dir) {
			t.Fatal("the update made a state folder just to lock it")
		}
	})
}

// A daemon that is still starting opens its socket a moment later. daemon off asks it to quit
// once it answers, then waits for its lock.
func TestDaemonOffAsksADaemonThatAnswersLater(t *testing.T) {
	dir := t.TempDir()
	release, err := platform.DaemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	probes, quit := 0, false
	asked := switchSeams(t, func() bool {
		probes++
		// No socket for the first probes; it answers until it is asked to quit.
		return probes > 2 && !quit
	}, func(wire.Request) (daemonapi.Response, error) {
		quit = true
		release()
		return daemonapi.Response{OK: true}, nil
	})
	code, out, errOut := runTestCLI(t, dir, "daemon", "off")
	if code != 0 || !strings.Contains(out, "walkie daemon: off") || strings.Contains(out, "no daemon was running") {
		t.Fatalf("exit %d (%q %q), want off after a quit", code, out, errOut)
	}
	if len(*asked) != 1 {
		t.Fatalf("asked %v, want exactly one quit", *asked)
	}
}
