package statedir

import "syscall"

// ProcessAliveFunc says whether a process with this pid exists. A variable, so a liveness
// test can describe a dead process without one.
var ProcessAliveFunc = func(pid int) bool { return syscall.Kill(pid, 0) == nil }

// ProcessAlive says whether a process with this pid exists.
func ProcessAlive(pid int) bool { return ProcessAliveFunc(pid) }
