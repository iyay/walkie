package statedir

import (
	"path/filepath"
	"strconv"
	"strings"
)

// ReadPID reads a pid file, 0 when it is missing or not a number.
func ReadPID(path string) int {
	pid, err := strconv.Atoi(strings.TrimSpace(SessionFile(filepath.Dir(path), filepath.Base(path))))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}
