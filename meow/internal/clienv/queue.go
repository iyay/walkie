package clienv

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// TouchSessionSeen marks a session as just seen, so a session idle in wait stays live.
func TouchSessionSeen(dir string, n int) {
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	if fi, err := os.Stat(d); err == nil && fi.IsDir() {
		os.WriteFile(filepath.Join(d, "seen"), []byte(strconv.FormatInt(time.Now().Unix(), 10)+"\n"), 0600)
	}
}
