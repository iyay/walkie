// Package statedir finds walkie's state folder and the paths inside it. It imports no
// package of ours, so every other package can use it.
package statedir

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MaxSession is the highest session number.
const MaxSession = 99

// Resolve picks the one state folder: WALKIE_STATE when set, else the existing
// installation, else a new folder in the user's state home. Two stores are never guessed
// between, because the wrong one would mean a second WhatsApp pairing.
func Resolve(exe func() (string, error)) (string, error) {
	if dir := strings.TrimSpace(os.Getenv("WALKIE_STATE")); dir != "" {
		return dir, nil
	}
	var found []string
	add := func(dir string) {
		// A store whose restore a crash cut short has no folder of its own for a moment;
		// it is still this machine's store, and the CLI finishes the restore next.
		if dir == "" || !(storeExists(dir) || cutRestorePending(dir)) {
			return
		}
		for _, seen := range found {
			if seen == dir {
				return
			}
		}
		found = append(found, dir)
	}
	// The old setup kept its store beside the binary, at <skill>/state/bin/walkie-meow.
	if path, err := exe(); err == nil && path != "" {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		if bin := filepath.Dir(path); filepath.Base(bin) == "bin" {
			add(filepath.Dir(bin))
		}
	}
	add(defaultStateDir())
	// The store at the plain state home is an existing installation too, even when the shell
	// exports XDG_STATE_HOME now: picking the new default there would make a second store.
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".local", "state", "walkie"))
	}
	switch len(found) {
	case 0:
		return defaultStateDir(), nil
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("several walkie state folders exist (%s); set WALKIE_STATE to the one to use", strings.Join(found, ", "))
}

// storeExists says whether dir holds a walkie store: the paired account or its database.
func storeExists(dir string) bool {
	for _, name := range []string{"self", "meow.db"} {
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

// defaultStateDir is where a new installation keeps its state.
func defaultStateDir() string {
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, "walkie")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "walkie")
}

// ExePath is the installed walkie binary, for a service file to run.
func ExePath() (string, error) { return os.Executable() }

// Path is this run's state folder, for a service file to pass along.
func Path() (string, error) {
	dir, err := Resolve(os.Executable)
	return dir, err
}

// cutRestorePending says a restore of dir was cut short: dir is gone and a finished unpack
// waits beside it with its .old partner.
func cutRestorePending(dir string) bool {
	dir = filepath.Clean(dir)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return false
	}
	olds, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".restore-*.old"))
	for _, old := range olds {
		if info, err := os.Stat(strings.TrimSuffix(old, ".old")); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// SessionDir is one session's folder inside a state folder.
func SessionDir(state string, n int) string {
	return filepath.Join(state, "sessions", strconv.Itoa(n))
}

// SessionFile reads one file of a session, empty when it is missing.
func SessionFile(d, name string) string {
	data, err := os.ReadFile(filepath.Join(d, name))
	if err != nil {
		return ""
	}
	return string(data)
}
