package releases

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"walkie/internal/statedir"
)

// UpdateState is what the versioned app folder records.
type UpdateState struct {
	Current  string `json:"current"`
	Previous string `json:"previous"`
}

// AppVersionsDir is where installed versions live.
func AppVersionsDir(home string) string {
	return filepath.Join(home, ".local", "share", "walkie", "versions")
}

// UpdateStatePath is the record of the current and previous version.
func UpdateStatePath(home string) string {
	return filepath.Join(home, ".local", "share", "walkie", "state.json")
}

// errCorruptUpdateState is what every caller says when the record cannot be trusted.
var errCorruptUpdateState = errors.New("state.json is corrupt: move ~/.local/share/walkie/state.json aside, then run walkie install")

// ReadUpdateState reads the record. A missing file is an empty record: nothing was installed
// yet. A file that cannot be read or parsed is an error, because an empty guess would make
// the caller delete the real previous version.
func ReadUpdateState(home string) (UpdateState, error) {
	var state UpdateState
	data, err := os.ReadFile(UpdateStatePath(home))
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return UpdateState{}, errCorruptUpdateState
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return UpdateState{}, errCorruptUpdateState
	}
	return state, nil
}

// WriteUpdateState records the switch atomically.
func WriteUpdateState(home string, state UpdateState) error {
	if err := os.MkdirAll(filepath.Dir(UpdateStatePath(home)), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp := UpdateStatePath(home) + ".tmp"
	if err := statedir.WriteFile(tmp, string(data)+"\n"); err != nil {
		return err
	}
	return os.Rename(tmp, UpdateStatePath(home))
}
