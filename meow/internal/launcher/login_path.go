package launcher

import (
	"os"
	"path/filepath"
	"strings"
)

// LoginPath is the file that holds the PATH of the last walkie start. launchd gives the daemon a
// short PATH, and a tab it opens inherits that, so a harness in the user's own folders is not
// found. A start runs in the user's shell, so it knows the real one.
func LoginPath(dir string) string { return filepath.Join(dir, "login-path") }

// LoadLoginPath says nothing for a value that could not be one PATH, so a launch falls back to
// what it would have had.
func LoadLoginPath(dir string) string {
	data, err := os.ReadFile(LoginPath(dir))
	if err != nil {
		return ""
	}
	path := strings.TrimSpace(string(data))
	if strings.ContainsAny(path, "\r\n") {
		return ""
	}
	return path
}
