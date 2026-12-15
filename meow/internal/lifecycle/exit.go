package lifecycle

import (
	"context"
	"fmt"
	"os"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/platform"
	"walkie/internal/resumeall"
	"walkie/internal/wire"
)

// HarnessSessionID is the id of this session for the harness found, never another harness
// that left its variable in the environment.
func HarnessSessionID(program string) string {
	switch program {
	case "claude":
		return os.Getenv("CLAUDE_CODE_SESSION_ID")
	case "codex":
		return harnessrt.CodexID()
	case "omp", "pi":
		// pi and omp both run under PI, and both name the session with PI_SESSION_ID.
		return os.Getenv("PI_SESSION_ID")
	case "opencode":
		return ""
	}
	return ""
}

// ExitTree reads the process chain exit walks. A variable, so a test never signals anything.
var ExitTree = platform.NewProcessTree

// Codex app and OpenCode keep their existing manual-exit path.
var ManualHarnessExit = map[string]struct{ Name, Key string }{
	"codex":    {"Codex", "Ctrl+D"},
	"opencode": {"OpenCode", "Ctrl+C"},
}

func CodexExitStatus(c *clienv.Env, ctx context.Context, id string) int {
	if !resumeall.RecoveryToken.MatchString(id) {
		fmt.Fprintln(c.Err, "invalid Codex exit operation id")
		return 1
	}
	if err := c.Ensure(ctx); err != nil {
		fmt.Fprintln(c.Err, err)
		return 1
	}
	resp, err := c.Ask(wire.Request{Cmd: "codexexitstatus", To: id})
	if err != nil {
		fmt.Fprintln(c.Err, err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintln(c.Err, resp.Error)
		return 1
	}
	fmt.Fprintf(c.Out, "Codex exit %s: %s\n%s\n", id, resp.Status, resp.Text)
	if resp.Status == "completed" {
		return 0
	}
	if harnessrt.ExitStageActive(resp.Status) {
		return 2
	}
	return 1
}
