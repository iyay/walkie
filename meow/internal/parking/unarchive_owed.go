package parking

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"walkie/internal/statedir"
)

// UnarchiveOwedFile holds the ids of taken groups whose unarchive failed. It is a JSON list of
// group ids in the state folder. Callers hold the daemon's park lock, so these funcs take none.
const UnarchiveOwedFile = "unarchive-owed.json"

// LoadUnarchiveOwed reads the list. A missing file is an empty list. A file that cannot be
// read is an error: an empty list there would forget a group still stuck in Archived.
func LoadUnarchiveOwed(dir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, UnarchiveOwedFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the owed unarchives: %w", err)
	}
	var ids []string
	if err := json.Unmarshal(data, &ids); err != nil {
		return nil, fmt.Errorf("cannot read the owed unarchives: %w", err)
	}
	return ids, nil
}

// AddUnarchiveOwed puts id in the list. An id already there stays once.
func AddUnarchiveOwed(dir, id string) error {
	ids, err := LoadUnarchiveOwed(dir)
	if err != nil {
		return err
	}
	if slices.Contains(ids, id) {
		return nil
	}
	return saveUnarchiveOwed(dir, append(ids, id))
}

// DropUnarchiveOwed takes id out of the list and leaves the other ids. An id that is not
// there is no error.
func DropUnarchiveOwed(dir, id string) error {
	ids, err := LoadUnarchiveOwed(dir)
	if err != nil {
		return err
	}
	if !slices.Contains(ids, id) {
		return nil
	}
	return saveUnarchiveOwed(dir, slices.DeleteFunc(slices.Clone(ids), func(g string) bool { return g == id }))
}

// saveUnarchiveOwed writes the list through a temp file and a rename, flushed first so a power
// cut cannot leave an empty file. An empty list removes the file, so a quiet daemon leaves
// nothing behind.
func saveUnarchiveOwed(dir string, ids []string) error {
	path := filepath.Join(dir, UnarchiveOwedFile)
	if len(ids) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return statedir.WriteTemp(path, data, true)
}
