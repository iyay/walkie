package upkeep

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/statedir"
)

// ActivationFile records the moment the new application may first touch WhatsApp. Before it,
// the backup is the truth. After it, the live state is the truth: it may already hold
// messages and a pairing the backup does not.
const ActivationFile = "activation.json"

// MigrationState is what one performed migration recorded.
type MigrationState struct {
	Version int    `json:"v"`
	From    string `json:"from"` // the old setup's state folder
	To      string `json:"to"`   // the state folder this application uses
	Backup  string `json:"backup"`
	At      string `json:"at"`
	// Activated says the new application has connected to WhatsApp and taken work.
	Activated bool `json:"activated"`
}

// MarkActivated records that the new application may now touch WhatsApp. Before this, a
// rollback may restore the backup; after it, the live state is the only truth. A folder with
// no record has nothing to mark.
func MarkActivated(dir string) error {
	state, err := ReadMigrationState(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	state.Activated = true
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(dir, ActivationFile), string(data)+"\n")
}

// replaceFile writes a temp file and renames it over path, so a cut write never leaves the
// file half there.
func replaceFile(path, data string) error {
	tmp := path + ".tmp"
	if err := statedir.WriteFile(tmp, data); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Activation is the record as it was before this daemon marked it, so a daemon that never
// paired an account can put it back. Recover is then still open, which is right: a start
// that never linked WhatsApp saw no messages and no pairing the backup lacks.
type Activation struct {
	path string
	// before is the record's exact bytes; nil when there was no record to mark.
	before []byte
}

// ConnectActivated records the activation boundary, then connects. The record comes first:
// if it cannot be written, the daemon must not touch WhatsApp at all, or a later recover
// would put a backup over messages and a pairing it never saw. A connect that fails puts the
// record back at once. hold, when set, receives the handle before the connect starts.
func ConnectActivated(dir string, connect func() error, hold func(*Activation)) (*Activation, error) {
	act := &Activation{path: filepath.Join(dir, ActivationFile)}
	if data, err := os.ReadFile(act.path); err == nil {
		act.before = data
	}
	// The daemon gets the handle before the record changes: a signal can land at any moment
	// from here on, and its handler needs the old bytes to put the record back. Putting back
	// a record that was never marked writes the same bytes, which is harmless.
	if hold != nil {
		hold(act)
	}
	if err := MarkActivated(dir); err != nil {
		return nil, fmt.Errorf("the activation boundary was not recorded: %v", err)
	}
	if err := connect(); err != nil {
		if backErr := act.Release(false); backErr != nil {
			return nil, fmt.Errorf("%v; and %v", err, backErr)
		}
		return nil, err
	}
	return act, nil
}

// Release ends this daemon's hold on the record. With a paired account the record stays
// activated. Without one it goes back to exactly what it held before.
func (a *Activation) Release(paired bool) error {
	if a == nil || paired || a.before == nil {
		return nil
	}
	if err := replaceFile(a.path, string(a.before)); err != nil {
		return fmt.Errorf("the migration record %s could not be put back: %v", a.path, err)
	}
	return nil
}

// ReadMigrationState reads the recorded migration. A missing record is an os.IsNotExist
// error. A record that is there but not valid is an error that names the file and the way
// out, because nothing may guess what a broken record meant.
func ReadMigrationState(dir string) (MigrationState, error) {
	var state MigrationState
	path := filepath.Join(dir, ActivationFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return state, err
	}
	// Version 1 is the only shape this application writes, and a record without its backup
	// can neither be rolled back nor trusted.
	if json.Unmarshal(data, &state) != nil || state.Version != 1 || state.Backup == "" {
		return MigrationState{}, fmt.Errorf("the migration record %s is not readable; remove it once the migration is known to be done, then run the command again", path)
	}
	return state, nil
}

// RenameDir moves the state folders of a restore. It is a variable only so a test can make it
// fail.
var RenameDir = os.Rename

// FinishCutRestore picks up a restore that a crash stopped between its two renames. Then the
// state folder is gone, the unpacked backup sits beside it as .<state>.restore-X, and the
// state from before sits as .<state>.restore-X.old. Without this step the next command would
// make a fresh empty state folder and ask to pair again, while the user's data stays hidden.
// It returns a line for the user when there is something to say.
func FinishCutRestore(dir string) (string, error) {
	dir = filepath.Clean(dir)
	// A state folder that is there is the truth, whatever lies beside it.
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return "", nil
	}
	parent, base := filepath.Dir(dir), filepath.Base(dir)
	olds, _ := filepath.Glob(filepath.Join(parent, "."+base+".restore-*.old"))
	var pairs, lone []string
	for _, old := range olds {
		restored := strings.TrimSuffix(old, ".old")
		if info, err := os.Stat(restored); err == nil && info.IsDir() {
			pairs = append(pairs, restored)
		} else {
			lone = append(lone, old)
		}
	}
	switch {
	case len(pairs) > 1:
		return "", fmt.Errorf("several cut restores lie beside %s (%s); move the one you want to %s by hand", dir, strings.Join(pairs, ", "), dir)
	case len(pairs) == 1:
		// One rename, so it is atomic: a second process that loses the race finds the
		// state folder there and goes on.
		if err := RenameDir(pairs[0], dir); err != nil {
			if _, statErr := os.Lstat(dir); statErr == nil {
				return "", nil
			}
			return "", fmt.Errorf("a cut restore at %s could not be finished: %v", pairs[0], err)
		}
		return fmt.Sprintf("walkie: finished a restore that was cut short; the state from before it is kept in %s", pairs[0]+".old"), nil
	case len(lone) > 0:
		// The user may have removed the state folder on purpose, so this only tells.
		return fmt.Sprintf("walkie: no state folder at %s; an older copy is kept in %s", dir, strings.Join(lone, ", ")), nil
	}
	return "", nil
}
