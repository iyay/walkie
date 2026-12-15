package clienv

import (
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/statedir"
)

// StopAskedFile is the file in a session folder that holds the ids the Stop hook already asked
// about, one a line.
const StopAskedFile = "stop-asked"

// ForgetAsked takes ids off session n's stop-asked file, so the guard asks about them again. The
// daemon calls it when an order opens again: a stop while its answer was queued may have kept
// the id there, and the agent must still hear that the answer never went out.
func ForgetAsked(c *Env, n int, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	path := filepath.Join(c.SessionDir(n), StopAskedFile)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	drop := map[string]bool{}
	for _, id := range ids {
		drop[id] = true
	}
	var b strings.Builder
	for _, id := range strings.Split(string(data), "\n") {
		if id != "" && !drop[id] {
			b.WriteString(id + "\n")
		}
	}
	return statedir.WriteFile(path, b.String())
}
