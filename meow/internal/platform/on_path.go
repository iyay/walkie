package platform

import (
	"os"
	"path/filepath"
)

// FindOnPath is program's full path in the first folder of path that holds it as a program.
func FindOnPath(program, path string) (string, bool) {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		if OnPath(program, dir) {
			return filepath.Join(dir, program), true
		}
	}
	return "", false
}

// OnPath says whether program is an executable file in one of path's folders.
func OnPath(program, path string) bool {
	for _, dir := range filepath.SplitList(path) {
		if st, err := os.Stat(filepath.Join(dir, program)); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}
