package clienv

import (
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/platform"
)

func TestLifecycleStalePIDNeverKillsAnUnrelatedProcess(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "watch.pid")
	if err := os.WriteFile(pidFile, []byte("4242"), 0600); err != nil {
		t.Fatal(err)
	}
	killed := false
	k := platform.PIDKiller{
		Command: func(pid int) string {
			if pid != 4242 {
				t.Fatalf("asked about pid %d, want 4242", pid)
			}
			return "/usr/bin/sleep 300"
		},
		Kill: func(int) error { killed = true; return nil },
	}
	if k.Stop(pidFile, func(cmd string) bool { return IsWatcherCommand(cmd, 3) }) {
		t.Fatal("a pid reused by another process must not count as the watcher")
	}
	if killed {
		t.Fatal("a pid whose command line is not the watcher was killed")
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatalf("the pid file should stay when nothing was stopped: %v", err)
	}
}

func TestLifecycleStopKillsTheNamedWatcher(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "watch.pid")
	if err := os.WriteFile(pidFile, []byte("4242"), 0600); err != nil {
		t.Fatal(err)
	}
	var killed []int
	k := platform.PIDKiller{
		Command: func(int) string { return "/usr/local/bin/walkie watch 3" },
		Kill:    func(pid int) error { killed = append(killed, pid); return nil },
	}
	if !k.Stop(pidFile, func(cmd string) bool { return IsWatcherCommand(cmd, 3) }) {
		t.Fatal("a pid whose command line is the watcher should be stopped")
	}
	if len(killed) != 1 || killed[0] != 4242 {
		t.Fatalf("killed %v, want [4242]", killed)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("the pid file should go with its watcher, got %v", err)
	}
}

func TestLifecycleWatcherMatchIsExact(t *testing.T) {
	// The old script is not a watcher any more. The number is a whole word: session 10's
	// watcher is never session 1's.
	for command, want := range map[string]bool{
		"zsh /x/scripts/walkie-watch.sh 1":             false,
		"walkie-watch.sh 1":                            false,
		"/usr/local/bin/walkie watch 1":                true,
		"walkie watch 1 --detach":                      true,
		"/usr/local/bin/walkie watch 1 --detach-child": true,
		"walkie watch 10":                              false,
		"walkie-watch.sh 10":                           false,
		"walkie watch":                                 false,
		"/usr/bin/sleep 300":                           false,
	} {
		if got := IsWatcherCommand(command, 1); got != want {
			t.Fatalf("%q: %v, want %v", command, got, want)
		}
	}
}
