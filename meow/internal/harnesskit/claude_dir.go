package harnesskit

import (
	"os"
	"path/filepath"
)

// ClaudeConfigDir is where Claude Code keeps its state: CLAUDE_CONFIG_DIR, else ~/.claude.
func ClaudeConfigDir() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}
