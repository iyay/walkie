// Package upkeep keeps walkie itself in working order: the switch to a new version, the
// migration record, login, sleep, and the voice and media files it keeps.
package upkeep

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/installer"
	"walkie/internal/releases"
	"walkie/internal/statedir"
)

// PlaceVersion unpacks an archive into a scratch folder, checks it there, and only then
// moves it in as its version's folder. It returns the version the package's own manifest
// names. A folder that already holds that version is never replaced: it is a whole install,
// and it may be the one running now. A non-empty expect must match the manifest.
func PlaceVersion(archive, home, expect string) (string, error) {
	versions := releases.AppVersionsDir(home)
	if err := os.MkdirAll(versions, 0700); err != nil {
		return "", err
	}
	// The scratch folder starts with a dot, so nothing that lists versions ever sees it.
	scratch, err := os.MkdirTemp(versions, ".staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	if err := releases.Extract(archive, scratch); err != nil {
		return "", err
	}
	version, err := checkStaged(scratch)
	if err != nil {
		return "", err
	}
	if expect != "" && expect != "0.0.0" && expect != version {
		return "", fmt.Errorf("the package says it is version %s, not %s", version, expect)
	}
	dest := filepath.Join(versions, version)
	if _, err := os.Stat(filepath.Join(dest, "walkie")); err == nil {
		return version, nil
	}
	// A folder with no binary is a leftover, never a working install, so it may go.
	if err := os.RemoveAll(dest); err != nil {
		return "", err
	}
	if err := os.Rename(scratch, dest); err != nil {
		return "", err
	}
	return version, nil
}

// checkStaged refuses a package that is not this machine's or has no binary, and returns
// the version its manifest names.
func checkStaged(staged string) (string, error) {
	data, err := os.ReadFile(filepath.Join(staged, "manifest.json"))
	if err != nil {
		return "", errors.New("the package has no manifest")
	}
	var manifest struct {
		Version string `json:"version"`
		Target  string `json:"target"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", errors.New("the package manifest is unreadable")
	}
	// The version becomes a folder name, so it must be one plain name that stays inside the
	// versions folder.
	v := manifest.Version
	if v == "" || v == "0.0.0" || v == "." || v == ".." || strings.ContainsAny(v, `/\`) || strings.HasPrefix(v, ".") {
		return "", fmt.Errorf("the package manifest names no usable version: %q", v)
	}
	// A package that does not say which machine it is for cannot prove it fits this one.
	if manifest.Target == "" {
		return "", errors.New("the package manifest names no target")
	}
	if manifest.Target != releases.CurrentTarget() {
		return "", fmt.Errorf("the package is built for %s, this machine is %s", manifest.Target, releases.CurrentTarget())
	}
	if _, err := os.Stat(filepath.Join(staged, "walkie")); err != nil {
		return "", errors.New("the package has no walkie binary")
	}
	return v, nil
}

// ActivateVersion copies the version's binary into the entry, atomically, and keeps the
// previous version folder so a rollback needs no download.
func ActivateVersion(home, version, previous string) error {
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(releases.AppVersionsDir(home), version, "walkie"))
	if err != nil {
		return fmt.Errorf("version %s has no binary: %v", version, err)
	}
	tmp := filepath.Join(bin, ".walkie.tmp")
	// Any failure below must not leave the temp binary behind. After a good rename it is gone.
	defer os.Remove(tmp)
	if err := statedir.WriteFile(tmp, string(data)); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0755); err != nil {
		return err
	}
	// The helpers switch before the binary: a new version never runs an old helper, and a
	// failed helper copy leaves the old binary running.
	if err := installer.InstallHelpers(filepath.Join(releases.AppVersionsDir(home), version), home); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(bin, "walkie")); err != nil {
		// The old binary still runs, so its helpers go back too.
		if previous != "" {
			prevDir := filepath.Join(releases.AppVersionsDir(home), previous)
			if _, statErr := os.Stat(prevDir); statErr == nil {
				if backErr := installer.InstallHelpers(prevDir, home); backErr != nil {
					return fmt.Errorf("%w; putting the old helpers back failed too: %v", err, backErr)
				}
			}
		}
		return err
	}
	return nil
}

// UndoSwitch runs when the new version is in place but its record could not be written. It
// puts the old version back, so the running binary and the record agree again, and the error
// says which version runs. A first install has no old version, so there is nothing to put back.
func UndoSwitch(home, from, to string, err error) error {
	if from == "" {
		return err
	}
	if undoErr := ActivateVersion(home, from, to); undoErr != nil {
		return fmt.Errorf("could not record the switch to %s, and putting %s back failed too: %v; walkie %s is what runs now: %w", to, from, undoErr, to, err)
	}
	return fmt.Errorf("could not record the switch to %s, so walkie %s is back: %w", to, from, err)
}
