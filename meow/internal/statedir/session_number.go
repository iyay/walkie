package statedir

import (
	"regexp"
	"strconv"
)

// A session number: 1 to 99, no leading zero, the same rule as walkie_valid_n.
var SessionNumber = regexp.MustCompile(`^[1-9][0-9]?$`)

// ParseSession reads a session number: 1 to 99, no leading zero, the same rule as the scripts.
func ParseSession(s string) (int, bool) {
	if !SessionNumber.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}
