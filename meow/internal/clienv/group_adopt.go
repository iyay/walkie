package clienv

import (
	"os"

	"walkie/internal/statedir"
)

// FreeSessionNumber says whether a new agent could get a number.
func FreeSessionNumber(dir string) bool {
	for n := 1; n <= statedir.MaxSession; n++ {
		if _, err := os.Stat(statedir.SessionDir(dir, n)); os.IsNotExist(err) {
			return true
		}
	}
	return false
}
