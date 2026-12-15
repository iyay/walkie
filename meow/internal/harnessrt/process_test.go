package harnessrt

import (
	"os"
	"testing"
)

func TestHarnessRuntimeListsProcesses(t *testing.T) {
	// The real process list names this test with its parent, so the parent walk that spares
	// the caller's own children has true parents to walk.
	list, err := listProcesses()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.PID == os.Getpid() {
			if p.PPID != os.Getppid() || p.Command == "" {
				t.Fatalf("this process reads as %+v, want parent %d and a command", p, os.Getppid())
			}
			return
		}
	}
	t.Fatalf("this process (%d) is not in the list of %d", os.Getpid(), len(list))
}
