package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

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
