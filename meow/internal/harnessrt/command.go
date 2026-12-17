package harnessrt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// HarnessTimeout is how long one harness command may take to accept a reply.
const HarnessTimeout = 30 * time.Second

// ErrNotStarted marks a harness command that failed before it started running. Nothing ran,
// so nothing can have landed.
var ErrNotStarted = errors.New("command did not start")

// RefusalLine is the line a harness command uses to say it refused the handoff, empty when it
// said nothing against it.
func RefusalLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Error:") || strings.Contains(trimmed, "failed to queue") {
			return trimmed
		}
	}
	return ""
}

// commandWaitDelay is how long a finished or killed harness command gets to let go of its
// output pipe. A child the helper leaves behind can keep the pipe open, and 2 s is long enough
// for a slow helper to flush and short enough that a stuck one does not hold up the reply.
const commandWaitDelay = 2 * time.Second

// RunCommandEnv is RunHarnessCommand with the child's environment named; nil keeps this
// process's own.
func RunCommandEnv(ctx context.Context, env []string, args ...string) (string, error) {
	return runCommandEnv(ctx, env, commandWaitDelay, args...)
}

// runCommandEnv is RunCommandEnv with the wait delay named, so a test can use a short one.
func runCommandEnv(ctx context.Context, env []string, delay time.Duration, args ...string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("no harness command")
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = env
	// A child the helper leaves behind can keep the output pipe open. Without a limit, Wait
	// would hang on that pipe long after the timeout.
	cmd.WaitDelay = delay
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	// Start and Wait are kept apart so we can tell an error from Start apart from an error
	// after it. The kind of error does not matter: a program that never started cannot have
	// taken the reply.
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotStarted, err)
	}
	err := cmd.Wait()
	// ErrWaitDelay means the helper exited clean and only a leftover child held the pipe.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return out.String(), err
}
