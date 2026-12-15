package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/daemonapi"
	"walkie/internal/platform"
)

// wantSocketLimit is the longest socket path this system takes, written out here on its own so
// a wrong number in the code is caught. A unix socket path is 104 bytes on macOS and 108 on
// Linux, and the last byte is the end mark.
func wantSocketLimit() int {
	if runtime.GOOS == "darwin" {
		return 103
	}
	return 107
}

// stateDirWithSocketLen makes a state folder name whose socket path is exactly n bytes long.
// The folder sits under a short temp folder, so a path at the limit can really be made. Only
// the short parent is made; the caller decides whether the long folder is made too.
func stateDirWithSocketLen(t *testing.T, n int) string {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "wm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	pad := n - len(base) - len("/") - len("/meow.sock")
	if pad < 1 || pad > 255 {
		t.Fatalf("cannot build a socket path of %d bytes under %s", n, base)
	}
	dir := filepath.Join(base, strings.Repeat("d", pad))
	if got := len(filepath.Join(dir, "meow.sock")); got != n {
		t.Fatalf("built a socket path of %d bytes, want %d", got, n)
	}
	return dir
}

// wantSocketPathMessage says what the user must be told: how long the socket path is, the
// limit it broke, and the setting that moves the state folder.
func wantSocketPathMessage(t *testing.T, err error, length, limit int) {
	t.Helper()
	if err == nil {
		t.Fatal("a socket path past the limit must be an error")
	}
	for _, want := range []string{strconv.Itoa(length) + " bytes", strconv.Itoa(limit), "WALKIE_STATE", "meow.sock"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error should name %q, got %q", want, err)
		}
	}
}

func TestSocketPathLimitPerSystem(t *testing.T) {
	// "é" takes two bytes, so this folder is longer in bytes than it looks.
	wide := "/" + strings.Repeat("é", 48)
	for _, tc := range []struct {
		name   string
		goos   string
		dir    string
		bad    bool
		length int
		limit  int
	}{
		{"macOS exactly at 103", "darwin", strings.Repeat("a", 103-len("/meow.sock")), false, 0, 103},
		{"macOS one byte over", "darwin", strings.Repeat("a", 104-len("/meow.sock")), true, 104, 103},
		{"Linux exactly at 107", "linux", strings.Repeat("a", 107-len("/meow.sock")), false, 0, 107},
		{"Linux one byte over", "linux", strings.Repeat("a", 108-len("/meow.sock")), true, 108, 107},
		{"a Linux-sized path breaks macOS", "darwin", strings.Repeat("a", 107-len("/meow.sock")), true, 107, 103},
		{"a short path is fine", "darwin", "/tmp/walkie", false, 0, 103},
		{"bytes count, not letters", "darwin", wide, true, len(wide) + len("/meow.sock"), 103},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := platform.SocketPathError(tc.goos, tc.dir)
			if !tc.bad {
				if err != nil {
					t.Fatalf("a path of %d bytes is inside the limit, got %v", len(tc.dir)+len("/meow.sock"), err)
				}
				return
			}
			wantSocketPathMessage(t, err, tc.length, tc.limit)
		})
	}
}

// The lifecycle start is what setup, install and every command use to start the daemon. A
// path one byte over stops there, before the daemon is started or pairing is asked for.
func TestSocketPathEnsureRefusesOneByteOver(t *testing.T) {
	dir := stateDirWithSocketLen(t, wantSocketLimit()+1)
	var started, probed atomic.Int32
	l := platform.NewLifecycle(dir)
	l.Ready = time.Second
	l.Alive = func(context.Context) bool { probed.Add(1); return false }
	l.Start = func(context.Context) error { started.Add(1); return nil }
	err := l.Ensure(context.Background())
	wantSocketPathMessage(t, err, wantSocketLimit()+1, wantSocketLimit())
	if started.Load() != 0 {
		t.Fatal("the daemon was started for a socket path it can never bind")
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("the refused start still made the state folder: %v", statErr)
	}
}

