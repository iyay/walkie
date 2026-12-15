// Package installer holds what an install shares with the rest of walkie: the helper files
// beside the binary, the layout words and file, and the wizard's colors.
package installer

import (
	"fmt"
	"os"
	"path/filepath"

	"walkie/internal/statedir"
	"walkie/internal/wiring"
)

// HomeDir is the user's home for an install.
func HomeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return os.Getenv("HOME")
}

// InstallHelpers puts one version's helpers beside the entry binary, replacing whatever the
// previous version left there: a new binary must never run an old helper.
func InstallHelpers(versionDir, home string) error {
	target := filepath.Join(home, ".local", "bin", "helpers")
	source := filepath.Join(versionDir, "helpers")
	// A crash in the middle of an earlier swap may have left a ".old" folder behind.
	if err := recoverStaleOld(target); err != nil {
		return err
	}
	// The source is read before anything is removed, so a version without helpers does not
	// wipe out working ones on a read error.
	entries, err := os.ReadDir(source)
	if err != nil {
		if os.IsNotExist(err) {
			// A version without helpers is normal off macOS: nothing to install, and the
			// previous version's helpers must not stay.
			return os.RemoveAll(target)
		}
		return err
	}
	// The new helpers are built beside the old ones and swapped in one step, so a copy that
	// fails leaves the working helpers where they were.
	fresh := target + ".new"
	if err := os.RemoveAll(fresh); err != nil {
		return err
	}
	if err := os.MkdirAll(fresh, 0700); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, e.Name()))
		if err != nil {
			os.RemoveAll(fresh)
			return err
		}
		path := filepath.Join(fresh, e.Name())
		if err := statedir.WriteFile(path, string(data)); err != nil {
			os.RemoveAll(fresh)
			return err
		}
		if err := os.Chmod(path, 0755); err != nil {
			os.RemoveAll(fresh)
			return err
		}
	}
	// The old helpers move aside instead of being deleted, so a failed swap can put them back.
	old := target + ".old"
	hadTarget := true
	if err := wiring.RenameFile(target, old); err != nil {
		if !os.IsNotExist(err) {
			os.RemoveAll(fresh)
			return err
		}
		hadTarget = false
	}
	if err := wiring.RenameFile(fresh, target); err != nil {
		os.RemoveAll(fresh)
		if hadTarget {
			if backErr := wiring.RenameFile(old, target); backErr != nil {
				return fmt.Errorf("%w; putting the old helpers back failed too: %v", err, backErr)
			}
		}
		return err
	}
	// The swap is done. A ".old" that will not go is cleaned up by the next run.
	os.RemoveAll(old)
	return nil
}

// recoverStaleOld settles a ".old" folder an earlier swap left behind. With the helpers folder
// there, the ".old" is only junk and goes. Without it, the crash came between the two renames,
// so the ".old" holds the working helpers and moves back.
func recoverStaleOld(target string) error {
	old := target + ".old"
	if _, err := os.Lstat(old); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		return os.RemoveAll(old)
	} else if !os.IsNotExist(err) {
		return err
	}
	return wiring.RenameFile(old, target)
}
