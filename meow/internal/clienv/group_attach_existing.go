package clienv

import (
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/statedir"
)

// SessionOfGroup is the session whose group is jid, or 0.
func SessionOfGroup(dir string, jid string) int {
	entries, _ := os.ReadDir(filepath.Join(dir, "sessions"))
	for _, e := range entries {
		if n, ok := statedir.ParseSession(e.Name()); ok && strings.TrimSpace(statedir.SessionFile(filepath.Join(dir, "sessions", e.Name()), "group")) == jid {
			return n
		}
	}
	return 0
}