func TestSocketPathEnsureStartsAtTheLimit(t *testing.T) {
	dir := stateDirWithSocketLen(t, wantSocketLimit())
	var alive atomic.Bool
	var started atomic.Int32
	l := platform.NewLifecycle(dir)
	l.Ready = time.Second
	l.Alive = func(context.Context) bool { return alive.Load() }
	l.Start = func(context.Context) error { started.Add(1); alive.Store(true); return nil }
	if err := l.Ensure(context.Background()); err != nil {
		t.Fatalf("a socket path at the limit must still start: %v", err)
	}
	if started.Load() != 1 {
		t.Fatalf("the daemon started %d times, want 1", started.Load())
	}
}

// holdDaemonLock keeps another daemon's lock on the folder. If the check were missing, the
// daemon would stop at this lock, so a test can never reach WhatsApp.
func holdDaemonLock(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	release, err := platform.DaemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// The daemon started directly (the login agent does this) runs the same check, so it fails
// before the store, the connection and the pairing code.
func TestSocketPathServeMainRefusesBeforeAnyWork(t *testing.T) {
	dir := stateDirWithSocketLen(t, wantSocketLimit()+1)
	holdDaemonLock(t, dir)
	err := ServeMain(dir, "62800000001")
	wantSocketPathMessage(t, err, wantSocketLimit()+1, wantSocketLimit())
	if _, statErr := os.Stat(filepath.Join(dir, "meow.db")); !os.IsNotExist(statErr) {
		t.Fatalf("the daemon opened its store for a socket path it cannot bind: %v", statErr)
	}
}

func TestSocketPathDaemonCommandPrintsTheError(t *testing.T) {
	dir := stateDirWithSocketLen(t, wantSocketLimit()+1)
	holdDaemonLock(t, dir)
	code, out, errOut := runTestCLI(t, dir, "daemon", dir, "62800000001")
	if code != 1 {
		t.Fatalf("daemon exit %d, want 1 (out %q err %q)", code, out, errOut)
	}
	if !strings.Contains(errOut, "WALKIE_STATE") || !strings.Contains(errOut, "bytes") {
		t.Fatalf("daemon should print the plain error, got %q", errOut)
	}
}

// walkie setup asks the lifecycle for a daemon, so a long folder stops there with the plain
// error and no daemon is started to ask WhatsApp for a code.
func TestSocketPathSetupFailsBeforePairing(t *testing.T) {
	noPushEnv(t)
	var started atomic.Int32
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { started.Add(1); return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })
	dir := stateDirWithSocketLen(t, wantSocketLimit()+1)
	code, out, errOut := runTestCLI(t, dir, "setup", "62800000001", "--accept-risk")
	if code == 0 {
		t.Fatalf("setup with a path past the limit exited 0 (out %q err %q)", out, errOut)
	}
	all := out + errOut
	if !strings.Contains(all, "WALKIE_STATE") || !strings.Contains(all, strconv.Itoa(wantSocketLimit()+1)+" bytes") {
		t.Fatalf("setup should print the plain error, got out %q err %q", out, errOut)
	}
	if started.Load() != 0 {
		t.Fatal("setup started a daemon for a socket path it cannot bind")
	}
	if strings.Contains(all, "pairing code") {
		t.Fatalf("setup showed a pairing code: %q", all)
	}
}

// The install wizard's pairing step takes the same path as setup.
func TestSocketPathInstallPairingFailsBeforeAnyCode(t *testing.T) {
	noPushEnv(t)
	var started atomic.Int32
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { started.Add(1); return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })
	dir := stateDirWithSocketLen(t, wantSocketLimit()+1)
	w := cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}})
	_, err := w.StartPairing(context.Background(), "new", "62800000001")
	wantSocketPathMessage(t, err, wantSocketLimit()+1, wantSocketLimit())
	if started.Load() != 0 {
		t.Fatal("install started a daemon for a socket path it cannot bind")
	}
}
