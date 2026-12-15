// Package terminals opens an agent in a terminal, records its pane, types into it and stops it.
package terminals

// PaneIdle is what a recorded pane holds when a recovery looks at it.
type PaneIdle int

const (
	PaneShell PaneIdle = iota
	PaneBusy
	PaneLost
)

// Backends are the terminal containers the choice may name.
var Backends = []string{"herdr", "herdr-app", "tmux", "terminal", "rex", "ghostty"}

// KnownBackend says whether the name is one this release can record.
func KnownBackend(name string) bool {
	for _, backend := range Backends {
		if backend == name {
			return true
		}
	}
	return false
}

// SessionVars name the Claude Code conversation a process runs in. A launched agent starts a
// conversation of its own, so it never takes these from walkie or from a tmux server that kept
// them; else it would act as that other conversation, often a dead one.
var SessionVars = []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_PID"}

// GhosttyInstalled says whether the Ghostty app is on this Mac. osascript is on every Mac, so
// the program on PATH proves nothing and the offer asks this instead. Off macOS it is always no.
// A seam, so a test can answer it.
var GhosttyInstalled = func() bool { return ghosttyOnThisMac(RealTermRun) }
