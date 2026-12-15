// Package platform holds the parts of walkie that ask the operating system about processes
// and the daemon.
package platform

import (
	"errors"
	"sync"
	"time"
)

// procEntry is one running process, read from the kernel and not from ps.
type procEntry struct {
	PID, PPID int
	// Start is when the process started, in Unix seconds. It is the same number ownership.StartUnix
	// reads from the ps text, so records written from ps still match.
	Start int64
	// Args is the command line, words joined by one space.
	Args string
}

// errNoProcTable is what a platform with no process table reader answers.
//
//lint:ignore U1000 the linux build and the build for other systems return it; only the macOS build leaves it unused.
var errNoProcTable = errors.New("this platform has no process table reader")

// ReadProcTable reads every process on the machine with one table read (sysctl on macOS,
// /proc on Linux), so asking about a parent costs no fork.
func ReadProcTable() (map[int]procEntry, error) {
	return readProcTableOS()
}

// How long one read of the table may be reused. One walkie start asks several times in a
// few milliseconds; a daemon must not trust an old table for long.
const procTableMaxAge = 2 * time.Second

var procTableCache struct {
	mu    sync.Mutex
	at    time.Time
	table map[int]procEntry
}

// SharedProcTable is the table for the walks in one command. A walk that misses a pid asks
// again with fresh set, since a process that is newer than the table is not in it.
func SharedProcTable(fresh bool) (map[int]procEntry, error) {
	procTableCache.mu.Lock()
	defer procTableCache.mu.Unlock()
	if !fresh && procTableCache.table != nil && time.Since(procTableCache.at) < procTableMaxAge {
		return procTableCache.table, nil
	}
	table, err := ReadProcTable()
	if err != nil {
		return nil, err
	}
	procTableCache.table, procTableCache.at = table, time.Now()
	return table, nil
}

// sharedProcEntry is one process from the shared table. A pid the table lacks may be newer
// than the table, so the table is read once more before the answer is no.
func sharedProcEntry(pid int) (procEntry, bool, error) {
	table, err := SharedProcTable(false)
	if err != nil {
		return procEntry{}, false, err
	}
	if e, ok := table[pid]; ok {
		return e, true, nil
	}
	if table, err = SharedProcTable(true); err != nil {
		return procEntry{}, false, err
	}
	e, ok := table[pid]
	return e, ok, nil
}
