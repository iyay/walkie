package harnessrt

import (
	"errors"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/platform"
)

// fakeProc is one process in a fake process table: its parent, its command line and when it
// started, as ps prints it. An empty start means ps cannot say.
type fakeProc struct {
	ppid           int
	command, start string
}

// useFakeProcs makes the owner checks read this table instead of the real one. A test kills a
// process by deleting it. The pids are far above any real pid, so a real check finds none.
func useFakeProcs(t *testing.T, procs map[int]fakeProc) {
	t.Helper()
	oldTree, oldStart, oldList := ownership.Tree, ownership.StartTime, OwnerProcesses
	OwnerProcesses = func() ([]Process, error) {
		var list []Process
		for pid, p := range procs {
			list = append(list, Process{PID: pid, PPID: p.ppid, Command: p.command})
		}
		return list, nil
	}
	ownership.Tree = func() platform.ProcessTree {
		return platform.ProcessTree{
			Look: func(pid int) (int, string, bool) {
				p, ok := procs[pid]
				return p.ppid, p.command, ok
			},
			Kill: func(int) error { return errors.New("a test never signals") },
		}
	}
	ownership.StartTime = func(pid int) (string, bool) {
		p, ok := procs[pid]
		if !ok || p.start == "" {
			return "", false
		}
		return p.start, true
	}
	t.Cleanup(func() { ownership.Tree, ownership.StartTime, OwnerProcesses = oldTree, oldStart, oldList })
}

// lstart is how ps prints a start time on this machine.
func lstart(at time.Time) string { return at.In(time.Local).Format("Mon Jan _2 15:04:05 2006") }
