package harnessrt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// childHoldingStdout writes a script that prints "done", starts a sleeper that keeps stdout open,
// and exits clean. The sleeper is killed when the test ends so nothing is left running.
func childHoldingStdout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := filepath.Join(dir, "helper.sh")
	body := "#!/bin/sh\necho done\nsleep 10 &\necho $! > " + pidFile + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		var pid int
		if _, err := fmt.Sscanf(string(raw), "%d", &pid); err == nil && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return script
}

func TestRunCommandEnvWaitDelay(t *testing.T) {
	t.Run("a child that keeps stdout open does not hold the call past its timeout", func(t *testing.T) {
		const limit, delay = 500 * time.Millisecond, 100 * time.Millisecond
		script := childHoldingStdout(t)
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		start := time.Now()
		out, err := runCommandEnv(ctx, nil, delay, script)
		if took := time.Since(start); took > limit+delay+time.Second {
			t.Fatalf("call took %v, want under %v", took, limit+delay+time.Second)
		}
		if err != nil {
			t.Fatalf("err = %v, want nil: the helper exited clean", err)
		}
		if strings.TrimSpace(out) != "done" {
			t.Fatalf("out = %q, want done", out)
		}
	})
	t.Run("a helper with no child returns its output", func(t *testing.T) {
		out, err := RunCommandEnv(context.Background(), nil, "sh", "-c", "echo plain")
		if err != nil || strings.TrimSpace(out) != "plain" {
			t.Fatalf("out = %q, err = %v, want plain and nil", out, err)
		}
	})
}
