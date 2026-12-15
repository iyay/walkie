package workspaces

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/statedir"
)

// SavedNoDispatcher says the install saved none, so a workspace made now runs with no dispatcher.
// Only the exact word counts after trimming: an empty file, a missing file or a harness name
// keep the start asking.
func SavedNoDispatcher(dir string) (bool, error) {
	saved, err := SavedDispatcherDefault(dir)
	return saved == statedir.NoDispatcher, err
}

// SavedDispatcherDefault is the harness the install saved, shown only as the suggested answer.
// An install from before the rename saved it under the old name, which stays readable until a
// normal install writes the new one. Two files that disagree are an error, not a guess.
func SavedDispatcherDefault(dir string) (string, error) {
	data, readErr := os.ReadFile(DispatcherPath(dir))
	if readErr != nil && !os.IsNotExist(readErr) {
		return "", fmt.Errorf("cannot read dispatcher default: %w", readErr)
	}
	legacy, legacyErr := os.ReadFile(filepath.Join(dir, "coordinator"))
	if legacyErr != nil && !os.IsNotExist(legacyErr) {
		return "", fmt.Errorf("cannot read legacy dispatcher default: %w", legacyErr)
	}
	if readErr == nil && legacyErr == nil && strings.TrimSpace(string(data)) != strings.TrimSpace(string(legacy)) {
		return "", errors.New("conflicting dispatcher defaults")
	}
	if os.IsNotExist(readErr) {
		data = legacy
	}
	return strings.TrimSpace(string(data)), nil
}
