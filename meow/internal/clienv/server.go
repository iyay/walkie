package clienv

import (
	"os"
	"path/filepath"
	"strings"
)

// SaveGroups writes a temp file and renames it, so a reader never sees half a file.
func SaveGroups(dir string, set map[string]bool, community string) error {
	var b strings.Builder
	if community != "" {
		b.WriteString("community " + community + "\n")
	}
	for id := range set {
		b.WriteString(id + "\n")
	}
	return writeSynced(filepath.Join(dir, "groups"), b.String())
}

// LeftGroups reads state/left-groups: every group walkie has left or is leaving, one id per
// line. A leave is recorded here before it goes out, so the id survives a leave that failed
// or was cut short; such a group is still in state/groups and JoinedGroups settles a retry.
// It keeps the ids for good, so a chat the phone brought back can still be deleted later.
func LeftGroups(dir string) (map[string]bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "left-groups"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	set := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			set[line] = true
		}
	}
	return set, nil
}

// SaveLeftGroups writes state/left-groups the same safe way as SaveGroups.
func SaveLeftGroups(dir string, set map[string]bool) error {
	var b strings.Builder
	for id := range set {
		b.WriteString(id + "\n")
	}
	return writeSynced(filepath.Join(dir, "left-groups"), b.String())
}

// writeSynced writes path.tmp, syncs it and renames it, so after a crash the file is the old
// one or the new one, whole. The fixed temp name is kept from the old save: only holders of
// the lock of `server` write these files, and tests block the save through it.
func writeSynced(path, text string) error {
	f, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
