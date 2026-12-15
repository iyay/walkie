package clienv

import (
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/statedir"
)

// GroupHasSession says whether a session folder still points at this group.
func GroupHasSession(dir string, group string) bool {
	for n := 1; n <= statedir.MaxSession; n++ {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		if strings.TrimSpace(statedir.SessionFile(d, "group")) == group {
			return true
		}
	}
	return false
}
