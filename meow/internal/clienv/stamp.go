package clienv

import (
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/statedir"
)

// ReadStampIn is ReadStamp for a session folder that is already known.
func ReadStampIn(d, name string) (time.Time, bool) {
	secs, err := strconv.ParseFloat(strings.TrimSpace(statedir.SessionFile(d, name)), 64)
	// NaN fails the first test and infinity the second.
	if err != nil || !(secs > 0) || secs > float64(RetryNow().UnixMilli())/1000 {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(math.Round(secs * 1000))), true
}

// ReadStamp is a time stored in a session file: Unix seconds, with a fraction when the clock
// had one. It says no when the file is missing, empty, not a number, zero, negative or from
// the future, since acting on a value like that would be wrong. idle-since, last-item
// and harness-error-sent all read through it. harnessrt.OrderSince reads last-item through
// ReadStampIn, the folder-based twin of ReadStamp, so a failed turn is judged
// against the latest order.
func ReadStamp(c *Env, n int, name string) (time.Time, bool) {
	return ReadStampIn(c.SessionDir(n), name)
}

// WriteStamp saves a chosen moment in a session file, in the format watching.TouchStamp uses.
func WriteStamp(c *Env, n int, name string, t time.Time) {
	statedir.WriteFile(filepath.Join(c.SessionDir(n), name),
		strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', -1, 64))
}
