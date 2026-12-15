package wsops

import (
	"os"
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/terminals"
)

// DefaultWorkspaceBackend is the container this command already runs in: Rex or the Herdr pane
// when it is inside one, else the plain terminal.
func DefaultWorkspaceBackend() string {
	if strings.TrimSpace(os.Getenv("REX_SERVER")) != "" && terminals.RexSession() != "" {
		return "rex"
	}
	if os.Getenv("HERDR_ENV") != "" {
		return "herdr"
	}
	// The Herdr app's own terminals carry this; it is a different product from the TUI above.
	if os.Getenv("HC_TERMINAL_ID") != "" {
		return "herdr-app"
	}
	return "terminal"
}

// ProcessWord says whether a recorded agent process runs: running, gone or unknown.
// workspace status and doctor both judge an agent with it.
func ProcessWord(proc ownership.Record) string {
	if proc.Pid > 0 && proc.Start != 0 {
		if alive, why := ownership.State(proc); why == "" {
			return map[bool]string{true: "running", false: "gone"}[alive]
		}
	}
	return "unknown"
}
