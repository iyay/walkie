package lifecycle

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// WakeTimeout is how long a resume child may run; WakeGrace is how long it has to end after
// SIGTERM before it gets SIGKILL. Vars, so a test can make them short.
var (
	WakeTimeout = 30 * time.Second
	WakeGrace   = 5 * time.Second
)

// wakeEnv lists the variables a shell's harness sets. The daemon may have copied them from
// whatever shell started it, and a resume child must never take them for its own.
var wakeEnv = []string{"WALKIE_HARNESS", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "PI_SESSION_ID", "CLAUDECODE", "CLAUDE_CODE_SESSION_ID"}

// RunResume runs `walkie resume` for session n as the session's own harness, with the PATH it
// recorded and none of this daemon's harness variables. Past WakeTimeout the child gets
// SIGTERM, and SIGKILL WakeGrace later. Its stdout and stderr come back as one text.
func RunResume(cmd func(name string, args ...string) *exec.Cmd, dir string, n int, exe, harness, id, path string) (string, error) {
	child := cmd(exe, "resume", strconv.Itoa(n), "--harness", harness, "--harness-id", id)
	env := []string{"PATH=" + path, "WALKIE_STATE=" + dir}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name != "PATH" && name != "WALKIE_STATE" && !slices.Contains(wakeEnv, name) {
			env = append(env, kv)
		}
	}
	child.Env = env
	var out bytes.Buffer
	child.Stdout, child.Stderr = &out, &out
	// A process the child left behind can keep its output open; Wait stops waiting for it
	// this long after the child itself ended.
	child.WaitDelay = WakeGrace
	if err := child.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(WakeTimeout):
	}
	child.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(WakeGrace):
		child.Process.Kill()
		<-done
	}
	return out.String(), context.DeadlineExceeded
}
